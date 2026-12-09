package e2e_test

import (
	"net/http"
	"testing"

	"github.com/prefeitura-rio/app-rmi/internal/models"
)

// TestProtectedRoutesRequireToken checks that the routes of citizen and phone data
// refuse a request without a valid token. It needs no credential, so the staging
// deploy runs it even while the TEST_* secrets do not exist.
//
// The API answers 401 itself; behind the gateway the answer is 403 (ext_authz). Both
// mean the request was refused, and neither may change data.
func TestProtectedRoutesRequireToken(t *testing.T) {
	baseURL := getBaseURL(t)

	tests := []struct {
		name    string
		token   string
		method  string
		path    string
		payload any
	}{
		{"CitizenWithoutToken", "", http.MethodGet, "/citizen/" + unauthenticatedCPF, nil},
		{"CitizenWithMalformedToken", "not-a-jwt", http.MethodGet, "/citizen/" + unauthenticatedCPF, nil},
		{"AddressWithoutToken", "", http.MethodPut, "/citizen/" + unauthenticatedCPF + "/address", e2eAddress("1")},
		{"EmailWithoutToken", "", http.MethodPut, "/citizen/" + unauthenticatedCPF + "/email", models.SelfDeclaredEmailInput{Valor: "anonymous@example.com"}},
		{"PhoneOptInWithoutToken", "", http.MethodPost, "/phone/" + syntheticPhone + "/opt-in", models.OptInRequest{CPF: unauthenticatedCPF, Channel: models.ChannelWeb}},
		{"PhoneStatusWithoutToken", "", http.MethodGet, "/phone/" + syntheticPhone + "/status", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := newAPIClient(baseURL, tt.token).call(t, tt.method, tt.path, tt.payload)
			if resp.status != http.StatusUnauthorized && resp.status != http.StatusForbidden {
				t.Errorf("%s %s: expected status 401 or 403, got %d. Body: %s", tt.method, tt.path, resp.status, resp.summary())
			}
		})
	}
}
