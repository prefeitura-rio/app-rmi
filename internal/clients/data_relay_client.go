package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/prefeitura-rio/app-rmi/internal/pii"
)

// dataRelayMaxErrorBody caps how much of an error response is read to summarize it.
const dataRelayMaxErrorBody = 64 << 10

// DataRelayAPIError is returned when Data Relay responds with a non-2xx status.
//
// The mailman API received the e-mail address (and the text) of the citizen, and an error response
// may repeat it, so the body is never kept: Error() carries only the HTTP status and the
// ResponseSummary (correlation id, code when it looks like an identifier, body size and names of
// the top-level keys). Error() ends up in the sync worker logs, the DLQ job and the
// email_last_error field of the VehicleConductor document.
type DataRelayAPIError struct {
	StatusCode int
	pii.ResponseSummary
}

func (e *DataRelayAPIError) Error() string {
	return fmt.Sprintf("data relay API returned status %d (%s)", e.StatusCode, e.ResponseSummary)
}

// DataRelayClient talks to the Data Relay API (mailman) for transactional email.
type DataRelayClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewDataRelayClient creates a Data Relay client. timeout defaults to 30s when <= 0.
func NewDataRelayClient(baseURL, apiKey string, timeout time.Duration) *DataRelayClient {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &DataRelayClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		apiKey:  strings.TrimSpace(apiKey),
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// Configured reports whether base URL and API key are both set.
func (c *DataRelayClient) Configured() bool {
	return c != nil && c.baseURL != "" && c.apiKey != ""
}

// EmailRequest is the Data Relay mailman payload.
type EmailRequest struct {
	ToAddresses  []string `json:"to_addresses"`
	CCAddresses  []string `json:"cc_addresses,omitempty"`
	BCCAddresses []string `json:"bcc_addresses,omitempty"`
	ReplyTo      []string `json:"reply_to,omitempty"`
	Subject      string   `json:"subject"`
	Body         string   `json:"body"`
	IsHTMLBody   bool     `json:"is_html_body"`
}

// SendEmail posts to {baseURL}/data/mailman with X-Api-Key.
func (c *DataRelayClient) SendEmail(ctx context.Context, req *EmailRequest) error {
	if c == nil || c.baseURL == "" {
		return fmt.Errorf("data relay base URL not configured")
	}
	if c.apiKey == "" {
		return fmt.Errorf("data relay API key not configured")
	}
	if req == nil {
		return fmt.Errorf("email request is nil")
	}
	if len(req.ToAddresses) == 0 {
		return fmt.Errorf("to_addresses is required")
	}

	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("failed to marshal email request: %w", err)
	}

	url := c.baseURL + "/data/mailman"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// A read error only shortens the summary; the body itself is never reported.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, dataRelayMaxErrorBody))
		return &DataRelayAPIError{
			StatusCode:      resp.StatusCode,
			ResponseSummary: pii.SummarizeResponse(resp.Header, body),
		}
	}
	return nil
}
