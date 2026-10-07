package middleware

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/httpx"
)

// Recovery turns a panic into the generic 50000 envelope. The panic value and
// the stack are written to slog only — the response body never contains them
// (design section 5.0, point 3: panic 恢复中间件兜底为 50000，响应体不含堆栈).
//
// Install it after RequestID so every log line carries the request id:
//
//	router.Use(middleware.RequestID(), middleware.Recovery())
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			// net/http convention: aborting an unfinished response (the
			// client hung up mid-stream) is intentional, not a failure.
			if err, ok := recovered.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				c.Abort()
				return
			}

			slog.Error("panic recovered",
				"panic", fmt.Sprint(recovered),
				"method", c.Request.Method,
				"path", c.Request.URL.Path,
				"request_id", httpx.RequestID(c),
				"stack", string(debug.Stack()),
			)

			// The response already started: the body cannot be replaced any
			// more, so only stop the chain and let the partial payload stand.
			if c.Writer.Written() {
				c.Abort()
				return
			}
			httpx.Error(c, apperr.New(apperr.CodeInternal))
			c.Abort()
		}()
		c.Next()
	}
}
