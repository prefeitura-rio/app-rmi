package utils

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const whatsappTokenCacheKey = "whatsapp:token"

// useWetalkieStub points the Wetalkie client at an httptest server that answers the HSM send with
// the given status, headers and a body built from the phone number and the OTP the request carried,
// the way a provider that echoes the recipient in its error text does. The token comes from the Redis
// cache, so the auth endpoint is not called. It returns the log entries captured while the test runs.
func useWetalkieStub(t *testing.T, status int, header http.Header, body func(phone, otp string) string) *observer.ObservedLogs {
	t.Helper()
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/callcenter/hsm/send/test_hsm", r.URL.Path)
		assert.Equal(t, "Bearer cached-token", r.Header.Get("Authorization"))

		var req messageRequest
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) || !assert.Len(t, req.Destinations, 1) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		phone := req.Destinations[0].To
		otp := fmt.Sprint(req.Destinations[0].Vars["COD"])

		for name, values := range header {
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body(phone, otp)))
	}))
	t.Cleanup(srv.Close)

	require.NoError(t, config.Redis.Set(ctx, whatsappTokenCacheKey, "cached-token", time.Minute).Err())
	t.Cleanup(func() { config.Redis.Del(ctx, whatsappTokenCacheKey) })

	original := config.AppConfig
	t.Cleanup(func() { config.AppConfig = original })
	config.AppConfig = &config.Config{
		WhatsAppEnabled:      true,
		WhatsAppBaseURL:      srv.URL,
		WhatsAppHSMID:        "test_hsm",
		WhatsAppCostCenterID: "7",
		WhatsAppCampaignName: "test_campaign",
		VerificationProvider: config.VerificationProviderWetalkie,
	}

	core, logs := observer.New(zap.DebugLevel)
	originalLogger := logging.Logger
	t.Cleanup(func() { logging.Logger = originalLogger })
	logging.Logger = logging.NewSafeLogger(zap.New(core))

	return logs
}

// The Wetalkie error response carries a free-text `message` that may repeat the recipient and the
// OTP of the request. Neither the log nor the returned error (which `CreatePhoneVerification` logs
// as `failed to send WhatsApp message` and the API returns in the 500) may hold it; both keep the
// status, and the log keeps the summary of the response.
func TestSendWhatsAppMessage_NonSuccessResponseNeverLogsBody(t *testing.T) {
	const (
		fakePhone = "5521999999999"
		fakeOTP   = "987654"
		fakeEmail = "maria.fake.teste@example.com"
	)
	logs := useWetalkieStub(t, http.StatusBadRequest, http.Header{"X-Request-Id": []string{"wetalkie-req-1"}},
		func(phone, otp string) string {
			return `{"statusCode":400,"message":"invalid destination ` + phone + ` for code ` + otp + ` (` + fakeEmail + `)"}`
		})

	err := SendWhatsAppMessage(context.Background(), []string{fakePhone}, "test_hsm",
		[]map[string]interface{}{{"COD": fakeOTP}})

	require.Error(t, err)
	assert.Equal(t, "message request failed with status: 400", err.Error())

	var failure *observer.LoggedEntry
	for _, entry := range logs.All() {
		entry := entry
		if entry.Message == "message request failed" {
			failure = &entry
		}
	}
	require.NotNil(t, failure, "the failed send must be logged")
	fields := failure.ContextMap()
	assert.Equal(t, int64(http.StatusBadRequest), fields["status_code"])
	assert.Equal(t, "wetalkie-req-1", fields["correlation_id"])
	assert.Equal(t, []interface{}{"message", "statusCode"}, fields["response_body_fields"])
	assert.Contains(t, fields, "response_body_bytes")
	assert.NotContains(t, fields, "error_message", "the free-text message of the provider must not be logged")
	assert.NotContains(t, fields, "response_body", "the raw body must not be logged")

	for _, entry := range logs.All() {
		rendered := fmt.Sprint(entry.Message, entry.ContextMap())
		for _, secret := range []string{fakeOTP, fakeEmail, "invalid destination", fakePhone} {
			assert.NotContains(t, rendered, secret)
		}
	}
	for _, secret := range []string{fakeOTP, fakeEmail, "invalid destination", fakePhone} {
		assert.NotContains(t, err.Error(), secret)
	}
}

// The same through the path of PUT /v1/citizen/{cpf}/phone: the error that CreatePhoneVerification
// returns (and the handler puts in the 500) and the log it writes carry the status only.
func TestCreatePhoneVerification_WetalkieErrorNeverCarriesProviderText(t *testing.T) {
	const (
		fakeCPF   = "11122233396"
		fakeOTP   = "246810"
		fakeEmail = "joao.fake.teste@example.com"
	)
	logs := useWetalkieStub(t, http.StatusUnprocessableEntity, http.Header{},
		func(phone, otp string) string {
			return `{"statusCode":422,"code":"INVALID_DESTINATION","message":"` + phone + ` rejected, code ` + otp + ` sent to ` + fakeEmail + `"}`
		})

	err := CreatePhoneVerification(context.Background(), PhoneVerificationData{
		CPF:         fakeCPF,
		DDI:         "55",
		DDD:         "21",
		Valor:       "988887777",
		PhoneNumber: "+5521988887777",
		Code:        fakeOTP,
		ExpiresAt:   time.Now().Add(time.Hour),
	})

	require.Error(t, err)
	assert.Equal(t, "failed to send verification code: message request failed with status: 422", err.Error())

	var sawFailure, sawSendError bool
	for _, entry := range logs.All() {
		rendered := fmt.Sprint(entry.Message, entry.ContextMap())
		for _, secret := range []string{fakeOTP, fakeEmail, "rejected", "5521988887777", "988887777", fakeCPF} {
			assert.NotContains(t, rendered, secret)
		}
		switch entry.Message {
		case "message request failed":
			sawFailure = true
			assert.Equal(t, int64(http.StatusUnprocessableEntity), entry.ContextMap()["status_code"])
			assert.Equal(t, "INVALID_DESTINATION", entry.ContextMap()["response_error_code"])
		case "failed to send WhatsApp message":
			sawSendError = true
			assert.Equal(t, "message request failed with status: 422", entry.ContextMap()["error"])
		}
	}
	assert.True(t, sawFailure, "the provider failure must be logged")
	assert.True(t, sawSendError, "the failed send must be logged by CreatePhoneVerification")
}

// A 201 answer is the success of the HSM send and stays so: nothing is logged as a failure.
func TestSendWhatsAppMessage_CreatedResponseSucceeds(t *testing.T) {
	logs := useWetalkieStub(t, http.StatusCreated, http.Header{}, func(phone, otp string) string {
		return `{"statusCode":201,"message":"queued"}`
	})

	err := SendWhatsAppMessage(context.Background(), []string{"5521999999999"}, "test_hsm",
		[]map[string]interface{}{{"COD": "123456"}})

	require.NoError(t, err)
	assert.Zero(t, logs.FilterLevelExact(zap.ErrorLevel).Len(), "a successful send logs no error")
}
