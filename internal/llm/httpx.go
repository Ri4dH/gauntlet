package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

// maxResponseBytes caps provider response bodies.
const maxResponseBytes = 32 << 20

// retryPolicy controls retries on 429 and 5xx responses.
type retryPolicy struct {
	attempts int
	base     time.Duration
}

var defaultRetry = retryPolicy{attempts: 3, base: 500 * time.Millisecond}

// postJSON POSTs body to url with headers, retrying retryable failures, and
// decodes a 2xx JSON response into out.
func postJSON(ctx context.Context, hc *http.Client, provider, url string, headers map[string]string,
	body any, out any, rp retryPolicy) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("%s: encode request: %w", provider, err)
	}
	var lastErr error
	for attempt := 0; attempt < rp.attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(rp.base << (attempt - 1)):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		lastErr = doPost(ctx, hc, provider, url, headers, payload, out)
		var apiErr *APIError
		if lastErr == nil || !errors.As(lastErr, &apiErr) || !apiErr.Retryable {
			return lastErr
		}
	}
	return lastErr
}

func doPost(ctx context.Context, hc *http.Client, provider, url string, headers map[string]string,
	payload []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("%s: build request: %w", provider, err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", provider, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("%s: read response: %w", provider, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &APIError{
			Provider:  provider,
			Status:    resp.StatusCode,
			Message:   Redact(excerpt(data, 500)),
			Retryable: resp.StatusCode == 429 || resp.StatusCode >= 500,
		}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s: decode response: %w", provider, err)
	}
	return nil
}

func excerpt(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	return string(b)
}

var secretRe = regexp.MustCompile(`(sk-[A-Za-z0-9_-]{8,}|sk-ant-[A-Za-z0-9_-]{8,}|[0-9a-f]{64}|Bearer\s+[A-Za-z0-9._-]{8,})`)

// Redact removes things that look like API keys or attempt tokens from text
// destined for logs, errors or events.
func Redact(s string) string { return secretRe.ReplaceAllString(s, "[REDACTED]") }
