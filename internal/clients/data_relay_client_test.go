package clients

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDataRelayClient_SendEmail_Success(t *testing.T) {
	var gotKey string
	var gotBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/data/mailman", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		gotKey = r.Header.Get("X-Api-Key")
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &gotBody))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client := NewDataRelayClient(srv.URL, "test-api-key", time.Second)
	err := client.SendEmail(context.Background(), &EmailRequest{
		ToAddresses: []string{"joao@example.com"},
		Subject:     "Convite Mobilidade",
		Body:        "Abra a carteira",
		IsHTMLBody:  false,
	})
	require.NoError(t, err)
	assert.Equal(t, "test-api-key", gotKey)
	assert.Equal(t, []interface{}{"joao@example.com"}, gotBody["to_addresses"])
	assert.Equal(t, "Convite Mobilidade", gotBody["subject"])
	assert.Equal(t, false, gotBody["is_html_body"])
}

func TestDataRelayClient_SendEmail_Non2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"upstream"}`))
	}))
	defer srv.Close()
	client := NewDataRelayClient(srv.URL, "key", time.Second)
	err := client.SendEmail(context.Background(), &EmailRequest{
		ToAddresses: []string{"a@example.com"},
		Subject:     "x",
		Body:        "y",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "502")
}

// The mailman API received the e-mail address and the text of the citizen, and its error response
// may repeat them: the error (which reaches the logs, the DLQ and email_last_error) must carry the
// status and the structured identifiers, never a value from the body.
func TestDataRelayClient_SendEmail_ErrorNeverCarriesResponseBody(t *testing.T) {
	const (
		fakeEmail = "maria.fake.teste@example.com"
		fakePhone = "+5521900001111"
	)
	tests := []struct {
		name        string
		status      int
		contentType string
		body        string
		wantInError []string
	}{
		{
			name:        "validation error echoing e-mail and phone",
			status:      http.StatusUnprocessableEntity,
			contentType: "application/json",
			body:        `{"code":"INVALID_RECIPIENT","detail":"invalid address ` + fakeEmail + ` / ` + fakePhone + `","input":{"to_addresses":["` + fakeEmail + `"],"phone":"` + fakePhone + `"}}`,
			wantInError: []string{"422", "code: INVALID_RECIPIENT", "keys: code,detail,input", "correlation_id: req-abc-123"},
		},
		{
			name:        "gateway error as plain text",
			status:      http.StatusBadGateway,
			contentType: "text/plain",
			body:        "upstream rejected " + fakeEmail + " " + fakePhone,
			wantInError: []string{"502", "correlation_id: req-abc-123"},
		},
		{
			name:        "gateway error as html",
			status:      http.StatusServiceUnavailable,
			contentType: "text/html",
			body:        "<html><body>cannot reach " + fakeEmail + "</body></html>",
			wantInError: []string{"503"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				w.Header().Set("X-Request-Id", "req-abc-123")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			client := NewDataRelayClient(srv.URL, "key", time.Second)

			err := client.SendEmail(context.Background(), &EmailRequest{
				ToAddresses: []string{fakeEmail},
				Subject:     "Convite",
				Body:        "texto para " + fakeEmail,
			})

			require.Error(t, err)
			for _, want := range tt.wantInError {
				assert.Contains(t, err.Error(), want)
			}
			assert.NotContains(t, err.Error(), fakeEmail)
			assert.NotContains(t, err.Error(), fakePhone)
			assert.NotContains(t, err.Error(), "5521900001111")
			assert.Contains(t, err.Error(), "response body: "+strconv.Itoa(len(tt.body))+" bytes")

			var apiErr *DataRelayAPIError
			require.True(t, errors.As(err, &apiErr), "the status must stay available to callers")
			assert.Equal(t, tt.status, apiErr.StatusCode)
			assert.Equal(t, len(tt.body), apiErr.BodyBytes)
		})
	}
}

func TestDataRelayClient_SendEmail_ErrorWithoutBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	client := NewDataRelayClient(srv.URL, "key", time.Second)

	err := client.SendEmail(context.Background(), &EmailRequest{ToAddresses: []string{"a@example.com"}, Subject: "s", Body: "b"})

	require.Error(t, err)
	assert.Equal(t, "data relay API returned status 500 (response body: 0 bytes)", err.Error())
}

func TestDataRelayClient_SendEmail_RequiresConfig(t *testing.T) {
	err := NewDataRelayClient("", "key", 0).SendEmail(context.Background(), &EmailRequest{
		ToAddresses: []string{"a@example.com"}, Subject: "s", Body: "b",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "base URL")

	err = NewDataRelayClient("https://relay.example.com", "", 0).SendEmail(context.Background(), &EmailRequest{
		ToAddresses: []string{"a@example.com"}, Subject: "s", Body: "b",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "API key")
}

func TestDataRelayClient_Configured(t *testing.T) {
	assert.False(t, (*DataRelayClient)(nil).Configured())
	assert.False(t, NewDataRelayClient("", "k", 0).Configured())
	assert.False(t, NewDataRelayClient("https://x", "", 0).Configured())
	assert.True(t, NewDataRelayClient("https://x/", "k", 0).Configured())
}

func TestDataRelayClient_TrimsTrailingSlash(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	client := NewDataRelayClient(srv.URL+"/", "k", time.Second)
	require.NoError(t, client.SendEmail(context.Background(), &EmailRequest{
		ToAddresses: []string{"a@example.com"}, Subject: "s", Body: "b",
	}))
	assert.Equal(t, "/data/mailman", path)
}
