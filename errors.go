package mgsdk

import (
	"errors"
	"fmt"
	"net/http"
)

// ErrNoREST is returned by REST methods when the client has no REST URL.
var ErrNoREST = errors.New("mgsdk: REST URL is not configured")

// ErrNoGRPC is returned by gRPC methods when the client has no gRPC address or connection.
var ErrNoGRPC = errors.New("mgsdk: gRPC is not configured")

// APIError is a non-2xx response from the REST API.
type APIError struct {
	StatusCode int    `json:"-"`
	Code       string `json:"code"`    // gRPC-style code name, such as "NotFound", or an API-specific code.
	Message    string `json:"message"` // Human-readable reason.
}

func (e *APIError) Error() string {
	return fmt.Sprintf("mgsdk: %d %s: %s", e.StatusCode, e.Code, e.Message)
}

// IsNotFound reports whether err is a REST 404 response.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}
