package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// httpJSON performs one JSON POST and decodes the response. Non-2xx answers
// become *HTTPError with the server's detail message when it provides one.
func httpJSON(ctx context.Context, client *http.Client, method, url string,
	headers map[string]string, body any, out any) error {

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeError(resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("bad JSON from %s: %w", url, err)
	}
	return nil
}

func decodeError(code int, data []byte) *HTTPError {
	detail := string(bytes.TrimSpace(data))
	if len(detail) > 500 {
		detail = detail[:500]
	}
	var parsed struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(data, &parsed) == nil && parsed.Error != nil {
		switch e := parsed.Error.(type) {
		case string:
			detail = e
		case map[string]any:
			if msg, ok := e["message"].(string); ok && msg != "" {
				detail = msg
			}
		}
	}
	return &HTTPError{Code: code, Detail: detail}
}

// defaultHTTPClient is shared by all providers.
func defaultHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout}
}
