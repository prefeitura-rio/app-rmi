package utils

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/prefeitura-rio/app-rmi/internal/utils/httpclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestBuildSFMCMessageRequest_ContractMatchesDoc(t *testing.T) {
	req := buildSFMCMessageRequest("PREFRIO-OTT-DEFINITION-TEST", "codigo_otp", "12345678900", "5521999999999", "123456")

	body, err := json.Marshal(req)
	require.NoError(t, err)

	expected := `{"definitionKey":"PREFRIO-OTT-DEFINITION-TEST","recipients":[{"contactKey":"12345678900","to":"5521999999999","attributes":{"codigo_otp":"123456"}}]}`
	assert.JSONEq(t, expected, string(body))
}

func TestBuildSFMCMessageRequest_CustomOTPAttribute(t *testing.T) {
	req := buildSFMCMessageRequest("DEF", "otp", "cpf1", "5521988887777", "654321")

	require.Len(t, req.Recipients, 1)
	assert.Equal(t, "DEF", req.DefinitionKey)
	assert.Equal(t, "cpf1", req.Recipients[0].ContactKey)
	assert.Equal(t, "5521988887777", req.Recipients[0].To)
	assert.Equal(t, "654321", req.Recipients[0].Attributes["otp"])
}

func TestSendMarketingCloudOTP_DisabledSkips(t *testing.T) {
	original := config.AppConfig
	defer func() { config.AppConfig = original }()
	config.AppConfig = &config.Config{SFMCEnabled: false}

	err := SendMarketingCloudOTP(context.Background(), "12345678900", "5521999999999", "123456")
	assert.NoError(t, err)
}

func TestSendMarketingCloudOTP_InvalidPhone(t *testing.T) {
	original := config.AppConfig
	defer func() { config.AppConfig = original }()
	config.AppConfig = &config.Config{SFMCEnabled: true}

	err := SendMarketingCloudOTP(context.Background(), "12345678900", "invalid-phone", "123456")
	assert.Error(t, err)
}

func TestGetMarketingCloudToken_CacheHit(t *testing.T) {
	ctx := context.Background()
	cachedToken := "cached-test-token-12345"

	require.NoError(t, config.Redis.Set(ctx, sfmcTokenCacheKey, cachedToken, time.Minute).Err())
	defer config.Redis.Del(ctx, sfmcTokenCacheKey)

	token, err := getMarketingCloudToken(ctx)
	require.NoError(t, err)
	assert.Equal(t, cachedToken, token, "a cached token must be returned without calling the SFMC auth API")
}

// TestGetMarketingCloudToken_CacheMissInvalidSubdomain exercises the cache-miss branch
// (auth body construction and HTTP request creation) using a subdomain with a control
// character, which makes the auth URL invalid and fails fast without any network I/O.
func TestGetMarketingCloudToken_CacheMissInvalidSubdomain(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, config.Redis.Del(ctx, sfmcTokenCacheKey).Err())

	original := config.AppConfig
	defer func() { config.AppConfig = original }()
	config.AppConfig = &config.Config{SFMCSubdomain: "bad\nsubdomain"}

	_, err := getMarketingCloudToken(ctx)
	assert.Error(t, err)
}

// TestSendMarketingCloudOTP_MessageRequestCreationFails exercises the message-send branch
// of SendMarketingCloudOTP up through HTTP request creation, using a cached token (to skip
// the auth call) and an invalid subdomain (to fail request creation without network I/O).
func TestSendMarketingCloudOTP_MessageRequestCreationFails(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, config.Redis.Set(ctx, sfmcTokenCacheKey, "cached-token", time.Minute).Err())
	defer config.Redis.Del(ctx, sfmcTokenCacheKey)

	original := config.AppConfig
	defer func() { config.AppConfig = original }()
	config.AppConfig = &config.Config{
		SFMCEnabled:       true,
		SFMCSubdomain:     "bad\nsubdomain",
		SFMCDefinitionKey: "PREFRIO-OTT-DEFINITION-TEST",
		SFMCOTPAttribute:  "codigo_otp",
	}

	err := SendMarketingCloudOTP(ctx, "12345678900", "5521999999999", "123456")
	assert.Error(t, err)
}

// An error response of the OTT messages API may repeat the phone number of the citizen and the
// OTP of the request: the log of a failed send carries the status, the size and the names of the
// fields, never a value from the body.
func TestLogSFMCMessageFailure_NeverLogsResponseBody(t *testing.T) {
	const (
		fakeEmail = "maria.fake.teste@example.com"
		fakePhone = "5521900001111"
		fakeOTP   = "987654"
	)
	tests := []struct {
		name       string
		status     int
		header     http.Header
		body       string
		wantFields map[string]interface{}
	}{
		{
			name:   "validation error echoing recipient and otp",
			status: http.StatusBadRequest,
			header: http.Header{"X-Request-Id": []string{"sfmc-req-1"}},
			body: `{"errorcode":10006,"message":"invalid recipient ` + fakePhone + ` / ` + fakeEmail + `",` +
				`"validationErrors":[{"to":"` + fakePhone + `","attributes":{"codigo_otp":"` + fakeOTP + `"}}]}`,
			wantFields: map[string]interface{}{
				"status_code":          int64(http.StatusBadRequest),
				"response_error_code":  "10006",
				"correlation_id":       "sfmc-req-1",
				"response_body_fields": []interface{}{"errorcode", "message", "validationErrors"},
			},
		},
		{
			name:   "gateway error as html",
			status: http.StatusBadGateway,
			header: http.Header{},
			body:   "<html>" + fakePhone + " " + fakeOTP + "</html>",
			wantFields: map[string]interface{}{
				"status_code":         int64(http.StatusBadGateway),
				"response_error_code": "",
				"correlation_id":      "",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zap.ErrorLevel)
			logger := logging.NewSafeLogger(zap.New(core)).With(zap.String("provider", config.VerificationProviderSalesforce))

			err := logSFMCMessageFailure(logger, tt.status, tt.header, []byte(tt.body))

			require.Error(t, err)
			assert.Equal(t, fmt.Sprintf("SFMC message request failed with status: %d", tt.status), err.Error())

			entries := logs.All()
			require.Len(t, entries, 1)
			assert.Equal(t, "SFMC message request failed", entries[0].Message)
			fields := entries[0].ContextMap()
			assert.Equal(t, int64(len(tt.body)), fields["response_body_bytes"])
			for key, want := range tt.wantFields {
				assert.Equal(t, want, fields[key], key)
			}
			assert.NotContains(t, fields, "response_body", "the raw body must not be logged")

			rendered := fmt.Sprint(fields, err)
			for _, secret := range []string{fakeEmail, fakePhone, fakeOTP, "invalid recipient"} {
				assert.NotContains(t, rendered, secret)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// End to end through SendMarketingCloudOTP: the OTT API answers 400 with a body that repeats the
// recipient and the OTP; the captured logs and the returned error must not carry them.
func TestSendMarketingCloudOTP_NonSuccessResponseNeverLogsBody(t *testing.T) {
	const (
		fakePhone = "5521999999999"
		fakeOTP   = "987654"
	)
	ctx := context.Background()
	require.NoError(t, config.Redis.Set(ctx, sfmcTokenCacheKey, "cached-token", time.Minute).Err())
	defer config.Redis.Del(ctx, sfmcTokenCacheKey)

	original := config.AppConfig
	defer func() { config.AppConfig = original }()
	config.AppConfig = &config.Config{
		SFMCEnabled:       true,
		SFMCSubdomain:     "mcpv1-test",
		SFMCDefinitionKey: "PREFRIO-OTT-DEFINITION-TEST",
		SFMCOTPAttribute:  "codigo_otp",
	}

	core, logs := observer.New(zap.DebugLevel)
	originalLogger := logging.Logger
	logging.Logger = logging.NewSafeLogger(zap.New(core))
	defer func() { logging.Logger = originalLogger }()

	// Route the pooled HTTP clients to a stub: the pool is drained, one stub client is put in, and
	// the original clients are restored afterwards.
	pool := httpclient.GetGlobalPool()
	var drained []*http.Client
	for i := 0; i < 25; i++ {
		drained = append(drained, pool.Get())
	}
	pool.Put(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, "mcpv1-test.rest.marketingcloudapis.com", r.URL.Host)
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"X-Request-Id": []string{"sfmc-req-1"}},
			Body: io.NopCloser(strings.NewReader(`{"errorcode":10006,"message":"invalid recipient ` + fakePhone +
				`","validationErrors":[{"to":"` + fakePhone + `","attributes":{"codigo_otp":"` + fakeOTP + `"}}]}`)),
			Request: r,
		}, nil
	})})
	defer func() {
		_ = pool.Get() // the stub client
		for _, c := range drained {
			pool.Put(c)
		}
	}()

	err := SendMarketingCloudOTP(ctx, "12345678900", fakePhone, fakeOTP)

	require.Error(t, err)
	assert.Equal(t, "SFMC message request failed with status: 400", err.Error())

	var failure *observer.LoggedEntry
	for _, entry := range logs.All() {
		entry := entry
		if entry.Message == "SFMC message request failed" {
			failure = &entry
		}
	}
	require.NotNil(t, failure, "the failed send must be logged")
	fields := failure.ContextMap()
	assert.Equal(t, int64(http.StatusBadRequest), fields["status_code"])
	assert.Equal(t, "10006", fields["response_error_code"])
	assert.Equal(t, "sfmc-req-1", fields["correlation_id"])

	for _, entry := range logs.All() {
		rendered := fmt.Sprint(entry.Message, entry.ContextMap())
		assert.NotContains(t, rendered, fakeOTP)
		assert.NotContains(t, rendered, "invalid recipient")
		// the phone is logged only masked (observability.PhoneField)
		assert.NotContains(t, rendered, fakePhone)
	}
}
