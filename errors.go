package mgsdk

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	// ErrNoREST is returned by REST methods when the client has no REST URL.
	ErrNoREST = errors.New("mgsdk: REST URL is not configured")
	// ErrNoGRPC is returned by gRPC methods when the client has no gRPC address or connection.
	ErrNoGRPC = errors.New("mgsdk: gRPC is not configured")
)

// APIError is a non-2xx response from the REST API.
//
// The gateway reports REST failures with the same gRPC status codes as its
// gRPC API, so Code is a gRPC code name such as "NotFound". [Code] converts
// either kind of error to a [codes.Code].
type APIError struct {
	StatusCode int    `json:"-"`
	Code       string `json:"code"`    // gRPC code name, such as "NotFound".
	Message    string `json:"message"` // Human-readable reason.
}

func (e *APIError) Error() string {
	return fmt.Sprintf("mgsdk: %d %s: %s", e.StatusCode, e.Code, e.Message)
}

// GRPCCode returns e.Code as a gRPC code.
func (e *APIError) GRPCCode() codes.Code {
	if code, ok := codesByName[e.Code]; ok {
		return code
	}
	return codeForHTTPStatus(e.StatusCode)
}

// Code returns the gRPC code of err, so REST and gRPC failures can be handled
// alike. It returns [codes.OK] for nil, the code of an [*APIError] or a gRPC
// status error, [codes.Canceled] or [codes.DeadlineExceeded] for context
// errors, and [codes.Unknown] otherwise. err may be wrapped.
func Code(err error) codes.Code {
	if err == nil {
		return codes.OK
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.GRPCCode()
	}
	if st, ok := status.FromError(err); ok {
		return st.Code()
	}
	switch {
	case errors.Is(err, context.Canceled):
		return codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded
	}
	return codes.Unknown
}

// IsNotFound reports whether err means the file or upload does not exist,
// over either REST or gRPC.
func IsNotFound(err error) bool {
	return Code(err) == codes.NotFound
}

// IsAlreadyExists reports whether err means the destination file exists and
// overwrite was not requested, over either REST or gRPC.
func IsAlreadyExists(err error) bool {
	return Code(err) == codes.AlreadyExists
}

var codesByName = func() map[string]codes.Code {
	names := make(map[string]codes.Code)
	for code := codes.OK; code <= codes.Unauthenticated; code++ {
		names[code.String()] = code
	}
	return names
}()

// codeForHTTPStatus inverts the gateway's gRPC-to-HTTP status mapping, for
// error bodies that carry no code (such as a reverse proxy's 502).
func codeForHTTPStatus(statusCode int) codes.Code {
	switch statusCode {
	case http.StatusBadRequest:
		return codes.InvalidArgument
	case http.StatusUnauthorized:
		return codes.Unauthenticated
	case http.StatusForbidden:
		return codes.PermissionDenied
	case http.StatusNotFound:
		return codes.NotFound
	case http.StatusConflict:
		return codes.FailedPrecondition
	case http.StatusRequestEntityTooLarge, http.StatusTooManyRequests:
		return codes.ResourceExhausted
	case http.StatusRequestedRangeNotSatisfiable:
		return codes.OutOfRange
	case http.StatusUnprocessableEntity:
		return codes.DataLoss
	case http.StatusNotImplemented:
		return codes.Unimplemented
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return codes.Unavailable
	case http.StatusGatewayTimeout:
		return codes.DeadlineExceeded
	}
	if statusCode >= 500 {
		return codes.Internal
	}
	return codes.Unknown
}
