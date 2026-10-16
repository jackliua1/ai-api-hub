// Package apperr holds the shared error type and the business error code
// table (design section 5.0). Service and repository layers return *Error
// (directly or wrapped with fmt.Errorf), handlers hand errors to the single
// response exit, and no internal detail ever reaches a client.
package apperr

import (
	"errors"
	"fmt"
)

// Error is the error type of every layer. The exported fields are the
// client-visible contract and always come from the shared code table; cause is
// log-only and is never serialized into a response.
type Error struct {
	Code       int
	HTTPStatus int
	Message    string
	OpenAIType string
	OpenAICode string

	// cause carries the underlying driver/context detail for slog. It is
	// unexported on purpose: responses may only expose the table fields.
	cause error
}

// errNilError reports a nil error passed to From (log-only).
var errNilError = errors.New("nil error passed to apperr.From")

// New builds an error from the shared code table. A code that is not in the
// table — including CodeOK — collapses into the internal error and remembers
// the offending code in the log-only cause, so a typo can never surface an
// unexpected status or message.
func New(code int) *Error {
	s, ok := table[code]
	if !ok {
		internal, _ := table[CodeInternal]
		return &Error{
			Code:       CodeInternal,
			HTTPStatus: internal.HTTPStatus,
			Message:    internal.Message,
			OpenAIType: internal.OpenAIType,
			cause:      fmt.Errorf("invalid error code %d", code),
		}
	}
	return &Error{
		Code:       code,
		HTTPStatus: s.HTTPStatus,
		Message:    s.Message,
		OpenAIType: s.OpenAIType,
		OpenAICode: s.OpenAICode,
	}
}

// Error implements error for logs only; its output never reaches a response.
// It always includes the wrapped cause so slog keeps the full detail.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.cause != nil {
		return fmt.Sprintf("code=%d http=%d: %s: %v", e.Code, e.HTTPStatus, e.Message, e.cause)
	}
	return fmt.Sprintf("code=%d http=%d: %s", e.Code, e.HTTPStatus, e.Message)
}

// Unwrap exposes the log-only cause so errors.Is/As can still reach it.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Is makes errors.Is match on the business code through any amount of
// fmt.Errorf wrapping: errors.Is(err, apperr.New(apperr.CodeInviteExhausted)).
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok || e == nil || t == nil {
		return false
	}
	return e.Code == t.Code
}

// WithMessage returns a copy carrying a user-facing detail message, e.g.
// "参数缺失：username". Server-side codes (5xx) keep the generic table message
// on purpose: no caller can push internal detail to a client that way.
func (e *Error) WithMessage(msg string) *Error {
	if e == nil {
		return nil
	}
	out := *e
	if msg == "" {
		return &out
	}
	if s, ok := table[e.Code]; !ok || s.HTTPStatus >= 500 {
		return &out
	}
	out.Message = msg
	return &out
}

// WithCause returns a copy whose log-only cause is cause. Responses are
// unaffected: the client still sees the table message.
func (e *Error) WithCause(cause error) *Error {
	if e == nil {
		return nil
	}
	out := *e
	out.cause = cause
	return &out
}

// WithOpenAICode returns a copy carrying the OpenAI-domain error code of
// design section 5.0 (e.g. expired_api_key instead of the table default
// invalid_api_key). The business domain ignores it; the /v1 writer emits it
// verbatim. Only non-5xx errors may specialize.
func (e *Error) WithOpenAICode(code string) *Error {
	if e == nil {
		return nil
	}
	out := *e
	if s, ok := table[e.Code]; ok && s.HTTPStatus < 500 {
		out.OpenAICode = code
	}
	return &out
}

// From maps any error — including nil — onto a client-safe *Error using
// errors.As. Unknown errors collapse into CodeInternal with a generic message
// while their detail stays reachable through Unwrap for slog.
func From(err error) *Error {
	if err == nil {
		return New(CodeInternal).WithCause(errNilError)
	}
	var e *Error
	if errors.As(err, &e) && e != nil {
		return normalize(e)
	}
	return New(CodeInternal).WithCause(err)
}

// normalize re-applies the shared table to an *Error found in a chain: the
// HTTP status and OpenAI type always come from the table (design section 5.0
// forbids handler-defined statuses), a 5xx message is forced back to the
// generic text, and an unknown code collapses into the internal error.
func normalize(e *Error) *Error {
	s, ok := table[e.Code]
	if !ok {
		out := New(CodeInternal)
		if e.cause != nil {
			out.cause = fmt.Errorf("invalid error code %d: %w", e.Code, e.cause)
		} else {
			out.cause = fmt.Errorf("invalid error code %d", e.Code)
		}
		return out
	}
	out := *e
	out.HTTPStatus = s.HTTPStatus
	out.OpenAIType = s.OpenAIType
	// A specialized OpenAI code (WithOpenAICode) survives normalization; the
	// table value is only the default.
	if e.OpenAICode == "" {
		out.OpenAICode = s.OpenAICode
	}
	if s.HTTPStatus >= 500 {
		out.Message = s.Message
	} else if out.Message == "" {
		out.Message = s.Message
	}
	return &out
}

// HasCode reports whether err carries the given business code, which is the
// readable form of the sentinel check for services.
func HasCode(err error, code int) bool {
	var e *Error
	return errors.As(err, &e) && e != nil && e.Code == code
}
