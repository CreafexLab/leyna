// Package errs defines Leyna's stable error categories.
//
// Every error that reaches a user, a log, the UI or an MCP client is an
// *Error with a fixed category, a message written by Leyna and an optional
// remediation hint. Raw provider responses, SDK errors and command output are
// never placed in an *Error, so formatting one can never disclose a secret
// value.
package errs

import (
	"context"
	"errors"
	"fmt"
)

// Category is a stable, machine-readable error class.
type Category string

const (
	Usage            Category = "usage"
	Config           Category = "config"
	Trust            Category = "trust"
	Unauthenticated  Category = "unauthenticated"
	PermissionDenied Category = "permission_denied"
	NotFound         Category = "not_found"
	NotPublished     Category = "not_published"
	Conflict         Category = "conflict"
	Ambiguous        Category = "ambiguous_write"
	Validation       Category = "validation"
	Unavailable      Category = "unavailable"
	Limit            Category = "limit"
	ProdLocked       Category = "prod_locked"
	Unsupported      Category = "unsupported"
	Cancelled        Category = "cancelled"
	Internal         Category = "internal"
)

// ExitCode maps a category to a process exit status. Codes are stable.
func (c Category) ExitCode() int {
	switch c {
	case Usage:
		return 2
	case Config, Trust:
		return 3
	case Unauthenticated, PermissionDenied, ProdLocked:
		return 4
	case Conflict, Ambiguous:
		return 5
	case Validation, Limit:
		return 6
	case Unavailable:
		return 7
	case NotFound, NotPublished:
		return 8
	case Cancelled:
		return 130
	case Unsupported:
		return 9
	default:
		return 1
	}
}

// Error is a sanitized Leyna error.
type Error struct {
	Category    Category `json:"category"`
	Message     string   `json:"message"`
	Remediation string   `json:"remediation,omitempty"`
	// Names optionally lists variable names relevant to the error (never values).
	Names []string `json:"names,omitempty"`
	// cause is kept for errors.Is/As only and is never formatted.
	cause error
}

func (e *Error) Error() string {
	if e.Remediation != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Category, e.Message, e.Remediation)
	}
	return fmt.Sprintf("%s: %s", e.Category, e.Message)
}

// Unwrap exposes the cause to errors.Is without ever printing it.
func (e *Error) Unwrap() error { return e.cause }

// New creates an error.
func New(c Category, msg string) *Error { return &Error{Category: c, Message: msg} }

// Newf creates an error with a formatted message. Never pass secret values.
func Newf(c Category, format string, a ...any) *Error {
	return &Error{Category: c, Message: fmt.Sprintf(format, a...)}
}

// Wrap creates an error that keeps cause for errors.Is but never prints it.
func Wrap(c Category, cause error, msg string) *Error {
	return &Error{Category: c, Message: msg, cause: cause}
}

// WithHint returns e with a remediation hint.
func (e *Error) WithHint(h string) *Error { e.Remediation = h; return e }

// WithNames returns e with relevant variable names.
func (e *Error) WithNames(n []string) *Error { e.Names = n; return e }

// CategoryOf returns the category of err, or Internal.
func CategoryOf(err error) Category {
	var e *Error
	if errors.As(err, &e) {
		return e.Category
	}
	return Internal
}

// Is reports whether err has category c.
func Is(err error, c Category) bool { return err != nil && CategoryOf(err) == c }

// Sanitize converts any error into an *Error safe to display. Errors that are
// not already *Error are replaced by a generic internal error so that
// unexpected text from libraries is never shown.
func Sanitize(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.Canceled) {
		return New(Cancelled, "operation cancelled")
	}
	return Wrap(Internal, err, "unexpected internal error")
}
