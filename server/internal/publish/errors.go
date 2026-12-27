package publish

import (
	"fmt"
	"net/http"

	"github.com/dick86114/applish/server/internal/manifest"
)

// APIError is an error that maps directly to an HTTP JSON error response.
// detail holds internal diagnostics for 500 errors: it is logged server-side
// and never sent to clients.
type APIError struct {
	Status  int
	Code    string
	Message string
	detail  string
}

func (e *APIError) Error() string {
	if e.detail != "" {
		return fmt.Sprintf("%s (%d): %s: %s", e.Code, e.Status, e.Message, e.detail)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.Status, e.Message)
}

func apiErr(status int, code, format string, args ...any) *APIError {
	return &APIError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// errInternal builds a 500 error. Internal details (paths, OS/IO errors,
// parse errors) are kept only in detail for server-side logging; the client
// always receives the fixed internal_error / "internal server error" body.
func errInternal(format string, args ...any) *APIError {
	return &APIError{
		Status:  http.StatusInternalServerError,
		Code:    "internal_error",
		Message: "internal server error",
		detail:  fmt.Sprintf(format, args...),
	}
}

// mapValidationError converts a manifest.ValidationError to a 400 APIError.
func mapValidationError(err error) *APIError {
	if ve, ok := err.(*manifest.ValidationError); ok {
		return &APIError{Status: http.StatusBadRequest, Code: ve.Code, Message: ve.Error()}
	}
	// Unknown error types must not be echoed to clients.
	return apiErr(http.StatusBadRequest, "bad_request", "invalid request")
}
