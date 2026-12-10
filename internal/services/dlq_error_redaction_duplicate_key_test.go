package services

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
)

// DEV-1067: before DEV-1058 the error of a write that violated a unique index on a CPF or a phone
// kept the text of the MongoDB duplicate key error (E11000), which repeats the values of the key.

// Synthetic personal data, different from the CPF in original_job.key that dlqTestItem writes
// (dlqTestCPF), so that an assertion on the whole item cannot be satisfied by the job key.
const (
	dlqDupKeyCPF    = "00000030043"
	dlqDupKeyPhone  = "5521900000042"
	dlqDupKeyMemory = "preferencias-sintetica"
)

var dlqDupKeyValues = []string{dlqDupKeyCPF, dlqDupKeyPhone, dlqDupKeyMemory}

// assertNoDuplicateKeyValues checks that text holds nothing of the server message of an E11000:
// not the marker, not the values, not the database and collection it names.
func assertNoDuplicateKeyValues(t *testing.T, text string) {
	t.Helper()
	for _, forbidden := range append([]string{"dup key", "E11000", "duplicate key error collection", "rmi_test.", "rmi."}, dlqDupKeyValues...) {
		assert.NotContains(t, text, forbidden)
	}
}

func TestRedactMongoDuplicateKey_RewritesTheKeyValues(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "upsert of salesforce_sync into self_declared, as the issue records it",
			in:   `failed to apply salesforce delta to self_declared: write exception: write errors: [E11000 duplicate key error collection: rmi.self_declared index: cpf_1 dup key: { cpf: "` + dlqDupKeyCPF + `" }]`,
			want: `failed to apply salesforce delta to self_declared: write exception: write errors: [duplicate key error (code 11000, index cpf_1)]`,
		},
		{
			name: "phone verification, CPF and phone",
			in:   `failed to create verification record: write exception: write errors: [E11000 duplicate key error collection: rmi.phone_verifications index: cpf_1_phone_number_1 dup key: { cpf: "` + dlqDupKeyCPF + `", phone_number: "` + dlqDupKeyPhone + `" }]`,
			want: `failed to create verification record: write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]`,
		},
		{
			name: "chat memory, phone and memory name",
			in:   `write exception: write errors: [E11000 duplicate key error collection: rmi.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "` + dlqDupKeyPhone + `", memory_name: "` + dlqDupKeyMemory + `" }]`,
			want: `write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]`,
		},
		{
			name: "newer servers wrap the update error",
			in:   `failed to upsert user config: write exception: write errors: [Plan executor error during update :: caused by :: E11000 duplicate key error collection: rmi.user_config index: cpf_1 dup key: { cpf: "` + dlqDupKeyCPF + `" }]`,
			want: `failed to upsert user config: write exception: write errors: [Plan executor error during update :: caused by :: duplicate key error (code 11000, index cpf_1)]`,
		},
		{
			name: "command error without driver brackets",
			in:   `(DuplicateKey) E11000 duplicate key error collection: rmi.citizens index: cpf_1 dup key: { cpf: "` + dlqDupKeyCPF + `" }`,
			want: `(DuplicateKey) duplicate key error (code 11000, index cpf_1)`,
		},
		{
			name: "bulk write with two errors keeps the first context and drops both values",
			in:   `bulk write exception: write errors: [E11000 duplicate key error collection: rmi.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "` + dlqDupKeyPhone + `", memory_name: "a" }, E11000 duplicate key error collection: rmi.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "5521900000043", memory_name: "b" }]`,
			want: `bulk write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]`,
		},
		{
			name: "values with quotes, braces and the marker itself are cut, never read",
			in:   `write exception: write errors: [E11000 duplicate key error collection: rmi.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "` + dlqDupKeyPhone + `", memory_name: "a"}b } dup key: { ` + dlqDupKeyMemory + `" }]`,
			want: `write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]`,
		},
		{
			name: "text after the server message is dropped with it",
			in:   `write exception: write errors: [E11000 duplicate key error collection: rmi.self_declared index: cpf_1 dup key: { cpf: "` + dlqDupKeyCPF + `" }]: retry later for ` + dlqDupKeyCPF,
			want: `write exception: write errors: [duplicate key error (code 11000, index cpf_1)]`,
		},
		{
			name: "no E11000 head: nothing before the marker is kept",
			in:   `odd wrapper for ` + dlqDupKeyCPF + `: duplicate key error collection: rmi.self_declared index: cpf_1 dup key: { cpf: "` + dlqDupKeyCPF + `" }`,
			want: `duplicate key error (code 11000, index cpf_1)`,
		},
		{
			name: "unreadable index name is dropped, the code stays",
			in:   `write exception: write errors: [E11000 duplicate key error collection: rmi.self_declared index: cpf 1 (` + dlqDupKeyCPF + `) dup key: { cpf: "` + dlqDupKeyCPF + `" }]`,
			want: `write exception: write errors: [duplicate key error (code 11000)]`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := redactMongoDuplicateKey(tt.in)
			require.True(t, changed)
			assert.Equal(t, tt.want, got)
			assertNoDuplicateKeyValues(t, got)
			assert.Contains(t, got, "code 11000")

			again, changedAgain := redactMongoDuplicateKey(got)
			assert.False(t, changedAgain, "a second pass changes nothing")
			assert.Equal(t, got, again)
		})
	}
}

func TestRedactMongoDuplicateKey_LeavesOtherTextAlone(t *testing.T) {
	for _, text := range []string{
		"",
		"jwt expired",
		"mongo timeout",
		"failed to apply salesforce delta to self_declared: context deadline exceeded",
		// The form DEV-1058 writes: what the sweep produces, and nothing to cut.
		"failed to apply salesforce delta to self_declared: write exception: write errors: [duplicate key error (code 11000, index cpf_1)]",
		"duplicate key error (code 11000)",
		// A duplicate key text without key values has nothing to redact.
		"E11000 duplicate key error collection: rmi.self_declared index: cpf_1",
		// The Salesforce forms of DEV-1030 and DEV-1035.
		"salesforce patch failed: salesforce API status 400: DADOS_INVALIDOS (campo inválido)",
		"salesforce API status 500 (response body: 120 bytes, keys: email,nome)",
		"failed to execute salesforce request: PATCH: dial tcp 10.1.2.3:443: connect: connection refused",
	} {
		got, changed := redactMongoDuplicateKey(text)
		assert.False(t, changed, text)
		assert.Equal(t, text, got, text)
	}
}

func TestRedactDLQErrorText_BodyURLAndKeyInOneText(t *testing.T) {
	// A text a retry chain could build: the transport error of the Salesforce request (URL with the
	// CPF) and, later in the same text, the duplicate key error of the local write.
	in := `salesforce patch failed: failed to execute salesforce request: Patch "https://sf.example.invalid/api/private/cidadao/` + dlqDupKeyCPF +
		`": dial tcp 10.1.2.3:443: connect: connection refused; failed to apply salesforce delta to self_declared: write exception: write errors: [E11000 duplicate key error collection: rmi.self_declared index: cpf_1 dup key: { cpf: "` + dlqDupKeyCPF + `" }]`
	got, changed := redactDLQErrorText(in)
	require.True(t, changed)
	assert.NotContains(t, got, dlqDupKeyCPF)
	assert.NotContains(t, got, "/api/private")
	assert.NotContains(t, got, "dup key")
	assert.Contains(t, got, "index cpf_1")

	again, changedAgain := redactDLQErrorText(got)
	assert.False(t, changedAgain)
	assert.Equal(t, got, again)

	// The Salesforce forms still go through the same entry point.
	body, changed := redactDLQErrorText("salesforce API status 500: " + dlqTestCitizenBody)
	require.True(t, changed)
	assertNoPersonalValue(t, body)
}

func TestRedactDLQItemError_RewritesTheDuplicateKeyAndKeepsTheRest(t *testing.T) {
	oldError := `failed to apply salesforce delta to self_declared: write exception: write errors: [E11000 duplicate key error collection: rmi.self_declared index: cpf_1 dup key: { cpf: "` + dlqDupKeyCPF + `" }]`
	newError := `failed to apply salesforce delta to self_declared: write exception: write errors: [duplicate key error (code 11000, index cpf_1)]`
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
			item: `{"original_job":{"id":"j1","type":"salesforce_sync","key":"` + dlqTestCPF + `","data":{"big":12345678901234567890,"html":"<b>&</b>"},"retry_count":3},"error":` + string(quotedOld) + `,"failed_at":"2026-12-09T12:00:00.123456789-03:00"}`,
		},
		{
			name: "error first and extra spaces",
			item: `{ "error" : ` + string(quotedOld) + ` , "failed_at" : "2026-12-09T12:00:00Z", "original_job" : {"data":{"n":1.50}} }`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := redactDLQItemError(tt.item)
			require.True(t, changed)
			assert.Equal(t, strings.Replace(tt.item, string(quotedOld), string(quotedNew), 1), got,
				"only the value of error may change, the other bytes stay")

			var decoded DLQJob
			require.NoError(t, json.Unmarshal([]byte(got), &decoded))
			assert.Equal(t, newError, decoded.Error)
			assertNoDuplicateKeyValues(t, decoded.Error)

			again, changedAgain := redactDLQItemError(got)
			assert.False(t, changedAgain)
			assert.Equal(t, got, again)
		})
	}
}

func TestRedactDLQItemError_RealDLQJobWithTheDuplicateKey(t *testing.T) {
	job := DLQJob{
		OriginalJob: SyncJob{
			ID:         "job-1",
			Type:       SalesforceSyncQueue,
			Key:        dlqDupKeyCPF,
			Data:       map[string]interface{}{"cpf": dlqDupKeyCPF, "contador": float64(7)},
			Timestamp:  time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
			RetryCount: 3,
			MaxRetries: 3,
		},
		Error:    `failed to apply salesforce delta to self_declared: write exception: write errors: [E11000 duplicate key error collection: rmi.self_declared index: cpf_1 dup key: { cpf: "` + dlqDupKeyCPF + `" }]`,
		FailedAt: time.Date(2026, 12, 9, 12, 1, 0, 0, time.UTC),
	}
	raw, err := json.Marshal(job)
	require.NoError(t, err)

	got, changed := redactDLQItemError(string(raw))
	require.True(t, changed)

	var decoded DLQJob
	require.NoError(t, json.Unmarshal([]byte(got), &decoded))
	assert.Equal(t, "failed to apply salesforce delta to self_declared: write exception: write errors: [duplicate key error (code 11000, index cpf_1)]", decoded.Error)
	assertNoDuplicateKeyValues(t, decoded.Error)
	// original_job is the job as it ran (data of the citizen by design of the DLQ): untouched.
	assert.Equal(t, job.OriginalJob, decoded.OriginalJob)
	assert.True(t, decoded.FailedAt.Equal(job.FailedAt))
	assert.Less(t, strings.Index(got, `"original_job"`), strings.Index(got, `"error"`), "field order is kept")
	assert.Less(t, strings.Index(got, `"error"`), strings.Index(got, `"failed_at"`), "field order is kept")
}

func TestRedactDLQItemError_LeavesTheDuplicateKeyFormOfDEV1058Alone(t *testing.T) {
	for _, errText := range []string{
		"failed to apply salesforce delta to self_declared: write exception: write errors: [duplicate key error (code 11000, index cpf_1)]",
		"duplicate key error (code 11000)",
		"mongo timeout",
	} {
		item := dlqTestItem(t, SalesforceSyncQueue, 1, errText)
		got, changed := redactDLQItemError(item)
		assert.False(t, changed, errText)
		assert.Equal(t, item, got, errText)
	}
}

// realDuplicateKeyError makes a real MongoDB return the E11000 of an upsert into a collection with
// a unique index on cpf, the way the salesforce_sync delta did before DEV-1058, and returns the
// raw driver error. It skips where no MongoDB is configured (the PR quality gate has one).
func realDuplicateKeyError(t *testing.T, cpf string) error {
	t.Helper()
	setupTestEnvironment()
	if config.MongoDB == nil {
		t.Skip("Skipping real MongoDB duplicate key test: MongoDB not initialized")
	}
	ctx := context.Background()
	coll := config.MongoDB.Collection("dlq_duplicate_key_sweep_test")
	require.NoError(t, coll.Drop(ctx))
	t.Cleanup(func() { _ = coll.Drop(context.Background()) })

	_, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "cpf", Value: 1}},
		Options: options.Index().SetName("cpf_1").SetUnique(true),
	})
	require.NoError(t, err)
	_, err = coll.InsertOne(ctx, bson.M{"cpf": cpf})
	require.NoError(t, err)

	// The filter does not match the existing document (extra condition), so the upsert inserts a
	// second document with the same cpf.
	_, err = coll.UpdateOne(ctx, bson.M{"cpf": cpf, "salesforce_updated_at": "x"},
		bson.M{"$set": bson.M{"updated_at": time.Now()}}, options.Update().SetUpsert(true))
	require.Error(t, err)
	require.True(t, mongo.IsDuplicateKeyError(err))
	return err
}

// assertRealDuplicateKeyRewritten checks the error of a DLQ item rewritten from the text a real
// MongoDB returned. The wording between the driver's "write errors: [" and the server message
// depends on the server version (newer ones add "Plan executor error during update :: caused by ::"
// and pii.RedactDuplicateKey keeps it), so the text is checked by what must hold on every version:
// the caller and driver prefix stay, the key values and the server message are gone, and the code
// and the index name are the last thing before the closing bracket.
func assertRealDuplicateKeyRewritten(t *testing.T, got string) {
	t.Helper()
	assert.True(t, strings.HasPrefix(got, "failed to apply salesforce delta to self_declared: write exception: write errors: ["), got)
	assert.True(t, strings.HasSuffix(got, "duplicate key error (code 11000, index cpf_1)]"), got)
	assertNoDuplicateKeyValues(t, got)
	assert.NotContains(t, got, "dlq_duplicate_key_sweep_test", "the collection of the server message is gone")
}

func TestRedactDLQItemError_RealMongoDuplicateKeyError(t *testing.T) {
	err := realDuplicateKeyError(t, dlqDupKeyCPF)
	oldError := fmt.Errorf("failed to apply salesforce delta to self_declared: %w", err).Error()
	require.Contains(t, oldError, "E11000", "the real driver text is what the old code stored")
	require.Contains(t, oldError, dlqDupKeyCPF, "the real driver text carries the value of the key")

	job := DLQJob{
		OriginalJob: SyncJob{ID: "job-real", Type: SalesforceSyncQueue, Key: "chave-do-job", RetryCount: 3},
		Error:       oldError,
		FailedAt:    time.Date(2026, 12, 9, 12, 1, 0, 0, time.UTC),
	}
	raw, marshalErr := json.Marshal(job)
	require.NoError(t, marshalErr)

	got, changed := redactDLQItemError(string(raw))
	require.True(t, changed)

	var decoded DLQJob
	require.NoError(t, json.Unmarshal([]byte(got), &decoded))
	assertRealDuplicateKeyRewritten(t, decoded.Error)
	assert.NotContains(t, got, dlqDupKeyCPF)
	assert.NotContains(t, got, "dup key")

	again, changedAgain := redactDLQItemError(got)
	assert.False(t, changedAgain)
	assert.Equal(t, got, again)
}

func TestSyncService_RedactDLQErrors_RewritesTheDuplicateKeyOfDirtyItems(t *testing.T) {
	rc := newDLQRedactionRedis(t)
	svc := NewSyncService(rc, nil, 1, logging.GetLogger())
	ctx := context.Background()

	selfDeclared := `failed to apply salesforce delta to self_declared: write exception: write errors: [E11000 duplicate key error collection: rmi.self_declared index: cpf_1 dup key: { cpf: "` + dlqDupKeyCPF + `" }]`
	selfDeclaredWant := `failed to apply salesforce delta to self_declared: write exception: write errors: [duplicate key error (code 11000, index cpf_1)]`
	verification := `failed to create verification record: write exception: write errors: [E11000 duplicate key error collection: rmi.phone_verifications index: cpf_1_phone_number_1 dup key: { cpf: "` + dlqDupKeyCPF + `", phone_number: "` + dlqDupKeyPhone + `" }]`
	verificationWant := `failed to create verification record: write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]`
	memory := `write exception: write errors: [E11000 duplicate key error collection: rmi.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "` + dlqDupKeyPhone + `", memory_name: "` + dlqDupKeyMemory + `" }]`
	memoryWant := `write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]`
	salesforceBody := "salesforce patch failed: salesforce API status 500: " + dlqTestCitizenBody
	salesforceBodyWant := fmt.Sprintf("salesforce patch failed: salesforce API status 500 (response body: %d bytes, keys: dataNascimento,email,endereco,nome,telefone)", len(dlqTestCitizenBody))

	// Each dirty text, the text the sweep must leave, and clean texts that stay as they are. 450
	// items span three LRANGE pages (200, 200, 50), dirty and clean ones alternating across them.
	dirty := []struct{ old, want string }{
		{selfDeclared, selfDeclaredWant},
		{verification, verificationWant},
		{memory, memoryWant},
		{salesforceBody, salesforceBodyWant}, // the earlier sweeps keep working
	}
	clean := []string{
		selfDeclaredWant, // the form DEV-1058 writes
		"jwt expired",
		"failed to apply salesforce delta to self_declared: context deadline exceeded",
	}
	errTexts := make([]string, 450)
	wantTexts := make([]string, len(errTexts))
	wantRewritten := 0
	for i := range errTexts {
		if i%2 == 0 {
			pair := dirty[(i/2)%len(dirty)]
			errTexts[i], wantTexts[i] = pair.old, pair.want
			wantRewritten++
		} else {
			errTexts[i] = clean[(i/2)%len(clean)]
			wantTexts[i] = errTexts[i]
		}
	}

	// push LPUSHes the items the way moveToDLQ does, so that the list reads in the order of texts
	// (head first) and item n carries texts[n].
	push := func(key, queue string, texts []string) {
		for i := len(texts) - 1; i >= 0; i-- {
			require.NoError(t, rc.LPush(ctx, key, dlqTestItem(t, queue, i, texts[i])).Err())
		}
	}
	wantItems := func(queue string, wants []string) []string {
		items := make([]string, len(wants))
		for i, want := range wants {
			items[i] = dlqTestItem(t, queue, i, want)
		}
		return items
	}

	syncKey := syncDLQKey(SalesforceSyncQueue)
	push(syncKey, SalesforceSyncQueue, errTexts)
	// The key older versions wrote the reliable queues to, and a queue that is not reliable.
	legacyKey := "sync:dlq:" + SalesforceSyncQueue
	push(legacyKey, SalesforceSyncQueue, []string{memory, clean[1], verification})
	otherKey := syncDLQKey("user_config")
	push(otherKey, "user_config", []string{"mongo timeout", selfDeclared})

	stats := svc.redactDLQErrors(ctx)
	assert.Equal(t, wantRewritten+2+1, stats.Rewritten)
	assert.Equal(t, 450+3+2, stats.Inspected)
	assert.Zero(t, stats.Conflicts)

	for key, want := range map[string][]string{
		syncKey:   wantItems(SalesforceSyncQueue, wantTexts),
		legacyKey: wantItems(SalesforceSyncQueue, []string{memoryWant, clean[1], verificationWant}),
		otherKey:  wantItems("user_config", []string{"mongo timeout", selfDeclaredWant}),
	} {
		got, err := rc.LRange(ctx, key, 0, -1).Result()
		require.NoError(t, err)
		assert.Equal(t, want, got, "list %s: same order, only the dirty errors rewritten, the rest of each item identical", key)
		for _, item := range got {
			var decoded DLQJob
			require.NoError(t, json.Unmarshal([]byte(item), &decoded))
			assertNoDuplicateKeyValues(t, decoded.Error)
			assertNoPersonalValue(t, decoded.Error)
		}
	}

	// LRANGE of the DLQ shows the code and the index, as the acceptance criterion asks.
	items, err := rc.LRange(ctx, otherKey, 0, -1).Result()
	require.NoError(t, err)
	var last DLQJob
	require.NoError(t, json.Unmarshal([]byte(items[1]), &last))
	assert.Contains(t, last.Error, "code 11000")
	assert.Contains(t, last.Error, "index cpf_1")
	assert.Equal(t, "user_config", last.OriginalJob.Type)
	assert.Equal(t, 3, last.OriginalJob.RetryCount)

	again := svc.redactDLQErrors(ctx)
	assert.Zero(t, again.Rewritten, "a second run finds nothing to rewrite")
	assert.Equal(t, stats.Inspected, again.Inspected)
	got, err := rc.LRange(ctx, syncKey, 0, -1).Result()
	require.NoError(t, err)
	assert.Equal(t, wantItems(SalesforceSyncQueue, wantTexts), got)
}

func TestSyncService_RedactDLQErrors_RewritesARealMongoDuplicateKeyItem(t *testing.T) {
	driverErr := realDuplicateKeyError(t, dlqDupKeyCPF)
	rc := newDLQRedactionRedis(t)
	svc := NewSyncService(rc, nil, 1, logging.GetLogger())
	ctx := context.Background()
	key := syncDLQKey(SalesforceSyncQueue)

	// moveToDLQ of the versions before DEV-1058: the error text of the job, unmodified.
	job := DLQJob{
		OriginalJob: SyncJob{ID: "job-real", Type: SalesforceSyncQueue, Key: "chave-do-job", RetryCount: 3},
		Error:       fmt.Errorf("failed to apply salesforce delta to self_declared: %w", driverErr).Error(),
		FailedAt:    time.Date(2026, 12, 9, 12, 1, 0, 0, time.UTC),
	}
	raw, err := json.Marshal(job)
	require.NoError(t, err)
	require.NoError(t, rc.LPush(ctx, key, string(raw)).Err())
	require.Contains(t, string(raw), "dup key", "the stored item holds the server message before the sweep")

	stats := svc.redactDLQErrors(ctx)
	assert.Equal(t, 1, stats.Rewritten)
	assert.Zero(t, stats.Conflicts)

	items, err := rc.LRange(ctx, key, 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.NotContains(t, items[0], dlqDupKeyCPF)
	assert.NotContains(t, items[0], "dup key")
	var decoded DLQJob
	require.NoError(t, json.Unmarshal([]byte(items[0]), &decoded))
	assertRealDuplicateKeyRewritten(t, decoded.Error)
	assert.Equal(t, job.OriginalJob, decoded.OriginalJob)

	again := svc.redactDLQErrors(ctx)
	assert.Zero(t, again.Rewritten)
	after, err := rc.LRange(ctx, key, 0, -1).Result()
	require.NoError(t, err)
	assert.Equal(t, items, after)
}
