package ml

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// Client communicates with the ML Service. It does not remember failures:
// whether the service is available is up to the ML probe in capabilities.
type Client struct {
	baseURL    string
	httpClient *http.Client
	// speechClient has no time limit of its own: the calls set one each.
	speechClient *http.Client
}

const (
	requestTimeout  = 30 * time.Second
	maxResponseSize = 1 << 20
	maxLoggedError  = 500
)

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout: requestTimeout,
		},
		speechClient: &http.Client{},
	}
}

// Post sends a JSON request to the ML service. An error names only the status
// of a rejected request; the details go to the log.
func (c *Client) Post(ctx context.Context, path string, body any) (json.RawMessage, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ml service request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return nil, fmt.Errorf("read ml response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		slog.Warn("ml service rejected a request", "path", path, "status", resp.StatusCode, "body", string(respBody[:min(len(respBody), maxLoggedError)]))
		return nil, fmt.Errorf("ml service returned %d", resp.StatusCode)
	}
	return json.RawMessage(respBody), nil
}

// Health checks if the ML service is ready for API-facing work.
func (c *Client) Health(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/readyz", nil)
	if err != nil {
		return false, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK, nil
}
