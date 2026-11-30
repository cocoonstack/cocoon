package utils

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"time"
)

const (
	HTTPTimeout = 30 * time.Second
	maxRetries  = 3
	baseBackoff = 100 * time.Millisecond
)

// APIError carries the HTTP status code from a REST API response.
type APIError struct {
	Code    int
	Message string
}

func (e *APIError) Error() string { return e.Message }

// NewSocketHTTPClient creates an HTTP client that dials a Unix socket.
func NewSocketHTTPClient(socketPath string) *http.Client {
	return NewSocketHTTPClientWithTimeout(socketPath, HTTPTimeout)
}

// NewSocketHTTPClientWithTimeout overrides HTTPTimeout for long ops (e.g. snapshot/restore on multi-GiB VMs).
func NewSocketHTTPClientWithTimeout(socketPath string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socketPath)
			},
		},
	}
}

// DoAPI sends a request and returns the body when the status is expectedStatus.
func DoAPI(ctx context.Context, hc *http.Client, method, url string, body []byte, expectedStatus int) ([]byte, error) {
	var reqBody io.Reader
	if body != nil {
		reqBody = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reqBody)
	if err != nil {
		return nil, fmt.Errorf("build request %s %s: %w", method, url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, url, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	rb, readErr := io.ReadAll(resp.Body)
	if resp.StatusCode != expectedStatus {
		msg := fmt.Sprintf("%s %s → %d: %s", method, url, resp.StatusCode, rb)
		if readErr != nil {
			msg += fmt.Sprintf(" (body read error: %v)", readErr)
		}
		return nil, &APIError{Code: resp.StatusCode, Message: msg}
	}
	if readErr != nil {
		return nil, fmt.Errorf("read response body %s %s: %w", method, url, readErr)
	}
	return rb, nil
}

func GetJSON[T any](ctx context.Context, hc *http.Client, base, endpoint string) (*T, error) {
	body, err := DoAPI(ctx, hc, http.MethodGet, base+endpoint, nil, http.StatusOK)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", endpoint, err)
	}
	out := new(T)
	if err := json.Unmarshal(body, out); err != nil {
		return nil, fmt.Errorf("decode %s: %w", endpoint, err)
	}
	return out, nil
}

// CheckSocket verifies that a Unix socket is connectable.
func CheckSocket(socketPath string) error {
	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		return err
	}
	return conn.Close()
}

// DoWithRetry retries fn with exponential backoff for transient errors.
func DoWithRetry[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	var zero T
	for i := 0; ; i++ {
		result, err := fn()
		if err == nil {
			return result, nil
		}
		if !isRetryable(err) || i == maxRetries {
			return zero, err
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(baseBackoff * time.Duration(1<<i)):
		}
	}
}

// DoAPIOnce sends one non-retried request; successCodes defaults to 204 and codes[1:] are tolerated alternatives.
func DoAPIOnce(ctx context.Context, hc *http.Client, method, url string, body []byte, successCodes ...int) ([]byte, error) {
	primary := http.StatusNoContent
	if len(successCodes) > 0 {
		primary = successCodes[0]
	}
	resp, apiErr := DoAPI(ctx, hc, method, url, body, primary)
	if apiErr == nil {
		return resp, nil
	}
	if ae, ok := errors.AsType[*APIError](apiErr); ok && len(successCodes) > 1 && slices.Contains(successCodes[1:], ae.Code) {
		return nil, nil
	}
	return nil, apiErr
}

// DoJSONOnce marshals payload and sends it via DoAPIOnce; kind names the payload in the marshal error.
func DoJSONOnce(ctx context.Context, hc *http.Client, method, url, kind string, payload any, successCodes ...int) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal %s: %w", kind, err)
	}
	return DoAPIOnce(ctx, hc, method, url, body, successCodes...)
}

// isRetryable returns true for transient errors (connection failures, 5xx, 429).
func isRetryable(err error) bool {
	if ae, ok := errors.AsType[*APIError](err); ok {
		return ae.Code >= 500 || ae.Code == http.StatusTooManyRequests
	}
	return true
}
