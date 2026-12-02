package hookflow

import (
	"errors"
	"fmt"
	"net/http"
)

// Static sentinel errors returned for client-side validation and transport
// policy violations.
var (
	ErrInvalidBaseURL        = errors.New("hookflow: base URL must be an absolute http or https URL without userinfo or fragment")
	ErrMissingAPIKey         = errors.New("hookflow: API key is required and must not contain whitespace or control characters")
	ErrInvalidOption         = errors.New("hookflow: invalid client option")
	ErrInvalidID             = errors.New("hookflow: identifier is required")
	ErrInvalidIdempotencyKey = errors.New("hookflow: Idempotency-Key must be 1 to 200 UTF-8 bytes without control characters")
	ErrInvalidRequest        = errors.New("hookflow: request is invalid")
	ErrResponseTooLarge      = errors.New("hookflow: response body exceeds configured size limit")
	ErrRedirectBlocked       = errors.New("hookflow: HTTP redirects are blocked by default")
	ErrPaginationStalled     = errors.New("hookflow: pagination stalled without advancing cursor")
)

// APIError represents an HTTP error returned by HookFlow (RFC 9457 Problem
// Details for /v1/ routes, or plain JSON error for /health/ routes).
//
// APIError never contains bearer tokens, request headers, or endpoint secrets.
type APIError struct {
	StatusCode int
	Type       string
	Title      string
	Detail     string
	Code       string
	Field      string
	ETag       string
	Allow      string
	RetryAfter string
}

// Error returns a bounded, secret-free description of the API error.
func (e *APIError) Error() string {
	if e == nil {
		return "<nil>"
	}
	code := e.Code
	if code == "" {
		code = http.StatusText(e.StatusCode)
	}
	if e.Field != "" && e.Detail != "" {
		return fmt.Sprintf("hookflow: HTTP %d %s (field=%s): %s", e.StatusCode, code, e.Field, e.Detail)
	}
	if e.Detail != "" {
		return fmt.Sprintf("hookflow: HTTP %d %s: %s", e.StatusCode, code, e.Detail)
	}
	return fmt.Sprintf("hookflow: HTTP %d %s", e.StatusCode, code)
}

// IsBadRequest reports whether e represents an HTTP 400 APIError.
func (e *APIError) IsBadRequest() bool {
	return e != nil && e.StatusCode == http.StatusBadRequest
}

// IsTooManyRequests reports whether e represents an HTTP 429 APIError.
func (e *APIError) IsTooManyRequests() bool {
	return e != nil && e.StatusCode == http.StatusTooManyRequests
}

// AsAPIError extracts an *APIError from err if present.
func AsAPIError(err error) (*APIError, bool) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr, true
	}
	return nil, false
}

// HasErrorCode reports whether err is an *APIError with the exact HookFlow
// problem code.
func HasErrorCode(err error, code string) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.Code == code
}

// IsBadRequest reports whether err is an HTTP 400 APIError.
func IsBadRequest(err error) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.IsBadRequest()
}

// IsUnauthorized reports whether err is an HTTP 401 APIError.
func IsUnauthorized(err error) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.StatusCode == http.StatusUnauthorized
}

// IsForbidden reports whether err is an HTTP 403 APIError.
func IsForbidden(err error) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.StatusCode == http.StatusForbidden
}

// IsNotFound reports whether err is an HTTP 404 APIError.
func IsNotFound(err error) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.StatusCode == http.StatusNotFound
}

// IsConflict reports whether err is an HTTP 409 APIError.
func IsConflict(err error) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.StatusCode == http.StatusConflict
}

// IsPreconditionFailed reports whether err is an HTTP 412 APIError.
func IsPreconditionFailed(err error) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.StatusCode == http.StatusPreconditionFailed
}

// IsPreconditionRequired reports whether err is an HTTP 428 APIError.
func IsPreconditionRequired(err error) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.StatusCode == http.StatusPreconditionRequired
}

// IsTooManyRequests reports whether err is an HTTP 429 APIError.
func IsTooManyRequests(err error) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.IsTooManyRequests()
}
