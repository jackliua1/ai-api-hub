// Package openai holds the /v1 protocol handlers. They cap the body, read the
// platform API key, and hand the request to the common gateway pipeline.
package openai

import (
	"errors"
	"io"
	"strings"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/gateway"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/protocol"
)

func bearerKey(header string) string {
	scheme, token, found := strings.Cut(strings.TrimSpace(header), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func ChatCompletion(svc *gateway.Service) gin.HandlerFunc {
	return completion(svc, protocol.ChatCompletions)
}

func Messages(svc *gateway.Service) gin.HandlerFunc {
	return completion(svc, protocol.AnthropicMessages)
}

func Responses(svc *gateway.Service) gin.HandlerFunc {
	return completion(svc, protocol.Responses)
}

func completion(svc *gateway.Service, wireProtocol string) gin.HandlerFunc {
	return func(c *gin.Context) {
		writeError := func(status int, err error) {
			if wireProtocol == protocol.AnthropicMessages {
				httpx.MessagesErrorWithStatus(c, status, err)
				return
			}
			httpx.OpenAIErrorWithStatus(c, status, err)
		}
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, gateway.MaxBodyBytes+1))
		if err != nil {
			e := apperr.New(apperr.CodeMissingParam).WithOpenAICode("invalid_request").WithCause(err)
			writeError(e.HTTPStatus, e)
			return
		}
		if len(body) > gateway.MaxBodyBytes {
			e := apperr.New(apperr.CodeMissingParam).
				WithOpenAICode("invalid_request").WithMessage("请求体过大").
				WithCause(errors.New("body exceeds the 10 MiB cap"))
			writeError(e.HTTPStatus, e)
			return
		}
		key := bearerKey(c.GetHeader("Authorization"))
		// Anthropic SDKs send the platform key as X-Api-Key. When both headers
		// are present, Authorization has a single, predictable precedence.
		if wireProtocol == protocol.AnthropicMessages && c.GetHeader("Authorization") == "" {
			key = strings.TrimSpace(c.GetHeader("X-Api-Key"))
		}
		svc.ChatCompletion(c.Request.Context(), c.Writer, writeError, gateway.Inbound{
			BearerKey: key, ClientIP: c.ClientIP(), RequestID: httpx.RequestID(c),
			Protocol: wireProtocol, Body: body,
		})
	}
}
