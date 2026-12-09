package e2e_test

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/prefeitura-rio/app-rmi/internal/models"
)

// TestPhoneOptInOptOut tests the phone workflow: opt-in, lookup of the citizen bound
// to the phone, the verification of a self-declared phone and opt-out.
//
// The only phone it touches is syntheticPhone. It ends opted out (the API cannot delete
// a phone mapping), also when a step fails.
func TestPhoneOptInOptOut(t *testing.T) {
	api, cpf := authedClient(t)
	phonePath := "/phone/" + syntheticPhone

	var channel, reason string
	if !t.Run("ConfigOptions", func(t *testing.T) {
		var channels models.ChannelsResponse
		resp := api.call(t, http.MethodGet, "/config/channels", nil)
		expectStatus(t, "GET /config/channels", resp, http.StatusOK)
		resp.decode(t, &channels)
		if len(channels.Channels) == 0 {
			t.Fatalf("GET /config/channels returned no channel")
		}
		channel = channels.Channels[0].Code

		var reasons models.OptOutReasonsResponse
		resp = api.call(t, http.MethodGet, "/config/opt-out-reasons", nil)
		expectStatus(t, "GET /config/opt-out-reasons", resp, http.StatusOK)
		resp.decode(t, &reasons)
		if len(reasons.Reasons) == 0 {
			t.Fatalf("GET /config/opt-out-reasons returned no reason")
		}
		reason = reasons.Reasons[0].Code
	}) {
		t.FailNow()
	}

	// The phone is opted out at the start (and, by the cleanup below, at the end).
	optedOut := true
	optOut := func(t *testing.T) models.OptOutResponse {
		t.Helper()
		resp := api.call(t, http.MethodPost, phonePath+"/opt-out", models.OptOutRequest{Channel: channel, Reason: reason})
		expectStatus(t, "POST /phone/{phone}/opt-out", resp, http.StatusOK)
		optedOut = true
		var out models.OptOutResponse
		resp.decode(t, &out)
		return out
	}
	t.Cleanup(func() {
		if !optedOut {
			optOut(t)
		}
	})

	if !t.Run("PhoneOptIn", func(t *testing.T) {
		resp := api.call(t, http.MethodPost, phonePath+"/opt-in", models.OptInRequest{CPF: cpf, Channel: channel})
		expectStatus(t, "POST /phone/{phone}/opt-in", resp, http.StatusOK)
		optedOut = false

		// A run that died before its opt-out leaves the mapping active: "already_opted_in".
		var out models.OptInResponse
		resp.decode(t, &out)
		if out.Status != "opted_in" && out.Status != "already_opted_in" {
			t.Errorf("POST /phone/{phone}/opt-in: unexpected status %q", out.Status)
		}
	}) {
		t.FailNow()
	}

	t.Run("PhoneOptInIsIdempotent", func(t *testing.T) {
		resp := api.call(t, http.MethodPost, phonePath+"/opt-in", models.OptInRequest{CPF: cpf, Channel: channel})
		expectStatus(t, "POST /phone/{phone}/opt-in again", resp, http.StatusOK)

		var out models.OptInResponse
		resp.decode(t, &out)
		if out.Status != "already_opted_in" {
			t.Errorf("POST /phone/{phone}/opt-in again: expected status already_opted_in, got %q", out.Status)
		}
	})

	t.Run("GetCitizenByPhone", func(t *testing.T) {
		resp := api.call(t, http.MethodGet, phonePath+"/citizen", nil)
		expectStatus(t, "GET /phone/{phone}/citizen", resp, http.StatusOK)

		var out models.PhoneCitizenResponse
		resp.decode(t, &out)
		if !out.Found {
			t.Fatalf("GET /phone/{phone}/citizen: the phone opted in with TEST_CPF found no citizen")
		}
		// The route is for the chatbot to confirm the citizen: the CPF comes masked.
		if out.CPF == "" || out.CPF == cpf || !strings.Contains(out.CPF, "*") {
			t.Errorf("GET /phone/{phone}/citizen: the CPF is not masked")
		}
	})

	t.Run("PhoneStatusOptedIn", func(t *testing.T) {
		resp := api.call(t, http.MethodGet, phonePath+"/status", nil)
		expectStatus(t, "GET /phone/{phone}/status", resp, http.StatusOK)

		var out models.PhoneStatusResponse
		resp.decode(t, &out)
		if !out.Found || out.OptedOut || out.Quarantined {
			t.Errorf("GET /phone/{phone}/status after opt-in: found=%t opted_out=%t quarantined=%t", out.Found, out.OptedOut, out.Quarantined)
		}
	})

	t.Run("UpdateSelfDeclaredPhone", func(t *testing.T) {
		// The route sends the verification code by WhatsApp or SMS, and nothing here may
		// reach a provider of a deployed environment: only a run against an API with the
		// providers off (scripts/run_e2e_local.sh) sets this.
		if allowed, _ := strconv.ParseBool(os.Getenv("TEST_ALLOW_OTP_DISPATCH")); !allowed {
			t.Skip("PUT /citizen/{cpf}/phone sends the verification code by WhatsApp or SMS: TEST_ALLOW_OTP_DISPATCH is not true, so it is not called")
		}

		resp := api.call(t, http.MethodPut, "/citizen/"+cpf+"/phone", models.SelfDeclaredPhoneInput{
			DDI: syntheticPhoneDDI, DDD: syntheticPhoneDDD, Valor: syntheticPhoneValor,
		})
		expectStatus(t, "PUT /citizen/{cpf}/phone", resp, http.StatusOK)
		// The verification record it creates expires by itself (TTL index of phone_verifications).
	})

	t.Run("PhoneOptOut", func(t *testing.T) {
		out := optOut(t)
		if out.Status != "opted_out" {
			t.Errorf("POST /phone/{phone}/opt-out: expected status opted_out, got %q", out.Status)
		}
	})

	t.Run("PhoneStatusOptedOut", func(t *testing.T) {
		resp := api.call(t, http.MethodGet, phonePath+"/status", nil)
		expectStatus(t, "GET /phone/{phone}/status", resp, http.StatusOK)

		var out models.PhoneStatusResponse
		resp.decode(t, &out)
		if !out.Found || !out.OptedOut {
			t.Errorf("GET /phone/{phone}/status after opt-out: found=%t opted_out=%t", out.Found, out.OptedOut)
		}
	})
}
