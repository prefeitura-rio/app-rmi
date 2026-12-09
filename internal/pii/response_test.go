package pii

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Synthetic personal data: nothing below belongs to a real person.
const (
	fakeEmail = "maria.fake.teste@example.com"
	fakePhone = "5521900001111"
)

func TestSummarizeResponse_NeverKeepsBodyValues(t *testing.T) {
	body := []byte(`{"code":"INVALID_RECIPIENT","detail":"invalid address ` + fakeEmail + ` phone ` + fakePhone + `","to":"` + fakeEmail + `","telefone":"` + fakePhone + `"}`)

	summary := SummarizeResponse(http.Header{"X-Correlation-Id": []string{"abc-123"}}, body)

	assert.Equal(t, len(body), summary.BodyBytes)
	assert.Equal(t, []string{"code", "detail", "telefone", "to"}, summary.BodyKeys)
	assert.Equal(t, "INVALID_RECIPIENT", summary.Code)
	assert.Equal(t, "abc-123", summary.CorrelationID)

	text := summary.String()
	assert.Contains(t, text, "response body: ")
	assert.Contains(t, text, "keys: code,detail,telefone,to")
	assert.Contains(t, text, "code: INVALID_RECIPIENT")
	assert.Contains(t, text, "correlation_id: abc-123")
	assert.NotContains(t, text, fakeEmail)
	assert.NotContains(t, text, fakePhone)
	assert.NotContains(t, text, "invalid address")
}

func TestSummarizeResponse_NonJSONBodyKeepsOnlySize(t *testing.T) {
	for name, body := range map[string]string{
		"text":      "failed to deliver to " + fakeEmail + " (" + fakePhone + ")",
		"html":      "<html><body>" + fakeEmail + "</body></html>",
		"array":     `["` + fakeEmail + `"]`,
		"truncated": `{"to":"` + fakeEmail,
		"empty":     "",
	} {
		t.Run(name, func(t *testing.T) {
			summary := SummarizeResponse(http.Header{}, []byte(body))

			assert.Equal(t, len(body), summary.BodyBytes)
			assert.Empty(t, summary.BodyKeys)
			assert.Empty(t, summary.Code)
			assert.Empty(t, summary.CorrelationID)
			assert.NotContains(t, summary.String(), fakeEmail)
			assert.NotContains(t, summary.String(), fakePhone)
			assert.NotContains(t, summary.String(), "keys:")
		})
	}
}

func TestSummarizeResponse_DropsKeysThatLookLikeValues(t *testing.T) {
	body := []byte(`{"` + fakeEmail + `":"x","` + fakePhone + `":"y","has space":"z","error":"w"}`)

	summary := SummarizeResponse(http.Header{}, body)

	assert.Equal(t, []string{"error"}, summary.BodyKeys)
	assert.NotContains(t, summary.String(), fakeEmail)
	assert.NotContains(t, summary.String(), fakePhone)
}

func TestSummarizeResponse_CapsKeysAndKeyLength(t *testing.T) {
	var b strings.Builder
	b.WriteString("{")
	for i := 0; i < 30; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"k` + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `":1`)
	}
	b.WriteString(`,"` + strings.Repeat("a", maxResponseBodyKeyLen+1) + `":1}`)

	summary := SummarizeResponse(http.Header{}, []byte(b.String()))

	assert.Len(t, summary.BodyKeys, maxResponseBodyKeys)
	for _, key := range summary.BodyKeys {
		assert.LessOrEqual(t, len(key), maxResponseBodyKeyLen)
	}
}

func TestSummarizeResponse_ErrorCode(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"code string", `{"code":"rate_limit.exceeded"}`, "rate_limit.exceeded"},
		{"error_code string", `{"error_code":"E_MAILMAN_01"}`, "E_MAILMAN_01"},
		{"errorCode camel case", `{"errorCode":"BadRecipient"}`, "BadRecipient"},
		{"errorcode number", `{"errorcode":10006,"message":"` + fakeEmail + `"}`, "10006"},
		{"code number", `{"code":400100}`, "400100"},
		{"phone as number is not a code", `{"code":` + fakePhone + `}`, ""},
		{"phone as string is not a code", `{"code":"` + fakePhone + `"}`, ""},
		{"e-mail is not a code", `{"code":"` + fakeEmail + `"}`, ""},
		{"free text is not a code", `{"code":"invalid address for the citizen"}`, ""},
		{"too long is not a code", `{"code":"` + strings.Repeat("A", maxErrorCodeLen+1) + `"}`, ""},
		{"object is not a code", `{"code":{"to":"` + fakeEmail + `"}}`, ""},
		{"free text field is never a code", `{"message":"` + fakeEmail + `","detail":"` + fakePhone + `"}`, ""},
		{"skips an unusable code and takes the next", `{"code":"` + fakeEmail + `","error_code":"VALIDATION_ERROR"}`, "VALIDATION_ERROR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			summary := SummarizeResponse(http.Header{}, []byte(tt.body))

			assert.Equal(t, tt.want, summary.Code)
			assert.NotContains(t, summary.String(), fakeEmail)
			assert.NotContains(t, summary.String(), fakePhone)
		})
	}
}

func TestSummarizeResponse_CorrelationID(t *testing.T) {
	tests := []struct {
		name   string
		header http.Header
		want   string
	}{
		{"correlation header", http.Header{"X-Correlation-Id": []string{"c-1:2.3_4"}}, "c-1:2.3_4"},
		{"request id fallback", http.Header{"X-Request-Id": []string{"req-9"}}, "req-9"},
		{"correlation wins", http.Header{"X-Correlation-Id": []string{"c-1"}, "X-Request-Id": []string{"r-1"}}, "c-1"},
		{"unusable correlation falls back", http.Header{"X-Correlation-Id": []string{"has space"}, "X-Request-Id": []string{"r-1"}}, "r-1"},
		{"e-mail is not an id", http.Header{"X-Request-Id": []string{fakeEmail}}, ""},
		{"too long", http.Header{"X-Request-Id": []string{strings.Repeat("a", maxCorrelationIDLen+1)}}, ""},
		{"absent", http.Header{}, ""},
		{"nil header", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NotPanics(t, func() {
				assert.Equal(t, tt.want, SummarizeResponse(tt.header, nil).CorrelationID)
			})
		})
	}
}

func TestResponseSummary_StringMinimal(t *testing.T) {
	assert.Equal(t, "response body: 0 bytes", ResponseSummary{}.String())
	assert.Equal(t, "response body: 12 bytes, keys: a,b", ResponseSummary{BodyBytes: 12, BodyKeys: []string{"a", "b"}}.String())
}
