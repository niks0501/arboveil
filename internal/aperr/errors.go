package aperr

import (
	"errors"
	"fmt"
)

// Error is a self-healing structured error returned in JSON and text CLI outputs.
type Error struct {
	Code       string         `json:"code"`
	Reason     string         `json:"reason"`
	FixCommand string         `json:"fix_command,omitempty"`
	Details    map[string]any `json:"details,omitempty"`
	Err        error          `json:"-"`
}

func (e *Error) Error() string {
	if e.FixCommand != "" {
		return fmt.Sprintf("%s: %s (fix: %s)", e.Code, e.Reason, e.FixCommand)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Reason)
}

func (e *Error) Unwrap() error {
	return e.Err
}

// New constructs a structured self-healing error.
func New(code, reason, fixCommand string) *Error {
	return &Error{
		Code:       code,
		Reason:     reason,
		FixCommand: fixCommand,
	}
}

// Wrap constructs a structured self-healing error wrapping an underlying error.
func Wrap(err error, code, reason, fixCommand string) *Error {
	return &Error{
		Code:       code,
		Reason:     reason,
		FixCommand: fixCommand,
		Err:        err,
	}
}

// WithDetails attaches structured non-secret context to the error.
func (e *Error) WithDetails(details map[string]any) *Error {
	e.Details = details
	return e
}

// From extracts an *Error from err or wraps an unknown error with a generic code.
func From(err error) *Error {
	if err == nil {
		return nil
	}
	var ae *Error
	if errors.As(err, &ae) {
		return ae
	}
	return &Error{
		Code:       "INTERNAL_ERROR",
		Reason:     err.Error(),
		FixCommand: "arboveil doctor --json",
		Err:        err,
	}
}
