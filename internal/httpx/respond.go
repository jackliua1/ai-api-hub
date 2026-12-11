// Package httpx is the single exit for business-domain HTTP responses
// (design section 5.0): the success/error envelopes plus the X-Request-Id
// context key shared with internal/middleware. Handlers must call OK/Error
// instead of hand-building JSON.
package httpx

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
)

const (
	// HeaderRequestID is the correlation header propagated end to end:
	// entry point → response → slog → usage_logs.request_id
	// (design section 5.0, point 4).
	HeaderRequestID = "X-Request-Id"

	// HeaderRetryAfter accompanies 429 responses (design section 5.0,
	// point 6). A caller that knows the concrete delay sets it before
	// calling Error; otherwise a default is filled in.
	HeaderRetryAfter = "Retry-After"

	// RequestIDKey is the Gin context key middleware.RequestID writes and
	// RequestID reads.
	RequestIDKey = "request_id"

	// messageOK is the fixed success message of the envelope.
	messageOK = "ok"

	// defaultRetryAfterSeconds is the fallback hint supplied when no rate
	// limiter set HeaderRetryAfter itself.
	defaultRetryAfterSeconds = 60
)

// RequestID returns the id stored by middleware.RequestID, or "" when that
// middleware is not installed.
func RequestID(c *gin.Context) string {
	return c.GetString(RequestIDKey)
}

// envelope is the shared business response shape. Data is nil for errors,
// which serializes as `"data": null` exactly as the contract requires.
type envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

// OK writes {"code":0,"message":"ok","data":...} with HTTP 200.
func OK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, envelope{Code: apperr.CodeOK, Message: messageOK, Data: data})
}

// Error maps any error onto the business envelope with the safe HTTP status
// of the shared code table: known *apperr.Error codes keep their status and
// message, everything else collapses into 50000/internal_error. Internal
// detail goes to slog only and never into the body.
func Error(c *gin.Context, err error) {
	e := apperr.From(err)
	logError(c, e, err)

	// A started response (e.g. a stream) can no longer carry the envelope;
	// logging must not corrupt what the client already received.
	if c.Writer.Written() {
		return
	}
	// Every 429 carries Retry-After (design section 5.0, point 6). A caller
	// that knows the real delay — the future rate limiter — sets the header
	// first and this default never overwrites it.
	if e.Code == apperr.CodeRateLimited && c.Writer.Header().Get(HeaderRetryAfter) == "" {
		c.Header(HeaderRetryAfter, strconv.Itoa(defaultRetryAfterSeconds))
	}
	c.JSON(e.HTTPStatus, envelope{Code: e.Code, Message: e.Message, Data: nil})
}

// OpenAIError is the single exit of the /v1 domain (design section 5.0
// 域一): {"error":{"message","type","param","code"}} with the OpenAI HTTP
// status. The message/type/code all come from the shared apperr table (plus
// any WithOpenAICode specialization); handlers never build the envelope by
// hand. Logging matches Error — every 4xx WARN, every 5xx ERROR, request id
// attached, internal detail body-free.
func OpenAIError(c *gin.Context, err error) {
	e := apperr.From(err)
	logError(c, e, err)
	if c.Writer.Written() {
		return
	}
	if e.Code == apperr.CodeRateLimited || e.Code == apperr.CodeKeyDailyQuota {
		if c.Writer.Header().Get(HeaderRetryAfter) == "" {
			c.Header(HeaderRetryAfter, strconv.Itoa(defaultRetryAfterSeconds))
		}
	}
	c.JSON(e.HTTPStatus, gin.H{"error": gin.H{
		"message": e.Message,
		"type":    e.OpenAIType,
		"param":   nil,
		"code":    openAICodeOrNull(e.OpenAICode),
	}})
}

// OpenAIErrorWithStatus is OpenAIError with an explicit status — the
// pipeline sometimes collapses distinctions the code table keeps (e.g. 503
// no_available_channel vs 502 upstream_error share one code).
func OpenAIErrorWithStatus(c *gin.Context, status int, err error) {
	e := apperr.From(err)
	if status <= 0 {
		status = e.HTTPStatus
	}
	logError(c, e, err)
	if c.Writer.Written() {
		return
	}
	if e.Code == apperr.CodeRateLimited || e.Code == apperr.CodeKeyDailyQuota {
		if c.Writer.Header().Get(HeaderRetryAfter) == "" {
			c.Header(HeaderRetryAfter, strconv.Itoa(defaultRetryAfterSeconds))
		}
	}
	c.JSON(status, gin.H{"error": gin.H{
		"message": e.Message,
		"type":    e.OpenAIType,
		"param":   nil,
		"code":    openAICodeOrNull(e.OpenAICode),
	}})
}

// MessagesErrorWithStatus renders the Anthropic Messages error envelope using
// the same safe messages and logging as the other /v1 endpoints.
func MessagesErrorWithStatus(c *gin.Context, status int, err error) {
	e := apperr.From(err)
	if status <= 0 {
		status = e.HTTPStatus
	}
	logError(c, e, err)
	if c.Writer.Written() {
		return
	}
	if status == http.StatusTooManyRequests && c.Writer.Header().Get(HeaderRetryAfter) == "" {
		c.Header(HeaderRetryAfter, strconv.Itoa(defaultRetryAfterSeconds))
	}
	kind := "api_error"
	switch status {
	case http.StatusUnauthorized:
		kind = "authentication_error"
	case http.StatusForbidden:
		kind = "permission_error"
	case http.StatusNotFound:
		kind = "not_found_error"
	case http.StatusRequestEntityTooLarge:
		kind = "request_too_large"
	case http.StatusTooManyRequests:
		kind = "rate_limit_error"
	default:
		if status < http.StatusInternalServerError {
			kind = "invalid_request_error"
		}
	}
	c.JSON(status, gin.H{
		"type":       "error",
		"error":      gin.H{"type": kind, "message": e.Message},
		"request_id": RequestID(c),
	})
}

// openAICodeOrNull keeps the envelope's code null when the table defines no
// OpenAI code for the business code (the contract allows null).
func openAICodeOrNull(code string) any {
	if code == "" {
		return nil
	}
	return code
}

// logError records every 4xx as WARN and every 5xx as ERROR with the business
// code and the request id, so alerting can count failures per code and one
// request id ties the log line to the caller (design section 5.0, point 6).
func logError(c *gin.Context, e *apperr.Error, err error) {
	// Prefer the original error: it carries the wrap context of the chain.
	// For a nil argument fall back to the normalised error, whose cause still
	// holds the detail.
	var detail any = e
	if err != nil {
		detail = err
	}

	attrs := []any{
		"code", e.Code,
		"http_status", e.HTTPStatus,
		"method", c.Request.Method,
		"path", c.Request.URL.Path,
		"request_id", RequestID(c),
		"error", detail,
	}
	if e.HTTPStatus >= http.StatusInternalServerError {
		slog.Error("request failed", attrs...)
		return
	}
	slog.Warn("request rejected", attrs...)
}
