package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	// syntheticPhone is the only phone number the suite writes. It is in a range no
	// operator allocates (DDI 55, DDD 21, "9" followed by 0000-0001: mobile numbers
	// only exist for the prefixes 96 to 99), so it never matches a real subscriber.
	// It is fixed on purpose: every run reuses the same mapping (opt-in reactivates
	// it and the final opt-out blocks it again) instead of leaving one new mapping per
	// deploy in a database that holds real data.
	syntheticPhone = "5521900000001"
	// syntheticPhoneDDI, syntheticPhoneDDD and syntheticPhoneValor are the parts of
	// syntheticPhone as PUT /citizen/{cpf}/phone takes them.
	syntheticPhoneDDI   = "55"
	syntheticPhoneDDD   = "21"
	syntheticPhoneValor = "900000001"
	// unauthenticatedCPF is a CPF with a valid check digit that belongs to no one; the
	// tests that send no credentials use it, since they must run without TEST_CPF.
	unauthenticatedCPF = "11144477735"
)

// requireConfig reports whether a missing configuration must fail the run instead of
// skipping the test (E2E_REQUIRE_AUTH=true). The PR Quality Gate sets it, so a test
// can never be skipped by accident there; the staging deploy leaves it unset, so it
// keeps skipping, without failing, while the TEST_* secrets do not exist.
func requireConfig() bool {
	required, _ := strconv.ParseBool(os.Getenv("E2E_REQUIRE_AUTH"))
	return required
}

// skipOrFail skips the test, or fails it when requireConfig is on.
func skipOrFail(t *testing.T, format string, args ...any) {
	t.Helper()
	msg := fmt.Sprintf(format, args...)
	if requireConfig() {
		t.Fatalf("%s (E2E_REQUIRE_AUTH is set, so this cannot be skipped)", msg)
	}
	t.Skip(msg)
}

// hasCredentials reports whether the environment holds what getAuthToken needs.
func hasCredentials() bool {
	if os.Getenv("TEST_BEARER_TOKEN") != "" {
		return true
	}
	if os.Getenv("TEST_KEYCLOAK_URL") == "" || os.Getenv("TEST_KEYCLOAK_REALM") == "" || os.Getenv("TEST_KEYCLOAK_CLIENT_ID") == "" {
		return false
	}
	return os.Getenv("TEST_KEYCLOAK_CLIENT_SECRET") != "" ||
		(os.Getenv("TEST_USERNAME") != "" && os.Getenv("TEST_PASSWORD") != "")
}

// TestMain makes the skip of the authenticated tests visible: without credentials the
// deploy gate only runs the anonymous tests, and the Go skip lines are easy to miss.
func TestMain(m *testing.M) {
	if os.Getenv("TEST_BASE_URL") != "" && (!hasCredentials() || os.Getenv("TEST_CPF") == "") {
		// Workflow command: GitHub Actions turns it into an annotation of the run.
		fmt.Println("::warning title=E2E authenticated tests skipped::TEST_BEARER_TOKEN (or TEST_KEYCLOAK_*) and TEST_CPF are not configured: only the anonymous tests ran")
	}
	os.Exit(m.Run())
}

// getBaseURL retrieves the base URL from environment variable
func getBaseURL(t *testing.T) string {
	t.Helper()
	baseURL := strings.TrimRight(os.Getenv("TEST_BASE_URL"), "/")
	if baseURL == "" {
		skipOrFail(t, "TEST_BASE_URL not set, skipping E2E test")
	}
	return baseURL
}

// getTestCPF retrieves the test CPF from environment. Against an environment with real
// data it must be a demonstration citizen: the suite writes its address and e-mail.
func getTestCPF(t *testing.T) string {
	t.Helper()
	cpf := os.Getenv("TEST_CPF")
	if cpf == "" {
		skipOrFail(t, "TEST_CPF not set")
	}
	return cpf
}

// getAuthToken retrieves or generates an authentication token
func getAuthToken(t *testing.T) string {
	t.Helper()
	// Check if token is provided directly
	if token := os.Getenv("TEST_BEARER_TOKEN"); token != "" {
		return token
	}

	// Otherwise, authenticate with Keycloak
	keycloakURL := os.Getenv("TEST_KEYCLOAK_URL")
	realm := os.Getenv("TEST_KEYCLOAK_REALM")
	clientID := os.Getenv("TEST_KEYCLOAK_CLIENT_ID")
	clientSecret := os.Getenv("TEST_KEYCLOAK_CLIENT_SECRET")
	username := os.Getenv("TEST_USERNAME")
	password := os.Getenv("TEST_PASSWORD")

	// Identidade Carioca v2 has no password grant: a service account
	// (client_credentials) is used whenever a client secret is configured.
	useClientCredentials := clientSecret != ""
	if keycloakURL == "" || realm == "" || clientID == "" ||
		(!useClientCredentials && (username == "" || password == "")) {
		skipOrFail(t, "Keycloak credentials not configured")
	}

	tokenURL := fmt.Sprintf("%s/realms/%s/protocol/openid-connect/token", keycloakURL, realm)

	form := url.Values{}
	form.Set("client_id", clientID)
	if useClientCredentials {
		form.Set("grant_type", "client_credentials")
		form.Set("client_secret", clientSecret)
	} else {
		form.Set("grant_type", "password")
		form.Set("username", username)
		form.Set("password", password)
	}
	payload := form.Encode()

	req, err := http.NewRequest("POST", tokenURL, bytes.NewBufferString(payload))
	if err != nil {
		t.Fatalf("Failed to create auth request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Failed to authenticate: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// The body of a failed token request can echo the client or user: never print it.
		t.Fatalf("Authentication failed with status %d", resp.StatusCode)
	}

	var tokenResponse struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokenResponse); err != nil {
		t.Fatalf("Failed to decode token response: %v", err)
	}
	if tokenResponse.AccessToken == "" {
		t.Fatalf("Token response has no access_token")
	}

	return tokenResponse.AccessToken
}

// apiClient calls the API under test. An empty token sends no Authorization header.
type apiClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newAPIClient(baseURL, token string) *apiClient {
	return &apiClient{baseURL: baseURL, token: token, http: &http.Client{Timeout: 30 * time.Second}}
}

// authedClient returns a client with a token, skipping (or failing, with
// E2E_REQUIRE_AUTH) when the environment has no credentials or no TEST_CPF.
func authedClient(t *testing.T) (*apiClient, string) {
	t.Helper()
	baseURL := getBaseURL(t)
	token := getAuthToken(t)
	cpf := getTestCPF(t)
	return newAPIClient(baseURL, token), cpf
}

// apiResponse is the status and body of one call.
type apiResponse struct {
	status int
	body   []byte
}

// summary is the body for failure messages: bounded, since the body of an error is a
// short JSON, and never used for the 200 of a route that returns citizen data.
func (r apiResponse) summary() string {
	const max = 300
	if len(r.body) > max {
		return string(r.body[:max]) + "..."
	}
	return string(r.body)
}

// decode unmarshals the body into out, failing the test when it is not the JSON expected.
func (r apiResponse) decode(t *testing.T, out any) {
	t.Helper()
	if err := json.Unmarshal(r.body, out); err != nil {
		t.Fatalf("response (status %d) is not the expected JSON: %v", r.status, err)
	}
}

// call sends one request with a JSON body (nil for none) and returns its status and body.
func (c *apiClient) call(t *testing.T, method, path string, payload any) apiResponse {
	t.Helper()

	var reader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("Failed to marshal payload: %v", err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequest(method, c.baseURL+path, reader)
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// url.Error carries the whole URL (the CPF is in the path): report only the cause.
		if urlErr, ok := err.(*url.Error); ok {
			err = urlErr.Err
		}
		t.Fatalf("%s request failed: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response: %v", err)
	}
	return apiResponse{status: resp.StatusCode, body: body}
}

// expectStatus fails the test unless the call answered with the status wanted.
func expectStatus(t *testing.T, label string, got apiResponse, want int) {
	t.Helper()
	if got.status != want {
		t.Fatalf("%s: expected status %d, got %d. Body: %s", label, want, got.status, got.summary())
	}
}
