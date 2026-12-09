package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prefeitura-rio/app-rmi/internal/clients"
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

// dlqTestCPF is the synthetic citizen identifier the Salesforce request URLs of the DEV-1042 tests
// carry in their path (the same value dlqTestItem puts in original_job.key).
const dlqTestCPF = "11144477735"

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

// assertNoRequestURL checks the text carries neither the synthetic CPF nor any part of a request URL.
func assertNoRequestURL(t *testing.T, text string) {
	t.Helper()
	assert.NotContains(t, text, dlqTestCPF)
	assert.NotContains(t, text, "/api/private")
	assert.NotContains(t, text, "://")
	assert.NotContains(t, text, "sf.example.invalid")
}

func TestRedactSalesforceRequestURL_RewritesTheURL(t *testing.T) {
	const host = "https://sf.example.invalid"
	const refused = "dial tcp 10.1.2.3:443: connect: connection refused"
	const timeout = "context deadline exceeded (Client.Timeout exceeded while awaiting headers)"

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "get of the citizen",
			in:   `failed to execute salesforce request: Get "` + host + `/api/private/cidadao/` + dlqTestCPF + `": ` + refused,
			want: `failed to execute salesforce request: GET: ` + refused,
		},
		{
			name: "patch of the citizen, wrapped by the push handler",
			in:   `salesforce patch failed: failed to execute salesforce request: Patch "` + host + `/api/private/cidadao/` + dlqTestCPF + `": ` + refused,
			want: `salesforce patch failed: failed to execute salesforce request: PATCH: ` + refused,
		},
		{
			name: "create-or-update has no identifier in the path",
			in:   `salesforce create-or-update after 404 failed: failed to execute salesforce request: Post "` + host + `/api/private/cidadao": ` + refused,
			want: `salesforce create-or-update after 404 failed: failed to execute salesforce request: POST: ` + refused,
		},
		{
			name: "anonimizar",
			in:   `failed to execute salesforce request: Post "` + host + `/api/private/cidadao/` + dlqTestCPF + `/anonimizar": ` + timeout,
			want: `failed to execute salesforce request: POST: ` + timeout,
		},
		{
			name: "exportar",
			in:   `failed to execute salesforce request: Get "` + host + `/api/private/cidadao/` + dlqTestCPF + `/exportar": ` + timeout,
			want: `failed to execute salesforce request: GET: ` + timeout,
		},
		{
			name: "consentimento",
			in:   `failed to execute salesforce request: Patch "` + host + `/api/private/cidadao/` + dlqTestCPF + `/consentimento": context deadline exceeded`,
			want: `failed to execute salesforce request: PATCH: context deadline exceeded`,
		},
		{
			name: "identifier in the query string and a port",
			in:   `failed to execute salesforce request: Get "http://127.0.0.1:8443/api/private/chamados?cpf=` + dlqTestCPF + `": EOF`,
			want: `failed to execute salesforce request: GET: EOF`,
		},
		{
			name: "put and delete keep the method",
			in:   `failed to execute salesforce request: Put "` + host + `/x/` + dlqTestCPF + `": EOF`,
			want: `failed to execute salesforce request: PUT: EOF`,
		},
		{
			name: "quote and backslash inside the quoted URL",
			in:   `failed to execute salesforce request: Get "` + host + `/a\"b\\` + dlqTestCPF + `": ` + refused,
			want: `failed to execute salesforce request: GET: ` + refused,
		},
		{
			name: "cause after the retry join of the sync worker",
			in:   "maximum retries exceeded\nfailed to execute salesforce request: Patch \"" + host + "/api/private/cidadao/" + dlqTestCPF + "\": " + refused,
			want: "maximum retries exceeded\nfailed to execute salesforce request: PATCH: " + refused,
		},
		{
			name: "two request errors in one text",
			in: `failed to execute salesforce request: Get "` + host + `/api/private/cidadao/` + dlqTestCPF + `": ` + refused +
				"\n" + `failed to execute salesforce request: Patch "` + host + `/api/private/cidadao/` + dlqTestCPF + `": ` + timeout,
			want: `failed to execute salesforce request: GET: ` + refused + "\n" + `failed to execute salesforce request: PATCH: ` + timeout,
		},
		{
			name: "request that could not be built keeps only the reason",
			in:   `failed to create salesforce request: parse "https://sf host/api/private/cidadao/` + dlqTestCPF + `": invalid character " " in host name`,
			want: `failed to create salesforce request: invalid character " " in host name`,
		},
		{
			name: "request that could not be built, wrapped",
			in:   `salesforce patch failed: failed to create salesforce request: parse "https://sf.example.invalid:abc/api/private/cidadao/` + dlqTestCPF + `": invalid port ":abc" after host`,
			want: `salesforce patch failed: failed to create salesforce request: invalid port ":abc" after host`,
		},
		{
			name: "cause that still holds a URL is dropped",
			in:   `failed to execute salesforce request: Get "` + host + `/api/private/cidadao/` + dlqTestCPF + `": failed to parse Location header "` + host + `/api/private/cidadao/` + dlqTestCPF + `": bad`,
			want: `failed to execute salesforce request: GET: request failed`,
		},
		{
			name: "empty cause",
			in:   `failed to execute salesforce request: Get "` + host + `/api/private/cidadao/` + dlqTestCPF + `": `,
			want: `failed to execute salesforce request: GET: request failed`,
		},
		{
			name: "cause that looks like a url error is not kept, so a second pass cannot misread it",
			in:   `failed to create salesforce request: parse "` + host + `/api/private/cidadao/` + dlqTestCPF + `": Foo "bar" baz`,
			want: `failed to create salesforce request: request failed`,
		},
		{
			name: "nil cause as fmt prints it",
			in:   `failed to create salesforce request: parse "` + host + `/api/private/cidadao/` + dlqTestCPF + `": %!s(<nil>)`,
			want: `failed to create salesforce request: request failed`,
		},
		{
			name: "no cause after the URL",
			in:   `failed to execute salesforce request: Get "` + host + `/api/private/cidadao/` + dlqTestCPF + `"`,
			want: `failed to execute salesforce request: GET: request failed`,
		},
		{
			name: "text cut inside the URL",
			in:   `failed to execute salesforce request: Get "` + host + `/api/private/cidadao/11144`,
			want: `failed to execute salesforce request: GET: request failed`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := redactSalesforceRequestURL(tt.in)
			assert.True(t, changed)
			assert.Equal(t, tt.want, got)
			assertNoRequestURL(t, got)

			again, changedAgain := redactSalesforceRequestURL(got)
			assert.False(t, changedAgain, "the safe form must be left alone")
			assert.Equal(t, got, again)

			viaError, changedViaError := redactSalesforceError(tt.in)
			assert.True(t, changedViaError)
			assert.Equal(t, tt.want, viaError)
		})
	}
}

func TestRedactSalesforceRequestURL_LeavesSafeTextAlone(t *testing.T) {
	tests := []struct {
		name string
		in   string
	}{
		{"transport error since DEV-1035", "failed to execute salesforce request: PATCH: dial tcp 10.1.2.3:443: connect: connection refused"},
		{"transport error with a timeout cause", "salesforce patch failed: failed to execute salesforce request: GET: context deadline exceeded (Client.Timeout exceeded while awaiting headers)"},
		{"request error since DEV-1035", `failed to create salesforce request: invalid character " " in host name`},
		{"request error with a quoted value in the reason", `failed to create salesforce request: invalid port ":abc" after host`},
		{"request error without URL error", `failed to create salesforce request: net/http: invalid method "FOO BAR"`},
		{"request error, request failed", "failed to create salesforce request: request failed"},
		{"read error", "failed to read salesforce response: unexpected EOF"},
		{"envelope", "salesforce patch failed: salesforce API status 400: DADOS_INVALIDOS (O campo Telefone 1 é obrigatório.)"},
		{"summary", "salesforce API status 500 (response body: 120 bytes, keys: email,nome)"},
		{"marker words in other text", "retry: failed to execute salesforce request later"},
		{"static message", "salesforce push failed: bearer token expired"},
		{"other error with a URL", `redis: Get "http://localhost:6379/x": connection refused`},
		{"empty", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := redactSalesforceRequestURL(tt.in)
			assert.False(t, changed)
			assert.Equal(t, tt.in, got)

			viaError, changedViaError := redactSalesforceError(tt.in)
			assert.False(t, changedViaError)
			assert.Equal(t, tt.in, viaError)
		})
	}
}

// TestRedactSalesforceError_BodyAndURL checks the two redactions compose on one text.
func TestRedactSalesforceError_BodyAndURL(t *testing.T) {
	in := `failed to execute salesforce request: Patch "https://sf.example.invalid/api/private/cidadao/` + dlqTestCPF + `": EOF` +
		"\nsalesforce API status 500: " + dlqTestCitizenBody
	got, changed := redactSalesforceError(in)
	require.True(t, changed)
	assert.Equal(t, "failed to execute salesforce request: PATCH: EOF\n"+
		fmt.Sprintf("salesforce API status 500 (response body: %d bytes, keys: dataNascimento,email,endereco,nome,telefone)", len(dlqTestCitizenBody)), got)
	assertNoRequestURL(t, got)
	assertNoPersonalValue(t, got)
}

// oldSalesforceRequestError builds the error the client returned before DEV-1035 for a failed
// exchange: the *url.Error of the real http.Client, wrapped as "failed to execute salesforce
// request: %w". This is the text the DLQ items of that time hold.
func oldSalesforceRequestError(t *testing.T, httpClient *http.Client, method, rawURL string) string {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, nil)
	require.NoError(t, err)
	resp, err := httpClient.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	return fmt.Errorf("failed to execute salesforce request: %w", err).Error()
}

// closedServerURL returns the URL of a server that is no longer listening.
func closedServerURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := srv.URL
	srv.Close()
	return closedURL
}

// TestRedactSalesforceRequestURL_RealErrorsMatchTheClientSinceDEV1035 builds the old text with the
// real net/http (a closed server, as the issue describes) and compares the rewrite with what the
// current client returns for the same failure: the DLQ item of the past reads like a new one.
func TestRedactSalesforceRequestURL_RealErrorsMatchTheClientSinceDEV1035(t *testing.T) {
	ctx := context.Background()
	baseURL := closedServerURL(t)
	client := clients.NewSalesforceClient(baseURL, time.Second, clients.StaticBearerToken("jwt"))
	httpClient := &http.Client{Timeout: time.Second}

	cases := []struct {
		name   string
		method string
		path   string
		call   func() error
	}{
		{"get", http.MethodGet, "/api/private/cidadao/" + dlqTestCPF, func() error { _, err := client.GetCidadao(ctx, dlqTestCPF); return err }},
		{"patch", http.MethodPatch, "/api/private/cidadao/" + dlqTestCPF, func() error {
			_, err := client.PatchCidadao(ctx, dlqTestCPF, clients.NewSalesforcePatch().Put("email", "a@b.com"))
			return err
		}},
		{"create", http.MethodPost, "/api/private/cidadao", func() error {
			_, err := client.CreateOrUpdateCidadao(ctx, &clients.SalesforceCidadaoCreateRequest{CPF: dlqTestCPF})
			return err
		}},
		{"exportar", http.MethodGet, "/api/private/cidadao/" + dlqTestCPF + "/exportar", func() error { _, err := client.ExportarCidadao(ctx, dlqTestCPF); return err }},
		{"anonimizar", http.MethodPost, "/api/private/cidadao/" + dlqTestCPF + "/anonimizar", func() error { _, err := client.AnonimizarCidadao(ctx, dlqTestCPF); return err }},
		{"consentimento", http.MethodPatch, "/api/private/cidadao/" + dlqTestCPF + "/consentimento", func() error {
			return client.PatchCidadaoConsentimento(ctx, dlqTestCPF, &clients.SalesforceConsentimentoPatchRequest{Categoria: "PREF_X", Acao: "optin"})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old := oldSalesforceRequestError(t, httpClient, tc.method, baseURL+tc.path)
			if strings.Contains(tc.path, dlqTestCPF) {
				require.Contains(t, old, dlqTestCPF, "the old text carries the identifier")
			}
			err := tc.call()
			require.Error(t, err)

			got, changed := redactSalesforceRequestURL(old)
			assert.True(t, changed)
			assert.Equal(t, err.Error(), got, "the rewrite of the old text is the text the client returns now")
			assertNoRequestURL(t, got)
			assert.Contains(t, got, "connection refused", "the cause stays")
		})
	}
}

func TestRedactSalesforceRequestURL_RealTimeoutAndInvalidURLMatchTheClientSinceDEV1035(t *testing.T) {
	ctx := context.Background()

	t.Run("client timeout", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(func() {
			close(release)
			srv.Close()
		})
		timeout := 150 * time.Millisecond
		old := oldSalesforceRequestError(t, &http.Client{Timeout: timeout}, http.MethodGet, srv.URL+"/api/private/cidadao/"+dlqTestCPF)
		require.Contains(t, old, dlqTestCPF)

		client := clients.NewSalesforceClient(srv.URL, timeout, clients.StaticBearerToken("jwt"))
		_, err := client.GetCidadao(ctx, dlqTestCPF)
		require.Error(t, err)

		got, changed := redactSalesforceRequestURL(old)
		assert.True(t, changed)
		assert.Equal(t, err.Error(), got)
		assert.Contains(t, got, "deadline exceeded")
		assertNoRequestURL(t, got)
	})

	t.Run("request that cannot be built", func(t *testing.T) {
		const badBase = "https://sf.example.invalid host"
		_, buildErr := http.NewRequest(http.MethodGet, badBase+"/api/private/cidadao/"+dlqTestCPF, nil)
		require.Error(t, buildErr)
		old := fmt.Errorf("failed to create salesforce request: %w", buildErr).Error()
		require.Contains(t, old, dlqTestCPF, "the old text echoes the URL")

		client := clients.NewSalesforceClient(badBase, time.Second, clients.StaticBearerToken("jwt"))
		_, err := client.GetCidadao(ctx, dlqTestCPF)
		require.Error(t, err)

		got, changed := redactSalesforceRequestURL(old)
		assert.True(t, changed)
		assert.Equal(t, err.Error(), got)
		assert.Contains(t, got, "invalid character")
		assertNoRequestURL(t, got)
	})
}

func TestRedactDLQItemError_RewritesTheRequestURLAndKeepsTheRest(t *testing.T) {
	oldError := `salesforce patch failed: failed to execute salesforce request: Patch "https://sf.example.invalid/api/private/cidadao/` + dlqTestCPF + `": dial tcp 10.1.2.3:443: connect: connection refused`
	newError := `salesforce patch failed: failed to execute salesforce request: PATCH: dial tcp 10.1.2.3:443: connect: connection refused`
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
			item: `{"original_job":{"id":"j1","type":"salesforce_push","key":"` + dlqTestCPF + `","data":{"big":12345678901234567890,"html":"<b>&</b>"},"retry_count":3},"error":` + string(quotedOld) + `,"failed_at":"2026-12-09T12:00:00.123456789-03:00"}`,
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
			assertNoRequestURL(t, decoded.Error)

			again, changedAgain := redactDLQItemError(got)
			assert.False(t, changedAgain)
			assert.Equal(t, got, again)
		})
	}
}

func TestRedactDLQItemError_RealDLQJobWithTheRequestURL(t *testing.T) {
	job := DLQJob{
		OriginalJob: SyncJob{
			ID:         "job-1",
			Type:       SalesforcePushQueue,
			Key:        dlqTestCPF,
			Data:       map[string]interface{}{"cpf": dlqTestCPF, "contador": float64(7)},
			Timestamp:  time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
			RetryCount: 3,
			MaxRetries: 3,
		},
		Error:    `salesforce patch failed: failed to execute salesforce request: Patch "https://sf.example.invalid/api/private/cidadao/` + dlqTestCPF + `": context deadline exceeded`,
		FailedAt: time.Date(2026, 12, 9, 12, 1, 0, 0, time.UTC),
	}
	raw, err := json.Marshal(job)
	require.NoError(t, err)

	got, changed := redactDLQItemError(string(raw))
	require.True(t, changed)

	var decoded DLQJob
	require.NoError(t, json.Unmarshal([]byte(got), &decoded))
	assert.Equal(t, "salesforce patch failed: failed to execute salesforce request: PATCH: context deadline exceeded", decoded.Error)
	assertNoRequestURL(t, decoded.Error)
	// original_job is the job as it ran (data of the citizen by design of the DLQ): untouched.
	assert.Equal(t, job.OriginalJob, decoded.OriginalJob)
	assert.True(t, decoded.FailedAt.Equal(job.FailedAt))
	assert.Less(t, strings.Index(got, `"original_job"`), strings.Index(got, `"error"`), "field order is kept")
	assert.Less(t, strings.Index(got, `"error"`), strings.Index(got, `"failed_at"`), "field order is kept")
}

func TestRedactDLQItemError_LeavesSafeRequestErrorsAlone(t *testing.T) {
	for _, errText := range []string{
		"failed to execute salesforce request: PATCH: dial tcp 10.1.2.3:443: connect: connection refused",
		`failed to create salesforce request: invalid character " " in host name`,
		"salesforce patch failed: salesforce API status 400: DADOS_INVALIDOS (campo inválido)",
		"salesforce API status 500 (response body: 120 bytes, keys: email,nome)",
		"mongo timeout",
	} {
		item := dlqTestItem(t, SalesforcePushQueue, 1, errText)
		got, changed := redactDLQItemError(item)
		assert.False(t, changed, errText)
		assert.Equal(t, item, got, errText)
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

func TestSyncService_RedactDLQErrors_RewritesTheRequestURLOfTransportErrors(t *testing.T) {
	rc := newDLQRedactionRedis(t)
	svc := NewSyncService(rc, nil, 1, logging.GetLogger())
	ctx := context.Background()

	const refused = "dial tcp 10.1.2.3:443: connect: connection refused"
	const host = "https://sf.example.invalid"
	// Each dirty text, the text the sweep must leave in the item, and clean texts that stay as they are.
	pairs := []struct{ old, want string }{
		{`salesforce patch failed: failed to execute salesforce request: Patch "` + host + `/api/private/cidadao/` + dlqTestCPF + `": ` + refused,
			`salesforce patch failed: failed to execute salesforce request: PATCH: ` + refused},
		{`failed to execute salesforce request: Get "` + host + `/api/private/cidadao/` + dlqTestCPF + `": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`,
			`failed to execute salesforce request: GET: context deadline exceeded (Client.Timeout exceeded while awaiting headers)`},
		{`failed to execute salesforce request: Post "` + host + `/api/private/cidadao/` + dlqTestCPF + `/anonimizar": ` + refused,
			`failed to execute salesforce request: POST: ` + refused},
		{`failed to execute salesforce request: Get "` + host + `/api/private/cidadao/` + dlqTestCPF + `/exportar": ` + refused,
			`failed to execute salesforce request: GET: ` + refused},
		{`failed to execute salesforce request: Patch "` + host + `/api/private/cidadao/` + dlqTestCPF + `/consentimento": ` + refused,
			`failed to execute salesforce request: PATCH: ` + refused},
		{`failed to create salesforce request: parse "https://sf host/api/private/cidadao/` + dlqTestCPF + `": invalid character " " in host name`,
			`failed to create salesforce request: invalid character " " in host name`},
	}
	clean := []string{
		"failed to execute salesforce request: PATCH: " + refused,                              // DEV-1035 form
		`failed to create salesforce request: invalid character " " in host name`,              // DEV-1035 form
		"salesforce patch failed: salesforce API status 400: DADOS_INVALIDOS (campo inválido)", // envelope
		"salesforce API status 500 (response body: 120 bytes, keys: email,nome)",               // DEV-1030
		"jwt expired", // other error
		"failed to read salesforce response: unexpected EOF", // other Salesforce error
	}

	// 450 items span three LRANGE pages (200, 200, 50); dirty and clean items alternate across them.
	errTexts := make([]string, 450)
	wantTexts := make([]string, len(errTexts))
	wantRewritten := 0
	for i := range errTexts {
		if i%2 == 0 {
			pair := pairs[(i/2)%len(pairs)]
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

	pushKey := syncDLQKey(SalesforcePushQueue)
	push(pushKey, SalesforcePushQueue, errTexts)
	// The key older versions wrote the reliable queues to, and a queue that is not reliable.
	legacyKey := "sync:dlq:" + SalesforceSyncQueue
	legacyTexts := []string{pairs[0].old, clean[4], pairs[5].old}
	legacyWants := []string{pairs[0].want, clean[4], pairs[5].want}
	push(legacyKey, SalesforceSyncQueue, legacyTexts)
	otherKey := syncDLQKey("citizen")
	otherTexts := []string{"mongo timeout", pairs[1].old}
	otherWants := []string{"mongo timeout", pairs[1].want}
	push(otherKey, "citizen", otherTexts)

	stats := svc.redactDLQErrors(ctx)
	assert.Equal(t, wantRewritten+2+1, stats.Rewritten)
	assert.Equal(t, 450+3+2, stats.Inspected)
	assert.Zero(t, stats.Conflicts)

	for key, want := range map[string][]string{
		pushKey:   wantItems(SalesforcePushQueue, wantTexts),
		legacyKey: wantItems(SalesforceSyncQueue, legacyWants),
		otherKey:  wantItems("citizen", otherWants),
	} {
		got, err := rc.LRange(ctx, key, 0, -1).Result()
		require.NoError(t, err)
		assert.Equal(t, want, got, "list %s: same order, only the dirty errors rewritten, the rest of each item identical", key)
		for _, item := range got {
			var decoded DLQJob
			require.NoError(t, json.Unmarshal([]byte(item), &decoded))
			assertNoRequestURL(t, decoded.Error)
		}
	}

	again := svc.redactDLQErrors(ctx)
	assert.Zero(t, again.Rewritten, "a second run finds nothing to rewrite")
	assert.Equal(t, stats.Inspected, again.Inspected)
	got, err := rc.LRange(ctx, pushKey, 0, -1).Result()
	require.NoError(t, err)
	assert.Equal(t, wantItems(SalesforcePushQueue, wantTexts), got)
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
