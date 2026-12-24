// Package errs classifies engine errors so the API can answer with the
// status code Docker uses. Messages are shown to users verbatim.
package errs

import (
	"errors"
	"net/http"
)

type kind int

const (
	kindNotFound kind = iota + 1
	kindConflict
	kindInvalid
	kindUnauthorized
	kindNotModified
	kindForbidden
)

type classified struct {
	kind kind
	msg  string
}

func (e *classified) Error() string { return e.msg }

// NotFound is a missing object (404).
func NotFound(msg string) error { return &classified{kindNotFound, msg} }

// Conflict is an object in a state that forbids the operation (409).
func Conflict(msg string) error { return &classified{kindConflict, msg} }

// Invalid is a bad request parameter (400).
func Invalid(msg string) error { return &classified{kindInvalid, msg} }

// Unauthorized is a registry login or permission failure (401).
func Unauthorized(msg string) error { return &classified{kindUnauthorized, msg} }

// NotModified is a no-op request, like starting a running container (304).
func NotModified(msg string) error { return &classified{kindNotModified, msg} }

// Forbidden is an operation Docker refuses outright, like removing a
// predefined network (403).
func Forbidden(msg string) error { return &classified{kindForbidden, msg} }

// IsNotModified reports whether err (or what it wraps) is NotModified.
func IsNotModified(err error) bool { return kindOf(err) == kindNotModified }

// IsNotFound reports whether err (or what it wraps) is NotFound.
func IsNotFound(err error) bool { return kindOf(err) == kindNotFound }

// IsConflict reports whether err (or what it wraps) is Conflict.
func IsConflict(err error) bool { return kindOf(err) == kindConflict }

func kindOf(err error) kind {
	var c *classified
	if errors.As(err, &c) {
		return c.kind
	}
	return 0
}

// Status is the HTTP status for err.
func Status(err error) int {
	switch kindOf(err) {
	case kindNotFound:
		return http.StatusNotFound
	case kindConflict:
		return http.StatusConflict
	case kindInvalid:
		return http.StatusBadRequest
	case kindUnauthorized:
		return http.StatusUnauthorized
	case kindNotModified:
		return http.StatusNotModified
	case kindForbidden:
		return http.StatusForbidden
	}
	return http.StatusInternalServerError
}
