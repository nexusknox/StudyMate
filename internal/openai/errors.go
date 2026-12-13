package openai

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Error kinds. Every error returned by the client wraps exactly one of
// them, so callers can decide what to do with errors.Is without looking
// at status codes.
var (
	// ErrNotConfigured means no API key is set.
	ErrNotConfigured = errors.New("openai: API key not configured")
	// ErrAuth means the API rejected the key or its permissions (401, 403).
	ErrAuth = errors.New("openai: authentication failed")
	// ErrQuota means the account is out of credit (429 insufficient_quota).
	// Retrying does not help until billing is fixed.
	ErrQuota = errors.New("openai: quota exceeded")
	// ErrRateLimited means too many requests or tokens per minute (429).
	ErrRateLimited = errors.New("openai: rate limited")
	// ErrInvalidRequest means the request itself was rejected (400, 404,
	// 413, 422), for example an unknown model or an input that is too long.
	ErrInvalidRequest = errors.New("openai: invalid request")
	// ErrServer means the API failed (5xx).
	ErrServer = errors.New("openai: server error")
	// ErrTimeout means a request did not finish within the time limit.
	ErrTimeout = errors.New("openai: request timed out")
	// ErrUnavailable means the API could not be reached.
	ErrUnavailable = errors.New("openai: service unavailable")
	// ErrBadResponse means the API answered with something unusable.
	ErrBadResponse = errors.New("openai: unexpected response")
)

// Retryable reports whether err is temporary: a later attempt of the same
// request may succeed.
func Retryable(err error) bool {
	return errors.Is(err, ErrRateLimited) || errors.Is(err, ErrServer) ||
		errors.Is(err, ErrTimeout) || errors.Is(err, ErrUnavailable)
}

// APIError is an error response from the API.
type APIError struct {
	StatusCode int
	// Type, Code and Param come from the error body, when present.
	Type  string
	Code  string
	Param string
	// Message is the API's explanation, with the API key redacted and its
	// length bounded. It never contains request content.
	Message string
	// RequestID is the x-request-id header, useful for support requests.
	RequestID string
	// RetryAfter is the delay the API asked for, or 0.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "openai: HTTP %d", e.StatusCode)
	if e.Code != "" {
		fmt.Fprintf(&b, " (%s)", e.Code)
	} else if e.Type != "" {
		fmt.Fprintf(&b, " (%s)", e.Type)
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	if e.RequestID != "" {
		b.WriteString(" [request " + e.RequestID + "]")
	}
	return b.String()
}

// Unwrap returns the error kind, so errors.Is(err, ErrRateLimited) works.
func (e *APIError) Unwrap() error {
	switch {
	case e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden:
		return ErrAuth
	case e.StatusCode == http.StatusTooManyRequests && (e.Code == "insufficient_quota" || e.Type == "insufficient_quota"):
		return ErrQuota
	case e.StatusCode == http.StatusTooManyRequests:
		return ErrRateLimited
	case e.StatusCode == http.StatusRequestTimeout:
		return ErrTimeout
	case e.StatusCode == http.StatusConflict || e.StatusCode >= 500:
		// 409 is returned when a resource is briefly busy; the API
		// documentation treats it like a server error.
		return ErrServer
	}
	return ErrInvalidRequest
}

// maxMessageLen bounds error messages kept from API responses.
const maxMessageLen = 500

// redact removes the API key from s and bounds its length.
func redact(s, key string) string {
	if key != "" {
		s = strings.ReplaceAll(s, key, "[redacted]")
	}
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxMessageLen {
		s = string(r[:maxMessageLen]) + "…"
	}
	return s
}
