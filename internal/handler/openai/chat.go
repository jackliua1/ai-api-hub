// Package openai holds the /v1 OpenAI-compatible handlers (design section
// 5.1, envelope 域一). They are thin adapters: read the bearer key, cap the
// body, and hand everything to the gateway pipeline, which owns the response.
package openai

import (
	"errors"
	"io"
	"strings"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/gateway"
	"ai-api-hub/internal/httpx"
)

// bearerKey extracts the "Authorization: Bearer <key>" credential, case
// tolerant like middleware.bearerToken; anything else is empty and the
// authentication stage answers 401.
func bearerKey(header string) string {
	scheme, token, found := strings.Cut(strings.TrimSpace(header), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// ChatCompletion wires POST /v1/chat/completions to the gateway pipeline.
// The pipeline writes the response itself (streams go out live); the error
// writer routes every business failure through the single OpenAI exit.
func ChatCompletion(svc *gateway.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, gateway.MaxBodyBytes+1))
		if err != nil {
			httpx.OpenAIError(c, apperr.New(apperr.CodeMissingParam).
				WithOpenAICode("invalid_request").
				WithCause(err))
			return
		}
		if len(body) > gateway.MaxBodyBytes {
			httpx.OpenAIError(c, apperr.New(apperr.CodeMissingParam).
				WithOpenAICode("invalid_request").
				WithMessage("请求体过大").
				WithCause(errors.New("body exceeds the 10 MiB cap")))
			return
		}
		svc.ChatCompletion(c.Request.Context(), c.Writer,
			func(status int, err error) { httpx.OpenAIErrorWithStatus(c, status, err) },
			gateway.Inbound{
				BearerKey: bearerKey(c.GetHeader("Authorization")),
				ClientIP:  c.ClientIP(),
				RequestID: httpx.RequestID(c),
				Body:      body,
			})
	}
}
