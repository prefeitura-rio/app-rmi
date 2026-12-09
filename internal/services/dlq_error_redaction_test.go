package services

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/prefeitura-rio/app-rmi/internal/redisclient"
)

// Synthetic personal data: the values the redaction must never leave in a DLQ item.
const (
	dlqTestName      = "Maria Teste Sintetica"
	dlqTestEmail     = "maria.teste@example.invalid"
	dlqTestPhone     = "5521900000000"
	dlqTestBirthDate = "1990-01-01"
	dlqTestAddress   = "Rua Sintetica 100"
)

var dlqTestPersonalValues = []string{dlqTestName, dlqTestEmail, dlqTestPhone, dlqTestBirthDate, dlqTestAddress}

// dlqTestCitizenBody is a 500 response body that echoes the citizen, as OPS-712 recorded.
var dlqTestCitizenBody = `{"nome":"` + dlqTestName + `","email":"` + dlqTestEmail + `","telefone":"` + dlqTestPhone +
	`","dataNascimento":"` + dlqTestBirthDate + `","endereco":{"logradouro":"` + dlqTestAddress + `"}}`

func assertNoPersonalValue(t *testing.T, text string) {
	t.Helper()
	for _, value := range dlqTestPersonalValues {
		assert.NotContains(t, text, value)
	}
}

func TestRedactSalesforceResponseBody_RewritesTheBody(t *testing.T) {
	htmlBody := "<html><body>Erro para " + dlqTestName + " (" + dlqTestEmail + ")</body></html>"
	textBody := "falha ao gravar " + dlqTestName + " telefone " + dlqTestPhone
	arrayBody := `["` + dlqTestName + `","` + dlqTestEmail + `"]`
	objectWithOddKeys := `{"` + dlqTestPhone + `":"x","nome":"` + dlqTestName + `","` + strings.Repeat("k", 60) + `":"y"}`

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "json object body of a 500",
			in:   "salesforce patch failed: salesforce API status 500: " + dlqTestCitizenBody,
			want: fmt.Sprintf("salesforce patch failed: salesforce API status 500 (response body: %d bytes, keys: dataNascimento,email,endereco,nome,telefone)", len(dlqTestCitizenBody)),
		},
		{
			name: "create-or-update after a 404",
			in:   "salesforce create-or-update after 404 failed: salesforce API status 502: " + dlqTestCitizenBody,
			want: fmt.Sprintf("salesforce create-or-update after 404 failed: salesforce API status 502 (response body: %d bytes, keys: dataNascimento,email,endereco,nome,telefone)", len(dlqTestCitizenBody)),
		},
		{
			name: "html body",
			in:   "salesforce API status 503: " + htmlBody,
			want: fmt.Sprintf("salesforce API status 503 (response body: %d bytes)", len(htmlBody)),
		},
		{
			name: "plain text body",
			in:   "salesforce API status 500: " + textBody,
			want: fmt.Sprintf("salesforce API status 500 (response body: %d bytes)", len(textBody)),
		},
		{
			name: "json array body has no keys",
			in:   "salesforce API status 500: " + arrayBody,
			want: fmt.Sprintf("salesforce API status 500 (response body: %d bytes)", len(arrayBody)),
		},
		{
			name: "only identifier-like key names are listed",
			in:   "salesforce API status 500: " + objectWithOddKeys,
			want: fmt.Sprintf("salesforce API status 500 (response body: %d bytes, keys: nome)", len(objectWithOddKeys)),
		},
		{
			name: "empty body",
			in:   "salesforce API status 500: ",
			want: "salesforce API status 500 (response body: 0 bytes)",
		},
		{
			name: "envelope without code is not trusted",
			in:   "salesforce API status 400:  (Mensagem para " + dlqTestName + ")",
			want: fmt.Sprintf("salesforce API status 400 (response body: %d bytes)", len(" (Mensagem para "+dlqTestName+")")),
		},
		{
			name: "create response that could not be decoded",
			in:   "salesforce create-or-update after 404 failed: failed to decode salesforce create response: " + dlqTestCitizenBody[:80] + "...",
			want: "salesforce create-or-update after 404 failed: failed to decode salesforce create response: unexpected body (size unavailable)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := redactSalesforceResponseBody(tt.in)
			assert.True(t, changed)
			assert.Equal(t, tt.want, got)
			assertNoPersonalValue(t, got)

			again, changedAgain := redactSalesforceResponseBody(got)
			assert.False(t, changedAgain, "the safe summary must be left alone")
			assert.Equal(t, got, again)
		})
	}
}

func TestRedactSalesforceResponseBody_LeavesSafeTextAlone(t *testing.T) {
	tests := []struct {
		name string
		in   string
	}{
		{"envelope code and message", "salesforce patch failed: salesforce API status 400: DADOS_INVALIDOS (O campo Telefone 1 é obrigatório.)"},
		{"envelope with correlation id", "salesforce API status 404: NAO_ENCONTRADO (não encontrado) [correlation_id=3f2b-9c1a]"},
		{"envelope message with parentheses and a new line", "salesforce API status 400: DADOS_INVALIDOS (campo (Telefone)\n1 inválido)"},
		{"summary with keys", "salesforce API status 500 (response body: 120 bytes, keys: email,nome)"},
		{"summary with keys and correlation id", "salesforce patch failed: salesforce API status 500 (response body: 120 bytes, keys: email,nome) [correlation_id=abc-123]"},
		{"summary without keys", "salesforce API status 500 (response body: 0 bytes)"},
		{"status without text", "salesforce API status 500"},
		{"static message", "salesforce push failed: bearer token expired"},
		{"other error", "failed to move job: redis: connection refused"},
		{"empty", ""},
		{"decode json error", "failed to decode salesforce create response: invalid character '<' looking for beginning of value"},
		{"decode type error", "failed to decode salesforce create response: json: cannot unmarshal string into Go value of type clients.X"},
		{"decode size only", "failed to decode salesforce create response: unexpected body of 412 bytes"},
		{"decode size unavailable", "failed to decode salesforce create response: unexpected body (size unavailable)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := redactSalesforceResponseBody(tt.in)
			assert.False(t, changed)
			assert.Equal(t, tt.in, got)
		})
	}
}

func TestRedactDLQItemError_KeepsEverythingButTheErrorValue(t *testing.T) {
	oldError := "salesforce patch failed: salesforce API status 500: " + dlqTestCitizenBody
	newError := fmt.Sprintf("salesforce patch failed: salesforce API status 500 (response body: %d bytes, keys: dataNascimento,email,endereco,nome,telefone)", len(dlqTestCitizenBody))
	quotedOld, err := json.Marshal(oldError)
	require.NoError(t, err)
	quotedNew, err := json.Marshal(newError)
	require.NoError(t, err)

	tests := []struct {
		name string
		item string
	}{
		{
			name: "compact, as the worker writes it",
			item: `{"original_job":{"id":"j1","type":"salesforce_push","key":"11144477735","data":{"big":12345678901234567890,"html":"<b>&</b>"},"retry_count":3},"error":` + string(quotedOld) + `,"failed_at":"2026-12-09T12:00:00.123456789-03:00"}`,
		},
		{
			name: "error first and extra spaces",
			item: `{ "error" : ` + string(quotedOld) + ` , "failed_at" : "2026-12-09T12:00:00Z", "original_job" : {"data":{"n":1.50}} }`,
		},
		{
			name: "error last",
			item: `{"original_job":{"data":null},"failed_at":"2026-12-09T12:00:00Z","error":` + string(quotedOld) + `}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := redactDLQItemError(tt.item)
			require.True(t, changed)
			assert.Equal(t, strings.Replace(tt.item, string(quotedOld), string(quotedNew), 1), got,
				"only the value of error may change, the other bytes stay")
			assertNoPersonalValue(t, got)

			var decoded DLQJob
			require.NoError(t, json.Unmarshal([]byte(got), &decoded))
			assert.Equal(t, newError, decoded.Error)

			again, changedAgain := redactDLQItemError(got)
			assert.False(t, changedAgain)
			assert.Equal(t, got, again)
		})
	}
}

func TestRedactDLQItemError_RealDLQJob(t *testing.T) {
	job := DLQJob{
		OriginalJob: SyncJob{
			ID:         "job-1",
			Type:       SalesforcePushQueue,
			Key:        "11144477735",
			Data:       map[string]interface{}{"cpf": "11144477735", "contador": float64(7)},
			Timestamp:  time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
			RetryCount: 3,
			MaxRetries: 3,
		},
		Error:    "salesforce patch failed: salesforce API status 500: " + dlqTestCitizenBody,
		FailedAt: time.Date(2026, 12, 9, 12, 1, 0, 0, time.UTC),
	}
	raw, err := json.Marshal(job)
	require.NoError(t, err)

	got, changed := redactDLQItemError(string(raw))
	require.True(t, changed)
	assertNoPersonalValue(t, got)

	var decoded DLQJob
	require.NoError(t, json.Unmarshal([]byte(got), &decoded))
	assert.Contains(t, decoded.Error, "salesforce API status 500")
	assert.Contains(t, decoded.Error, fmt.Sprintf("%d bytes", len(dlqTestCitizenBody)))
	decoded.Error = job.Error
	assert.Equal(t, job.OriginalJob, decoded.OriginalJob)
	assert.True(t, decoded.FailedAt.Equal(job.FailedAt))
	assert.Less(t, strings.Index(got, `"original_job"`), strings.Index(got, `"error"`), "field order is kept")
	assert.Less(t, strings.Index(got, `"error"`), strings.Index(got, `"failed_at"`), "field order is kept")
}

func TestRedactDLQItemError_LeavesOtherItemsAlone(t *testing.T) {
	body := "salesforce API status 500: " + dlqTestCitizenBody
	bodyJSON, err := json.Marshal(body)
	require.NoError(t, err)

	tests := []struct {
		name string
		item string
	}{
		{"clean error", `{"original_job":{"id":"j1"},"error":"jwt expired","failed_at":"2026-12-09T12:00:00Z"}`},
		{"no error field", `{"original_job":{"id":"j1"},"failed_at":"2026-12-09T12:00:00Z"}`},
		{"null error", `{"original_job":{"id":"j1"},"error":null}`},
		{"error is not a string", `{"original_job":{"id":"j1"},"error":{"a":1}}`},
		{"error key only inside original_job", `{"original_job":{"data":{"error":` + string(bodyJSON) + `}},"error":"jwt expired"}`},
		{"not json", `salesforce API status 500: ` + dlqTestCitizenBody},
		{"json array", `["a","b"]`},
		{"truncated json", `{"original_job":{"id":"j1"},"error":"salesforce API sta`},
		{"empty", ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := redactDLQItemError(tt.item)
			assert.False(t, changed)
			assert.Equal(t, tt.item, got)
		})
	}
}

func TestDLQErrorSweepTargets(t *testing.T) {
	var keys []string
	for _, target := range dlqErrorSweepTargets() {
		keys = append(keys, target.Key)
	}

	assert.Contains(t, keys, "sync:dlq:{salesforce_push}")
	assert.Contains(t, keys, "sync:dlq:salesforce_push", "the key older versions wrote the reliable queues to")
	assert.Contains(t, keys, "sync:dlq:{salesforce_sync}")
	assert.Contains(t, keys, "sync:dlq:citizen")
	assert.NotContains(t, keys, "sync:dlq:{citizen}")

	seen := map[string]bool{}
	for _, key := range keys {
		assert.False(t, seen[key], "duplicate key %s", key)
		seen[key] = true
	}
	for _, queue := range syncQueueNames() {
		assert.True(t, seen[syncDLQKey(queue)], "DLQ of %s must be swept", queue)
	}
}

// dlqRedactionRedisDB keeps these lists away from Redis DB 0 (other tests delete sync:dlq:* there)
// and from the DB of the reliability tests.
const dlqRedactionRedisDB = 12

// newDLQRedactionRedis returns a Redis client on its own database, emptied before and after the
// test. Like the other Redis tests it is skipped where no Redis is configured (REDIS_ADDR is set
// by the PR quality gate service containers).
func newDLQRedactionRedis(t *testing.T) *redisclient.Client {
	t.Helper()
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		t.Skip("Skipping DLQ error redaction Redis tests: REDIS_ADDR not set")
	}
	_ = logging.InitLogger()
	rc := redisclient.NewClient(redis.NewClient(&redis.Options{Addr: addr, Password: os.Getenv("REDIS_PASSWORD"), DB: dlqRedactionRedisDB}))
	ctx := context.Background()
	require.NoError(t, rc.Ping(ctx).Err())
	require.NoError(t, rc.FlushDB(ctx).Err())
	t.Cleanup(func() { _ = rc.FlushDB(context.Background()).Err() })
	return rc
}

func dlqTestItem(t *testing.T, queue string, n int, errText string) string {
	t.Helper()
	raw, err := json.Marshal(DLQJob{
		OriginalJob: SyncJob{ID: fmt.Sprintf("%s-%d", queue, n), Type: queue, Key: "11144477735", RetryCount: 3},
		Error:       errText,
		FailedAt:    time.Date(2026, 12, 9, 12, 0, n%60, 0, time.UTC),
	})
	require.NoError(t, err)
	return string(raw)
}

// pushDLQItems LPUSHes the items the way moveToDLQ does and returns what the list must hold after
// the redaction, in list order (head first).
func pushDLQItems(t *testing.T, rc *redisclient.Client, key, queue string, errTexts []string) (before, want []string) {
	t.Helper()
	ctx := context.Background()
	for i, errText := range errTexts {
		item := dlqTestItem(t, queue, i, errText)
		require.NoError(t, rc.LPush(ctx, key, item).Err())
		// LPUSH puts each new item at the head, so the list reads newest first.
		before = append([]string{item}, before...)
	}
	for _, item := range before {
		redacted, _ := redactDLQItemError(item)
		want = append(want, redacted)
	}
	return before, want
}

func TestSyncService_RedactDLQErrors_RewritesOnlyTheErrorOfDirtyItems(t *testing.T) {
	rc := newDLQRedactionRedis(t)
	svc := NewSyncService(rc, nil, 1, logging.GetLogger())
	ctx := context.Background()

	dirty := "salesforce patch failed: salesforce API status 500: " + dlqTestCitizenBody
	envelope := "salesforce patch failed: salesforce API status 400: DADOS_INVALIDOS (campo inválido)"

	// 450 items span three LRANGE pages (200, 200, 50); every third one is clean, so clean and
	// dirty items alternate across the page borders.
	errTexts := make([]string, 450)
	wantRewritten := 0
	for i := range errTexts {
		switch i % 3 {
		case 0:
			errTexts[i] = dirty
			wantRewritten++
		case 1:
			errTexts[i] = envelope
		default:
			errTexts[i] = "jwt expired"
		}
	}
	pushKey := syncDLQKey(SalesforcePushQueue)
	_, wantPush := pushDLQItems(t, rc, pushKey, SalesforcePushQueue, errTexts)

	// The key older versions wrote the reliable queues to, and a queue that is not reliable.
	legacyKey := "sync:dlq:" + SalesforcePushQueue
	_, wantLegacy := pushDLQItems(t, rc, legacyKey, SalesforcePushQueue, []string{dirty, "jwt expired", dirty})
	otherKey := syncDLQKey("citizen")
	_, wantOther := pushDLQItems(t, rc, otherKey, "citizen", []string{"mongo timeout", "salesforce API status 500: " + dlqTestCitizenBody})

	stats := svc.redactDLQErrors(ctx)
	assert.Equal(t, wantRewritten+2+1, stats.Rewritten)
	assert.Equal(t, 450+3+2, stats.Inspected)
	assert.Zero(t, stats.Conflicts)

	for key, want := range map[string][]string{pushKey: wantPush, legacyKey: wantLegacy, otherKey: wantOther} {
		got, err := rc.LRange(ctx, key, 0, -1).Result()
		require.NoError(t, err)
		assert.Equal(t, want, got, "list %s: same order, only the dirty errors rewritten", key)
		for _, item := range got {
			assertNoPersonalValue(t, item)
		}
	}

	// LRANGE of the DLQ shows the safe summary and the status, as the acceptance criterion asks.
	items, err := rc.LRange(ctx, legacyKey, 0, -1).Result()
	require.NoError(t, err)
	var first DLQJob
	require.NoError(t, json.Unmarshal([]byte(items[0]), &first))
	assert.Equal(t, fmt.Sprintf("salesforce patch failed: salesforce API status 500 (response body: %d bytes, keys: dataNascimento,email,endereco,nome,telefone)", len(dlqTestCitizenBody)), first.Error)
	assert.Equal(t, SalesforcePushQueue, first.OriginalJob.Type)
	assert.Equal(t, 3, first.OriginalJob.RetryCount)

	again := svc.redactDLQErrors(ctx)
	assert.Zero(t, again.Rewritten, "a second run finds nothing to rewrite")
	assert.Equal(t, stats.Inspected, again.Inspected)
}

func TestSyncService_RedactDLQErrors_ReplacementIsCompareAndSet(t *testing.T) {
	rc := newDLQRedactionRedis(t)
	ctx := context.Background()
	key := syncDLQKey(SalesforcePushQueue)
	for _, item := range []string{"a", "b", "c"} { // list: c, b, a
		require.NoError(t, rc.LPush(ctx, key, item).Err())
	}

	replaced, err := rc.Eval(ctx, luaReplaceListItem, []string{key}, int64(-2), "b", "B").Int64()
	require.NoError(t, err)
	assert.Equal(t, int64(1), replaced)

	// A new job at the head does not move the item counted from the tail.
	require.NoError(t, rc.LPush(ctx, key, "z").Err())
	replaced, err = rc.Eval(ctx, luaReplaceListItem, []string{key}, int64(-1), "a", "A").Int64()
	require.NoError(t, err)
	assert.Equal(t, int64(1), replaced)

	// The item at the index is no longer the one that was read: nothing is written.
	replaced, err = rc.Eval(ctx, luaReplaceListItem, []string{key}, int64(-2), "b", "stale").Int64()
	require.NoError(t, err)
	assert.Equal(t, int64(0), replaced)
	replaced, err = rc.Eval(ctx, luaReplaceListItem, []string{key}, int64(-9), "x", "y").Int64()
	require.NoError(t, err)
	assert.Equal(t, int64(0), replaced, "an index out of the list is not an error")

	got, err := rc.LRange(ctx, key, 0, -1).Result()
	require.NoError(t, err)
	assert.Equal(t, []string{"z", "c", "B", "A"}, got)
}

func TestSyncService_StartRedactsDLQErrorsInTheBackground(t *testing.T) {
	rc := newDLQRedactionRedis(t)
	svc := NewSyncService(rc, nil, 1, logging.GetLogger())
	ctx := context.Background()
	key := syncDLQKey(SalesforcePushQueue)
	_, want := pushDLQItems(t, rc, key, SalesforcePushQueue,
		[]string{"salesforce API status 500: " + dlqTestCitizenBody, "jwt expired"})

	svc.startDLQErrorRedaction()
	require.NotNil(t, svc.cancelDLQRedaction)
	t.Cleanup(svc.cancelDLQRedaction)

	require.Eventually(t, func() bool {
		got, err := rc.LRange(ctx, key, 0, -1).Result()
		return err == nil && len(got) == len(want) && got[0] == want[0] && got[1] == want[1]
	}, 5*time.Second, 20*time.Millisecond)
}

// TestSyncService_StartRunsTheRedaction guards the wiring: Start must sweep the DLQs.
func TestSyncService_StartRunsTheRedaction(t *testing.T) {
	rc := newDLQRedactionRedis(t)
	setupTestEnvironment()
	if config.MongoDB == nil {
		t.Skip("Skipping sync service Start test: MongoDB not initialized")
	}
	svc := NewSyncService(rc, config.MongoDB, 1, logging.GetLogger())
	ctx := context.Background()
	key := syncDLQKey(SalesforcePushQueue)
	_, want := pushDLQItems(t, rc, key, SalesforcePushQueue, []string{"salesforce API status 500: " + dlqTestCitizenBody})

	svc.Start()
	defer svc.Stop()

	require.Eventually(t, func() bool {
		got, err := rc.LRange(ctx, key, 0, -1).Result()
		return err == nil && len(got) == 1 && got[0] == want[0]
	}, 5*time.Second, 20*time.Millisecond)
}
