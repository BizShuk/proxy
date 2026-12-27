package embedding

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	BACKEND_TIMEOUT    = 120 * time.Second
	MAX_RESPONSE_BYTES = 64 << 20
)

// newHTTPClient never follows redirects, so a key header stays with its host.
func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       BACKEND_TIMEOUT,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// postJSON returns the status and body of any HTTP response; err means the
// host could not be reached or read.
func postJSON(ctx context.Context, client *http.Client, url string, header http.Header, payload any) (int, []byte, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, fmt.Errorf("encode embedding request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(encoded))
	if err != nil {
		return 0, nil, fmt.Errorf("create embedding request: %w", err)
	}
	for name, values := range header {
		request.Header[name] = values
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, MAX_RESPONSE_BYTES))
	if err != nil {
		return 0, nil, fmt.Errorf("read embedding response: %w", err)
	}
	return response.StatusCode, body, nil
}
