package mgsdk

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// maxErrorBody bounds the error body read into an [APIError].
const maxErrorBody = 64 * 1024

// do sends req, authenticating with token or else the API key, and decodes a
// JSON response into out. Non-2xx responses become *APIError.
func (c *Client) do(req *http.Request, token string, out any) error {
	credential := token
	if credential == "" {
		credential = c.apiKey
	}
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return responseError(resp)
	}

	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("mgsdk: decode %s %s response: %w", req.Method, req.URL.Path, err)
	}
	return nil
}

// responseError reads a non-2xx response into an *APIError. The caller
// closes the body.
func responseError(resp *http.Response) error {
	apiErr := &APIError{StatusCode: resp.StatusCode}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	// Errors from something other than the gateway, such as a reverse
	// proxy's 502, carry no code: derive it from the HTTP status.
	if json.Unmarshal(data, apiErr) != nil || apiErr.Code == "" {
		apiErr.Code = codeForHTTPStatus(resp.StatusCode).String()
		apiErr.Message = strings.TrimSpace(string(data))
	}
	return apiErr
}
