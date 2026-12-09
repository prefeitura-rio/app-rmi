package pii

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

const (
	maxResponseBodyKeys   = 20
	maxResponseBodyKeyLen = 48
	maxCorrelationIDLen   = 128
	maxErrorCodeLen       = 64
)

var (
	// correlationHeaders are the response headers that may carry the gateway request id.
	correlationHeaders = []string{"X-Correlation-Id", "X-Request-Id"}

	correlationIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
	bodyKeyPattern       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	// errorCodeNames are the lower-cased top-level keys that may hold a machine-readable code.
	errorCodeNames = map[string]bool{"code": true, "error_code": true, "errorcode": true}
	// errorCodeText is an identifier such as INVALID_RECIPIENT or rate_limit.exceeded; it must start
	// with a letter so a number (phone, CPF) or an e-mail address never matches.
	errorCodeText = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]*$`)
	// errorCodeNumber is a short numeric code (HTTP-like or vendor code); at most six digits, so a
	// phone number or a CPF never matches.
	errorCodeNumber = regexp.MustCompile(`^[0-9]{1,6}$`)
)

// ResponseSummary describes a non-2xx upstream HTTP response without any value taken from its
// body. An integration (Data Relay, Salesforce Marketing Cloud...) that received the e-mail or the
// phone of a citizen may repeat it in the error response, so the raw body must never reach a log, a
// span, a job field, a document field or an error message; use the summary instead.
type ResponseSummary struct {
	// CorrelationID is the id the upstream gateway assigned to the request, when it sent one.
	CorrelationID string
	// Code is the machine-readable code of the error envelope, only when it looks like an
	// identifier or a short number. Free text (message, detail) is never kept.
	Code string
	// BodyBytes is the size of the response body in bytes.
	BodyBytes int
	// BodyKeys are the sorted names of the top-level keys when the body is a JSON object.
	BodyKeys []string
}

// SummarizeResponse builds the summary of an error response from its headers and body.
func SummarizeResponse(header http.Header, body []byte) ResponseSummary {
	fields := jsonObjectFields(body)
	return ResponseSummary{
		CorrelationID: correlationID(header),
		Code:          errorCode(fields),
		BodyBytes:     len(body),
		BodyKeys:      bodyKeys(fields),
	}
}

// String renders the summary for an error message or a log line; it holds no value from the body:
//
//	response body: 87 bytes, keys: code,detail,to, code: INVALID_RECIPIENT, correlation_id: abc-123
func (s ResponseSummary) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "response body: %d bytes", s.BodyBytes)
	if len(s.BodyKeys) > 0 {
		fmt.Fprintf(&b, ", keys: %s", strings.Join(s.BodyKeys, ","))
	}
	if s.Code != "" {
		fmt.Fprintf(&b, ", code: %s", s.Code)
	}
	if s.CorrelationID != "" {
		fmt.Fprintf(&b, ", correlation_id: %s", s.CorrelationID)
	}
	return b.String()
}

// correlationID returns the correlation id of the response, or "" when the header is absent or does
// not look like an id (so an arbitrary upstream text never reaches the logs).
func correlationID(header http.Header) string {
	for _, name := range correlationHeaders {
		id := strings.TrimSpace(header.Get(name))
		if id != "" && len(id) <= maxCorrelationIDLen && correlationIDPattern.MatchString(id) {
			return id
		}
	}
	return ""
}

// jsonObjectFields returns the top-level fields of a JSON object body, or nil when the body is
// anything else (text, HTML, array, empty, truncated).
func jsonObjectFields(body []byte) map[string]json.RawMessage {
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] != '{' {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil
	}
	return fields
}

// bodyKeys returns the sorted names of the top-level keys. Only identifier-like names are kept, at
// most maxResponseBodyKeys of them; a key that does not look like a field name is dropped, since it
// could itself be a personal value.
func bodyKeys(fields map[string]json.RawMessage) []string {
	if len(fields) == 0 {
		return nil
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		if len(key) <= maxResponseBodyKeyLen && bodyKeyPattern.MatchString(key) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	if len(keys) > maxResponseBodyKeys {
		keys = keys[:maxResponseBodyKeys]
	}
	return keys
}

// errorCode returns the value of the first code-like top-level key (code, error_code, errorCode),
// in key order, that is an identifier or a short number; otherwise "".
func errorCode(fields map[string]json.RawMessage) string {
	if len(fields) == 0 {
		return ""
	}
	names := make([]string, 0, len(fields))
	for key := range fields {
		if errorCodeNames[strings.ToLower(key)] {
			names = append(names, key)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		raw := bytes.TrimSpace(fields[name])
		var text string
		if len(raw) > 0 && raw[0] == '"' {
			if err := json.Unmarshal(raw, &text); err != nil {
				continue
			}
			if len(text) <= maxErrorCodeLen && errorCodeText.MatchString(text) {
				return text
			}
			continue
		}
		if errorCodeNumber.Match(raw) {
			return string(raw)
		}
	}
	return ""
}
