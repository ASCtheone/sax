package errs

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestStatus(t *testing.T) {
	tests := []struct {
		err  error
		want int
	}{
		{NotFound("No such image: x"), http.StatusNotFound},
		{Conflict("in use"), http.StatusConflict},
		{Invalid("bad ref"), http.StatusBadRequest},
		{Unauthorized("denied"), http.StatusUnauthorized},
		{NotModified("already started"), http.StatusNotModified},
		{Forbidden("predefined"), http.StatusForbidden},
		{fmt.Errorf("wrapped: %w", NotFound("x")), http.StatusNotFound},
		{errors.New("boom"), http.StatusInternalServerError},
	}
	for _, tt := range tests {
		if got := Status(tt.err); got != tt.want {
			t.Errorf("Status(%v) = %d, want %d", tt.err, got, tt.want)
		}
	}
	if NotFound("No such image: x").Error() != "No such image: x" {
		t.Fatal("message must be kept verbatim (Docker clients show it)")
	}
	if !IsNotModified(NotModified("x")) || IsNotModified(NotFound("x")) {
		t.Fatal("IsNotModified")
	}
	if !IsNotFound(fmt.Errorf("w: %w", NotFound("x"))) || IsNotFound(Conflict("x")) {
		t.Fatal("IsNotFound")
	}
}
