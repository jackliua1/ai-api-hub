package apperr_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"ai-api-hub/internal/apperr"
)

var _ error = (*apperr.Error)(nil)

// TestCodeTableStatusMapping pins every code of the shared table (design
// section 5.0) to its HTTP status so a typo cannot drift a handler response.
func TestCodeTableStatusMapping(t *testing.T) {
	tests := []struct {
		code       int
		wantStatus int
	}{
		{apperr.CodeMissingParam, http.StatusBadRequest},
		{apperr.CodeInvalidAmount, http.StatusBadRequest},
		{apperr.CodeUnauthorized, http.StatusUnauthorized},
		{apperr.CodeInsufficientBalance, http.StatusPaymentRequired},
		{apperr.CodeForbidden, http.StatusForbidden},
		{apperr.CodeNotAdmin, http.StatusForbidden},
		{apperr.CodeAccountNotReviewed, http.StatusForbidden},
		{apperr.CodeRegisterClosed, http.StatusForbidden},
		{apperr.CodeInviteOnly, http.StatusForbidden},
		{apperr.CodeNotFound, http.StatusNotFound},
		{apperr.CodeKeyNotFound, http.StatusNotFound},
		{apperr.CodeConflict, http.StatusConflict},
		{apperr.CodeOrderProcessed, http.StatusConflict},
		{apperr.CodeInviteExhausted, http.StatusConflict},
		{apperr.CodeInviteUsed, http.StatusConflict},
		{apperr.CodeRateLimited, http.StatusTooManyRequests},
		{apperr.CodeInternal, http.StatusInternalServerError},
		{apperr.CodeUpstreamError, http.StatusBadGateway},
		{apperr.CodeNoAvailableChannel, http.StatusServiceUnavailable},
		{apperr.CodeUpstreamTimeout, http.StatusGatewayTimeout},
	}

	for _, tt := range tests {
		e := apperr.New(tt.code)
		if e.Code != tt.code {
			t.Errorf("New(%d).Code = %d, want the requested code", tt.code, e.Code)
		}
		if e.HTTPStatus != tt.wantStatus {
			t.Errorf("New(%d).HTTPStatus = %d, want %d", tt.code, e.HTTPStatus, tt.wantStatus)
		}
		if e.Message == "" {
			t.Errorf("New(%d).Message is empty, every table code needs a client-safe message", tt.code)
		}
		if e.OpenAIType == "" {
			t.Errorf("New(%d).OpenAIType is empty, the /v1 domain needs a type", tt.code)
		}
		if got := e.Error(); got == "" {
			t.Errorf("New(%d).Error() is empty", tt.code)
		}
	}
}

// TestNewRejectsInvalidCodes makes success (0) and unknown codes impossible to
// emit as an error; they collapse into the internal error instead, while the
// bad code stays reachable in the log-only cause.
func TestNewRejectsInvalidCodes(t *testing.T) {
	for _, code := range []int{apperr.CodeOK, 99999, -1} {
		e := apperr.New(code)
		if e.Code != apperr.CodeInternal || e.HTTPStatus != http.StatusInternalServerError {
			t.Errorf("New(%d) = code %d status %d, want the internal fallback", code, e.Code, e.HTTPStatus)
		}
		if e.Message != "internal_error" {
			t.Errorf("New(%d).Message = %q, want %q", code, e.Message, "internal_error")
		}
		if !strings.Contains(e.Error(), fmt.Sprintf("invalid error code %d", code)) {
			t.Errorf("New(%d) lost the invalid code report: %v", code, e)
		}
	}
}

// TestFromMapsAnyError covers the errors.As mapping used by httpx.
func TestFromMapsAnyError(t *testing.T) {
	t.Run("plain error becomes internal with cause", func(t *testing.T) {
		cause := errors.New("dial tcp 10.0.0.5:5432: connect: refused")
		e := apperr.From(fmt.Errorf("load user: %w", cause))
		if e.Code != apperr.CodeInternal {
			t.Errorf("code = %d, want %d", e.Code, apperr.CodeInternal)
		}
		if e.HTTPStatus != http.StatusInternalServerError {
			t.Errorf("status = %d, want %d", e.HTTPStatus, http.StatusInternalServerError)
		}
		if !errors.Is(e, cause) {
			t.Errorf("From dropped the cause: %v", e)
		}
	})

	t.Run("wrapped apperr keeps its code", func(t *testing.T) {
		e := apperr.From(fmt.Errorf("load key: %w", apperr.New(apperr.CodeKeyNotFound)))
		if e.Code != apperr.CodeKeyNotFound {
			t.Errorf("code = %d, want %d", e.Code, apperr.CodeKeyNotFound)
		}
		if e.HTTPStatus != http.StatusNotFound {
			t.Errorf("status = %d, want %d", e.HTTPStatus, http.StatusNotFound)
		}
	})

	t.Run("nil becomes internal", func(t *testing.T) {
		e := apperr.From(nil)
		if e == nil || e.Code != apperr.CodeInternal {
			t.Errorf("From(nil) = %v, want a non-nil internal error", e)
		}
	})

	t.Run("hand-built struct is normalised from the table", func(t *testing.T) {
		e := apperr.From(&apperr.Error{Code: apperr.CodeMissingParam})
		if e.HTTPStatus != http.StatusBadRequest {
			t.Errorf("status = %d, want %d from the table", e.HTTPStatus, http.StatusBadRequest)
		}
		if e.Message != "参数缺失" {
			t.Errorf("message = %q, want the table message", e.Message)
		}
		if e.OpenAIType == "" {
			t.Error("OpenAIType is empty, want the table type")
		}
	})

	t.Run("hand-built unknown code collapses to internal", func(t *testing.T) {
		e := apperr.From(&apperr.Error{Code: 424242, HTTPStatus: http.StatusOK, Message: "custom"})
		if e.Code != apperr.CodeInternal || e.HTTPStatus != http.StatusInternalServerError {
			t.Errorf("From(hand-built unknown) = code %d status %d, want internal", e.Code, e.HTTPStatus)
		}
	})
}

// TestErrorsIsMatchesByCode documents the sentinel comparison services use.
func TestErrorsIsMatchesByCode(t *testing.T) {
	wrapped := fmt.Errorf("consume invite: %w", apperr.New(apperr.CodeInviteExhausted))

	if !errors.Is(wrapped, apperr.New(apperr.CodeInviteExhausted)) {
		t.Error("errors.Is should match the same business code through wrapping")
	}
	if errors.Is(wrapped, apperr.New(apperr.CodeInviteUsed)) {
		t.Error("errors.Is must not match a different business code")
	}
	if errors.Is(errors.New("boom"), apperr.New(apperr.CodeInternal)) {
		t.Error("a plain error must not claim a business code")
	}
}

// TestWithMessageAllowsUserFacingDetailOnly keeps 4xx messages overridable
// while server-side codes can never carry arbitrary client text.
func TestWithMessageAllowsUserFacingDetailOnly(t *testing.T) {
	t.Run("4xx override survives", func(t *testing.T) {
		e := apperr.From(apperr.New(apperr.CodeMissingParam).WithMessage("参数缺失：username"))
		if e.Message != "参数缺失：username" {
			t.Errorf("message = %q, want the override", e.Message)
		}
		if e.HTTPStatus != http.StatusBadRequest {
			t.Errorf("status = %d, want %d", e.HTTPStatus, http.StatusBadRequest)
		}
	})

	t.Run("5xx override is discarded", func(t *testing.T) {
		e := apperr.New(apperr.CodeInternal).WithMessage("pgx: connection pool exhausted")
		if e.Message != "internal_error" {
			t.Errorf("message = %q, want %q", e.Message, "internal_error")
		}
	})
}

// TestWithCauseKeepsDetailsLogOnly proves details ride along for slog without
// changing the client-visible fields.
func TestWithCauseKeepsDetailsLogOnly(t *testing.T) {
	cause := errors.New("pq: duplicate key value violates unique constraint")
	e := apperr.New(apperr.CodeConflict).WithCause(cause)

	if !errors.Is(e, cause) {
		t.Errorf("WithCause lost the cause: %v", e)
	}
	if e.Message != "状态冲突" {
		t.Errorf("message = %q, want the table message", e.Message)
	}
	if !errors.Is(fmt.Errorf("insert user: %w", e), cause) {
		t.Error("cause must stay reachable through fmt.Errorf wrapping")
	}
}
