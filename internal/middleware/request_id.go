// Package middleware holds the Gin middleware of the gateway: request id
// correlation, panic recovery, and JWT session authentication; rate limiting
// comes later.
package middleware

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/httpx"
)

const (
	// MaxRequestIDLen bounds client-supplied ids to the
	// usage_logs.request_id varchar(64) column (design section 4.2). Ids
	// longer than this are replaced instead of truncated, so one id always
	// means exactly one request.
	MaxRequestIDLen = 64

	// requestIDPrefix marks generated ids in logs and list pages.
	requestIDPrefix = "req_"
)

// fallbackSeq backs newRequestID if crypto/rand is unavailable.
var fallbackSeq atomic.Uint64

// RequestID propagates X-Request-Id (design section 5.0, point 4): a valid
// client-supplied id is echoed for correlation, anything else is replaced by
// a bounded generated one. The id is written to the response header before
// the handler runs — so it survives panics — and stored in the Gin context
// for slog and usage_logs.request_id.
//
// Install it first, before Recovery:
//
//	router.Use(middleware.RequestID(), middleware.Recovery())
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := resolveRequestID(c.GetHeader(httpx.HeaderRequestID))
		c.Set(httpx.RequestIDKey, id)
		c.Header(httpx.HeaderRequestID, id)
		c.Next()
	}
}

// resolveRequestID echoes raw when it is a bounded, log-safe token and mints
// a fresh id otherwise, so client input can never reach the logs or the
// database column unchecked.
func resolveRequestID(raw string) string {
	if validRequestID(raw) {
		return raw
	}
	return newRequestID()
}

// validRequestID enforces the bound and an allow-list charset (letters,
// digits, '-', '_', '.', ':') that stays safe in headers, slog and SQL.
func validRequestID(id string) bool {
	if id == "" || len(id) > MaxRequestIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		case b == '-', b == '_', b == '.', b == ':':
		default:
			return false
		}
	}
	return true
}

// newRequestID mints "req_" + 16 random bytes (36 chars, inside the bound).
// The timestamp/counter fallback keeps the middleware panic-free even if
// crypto/rand fails: RequestID runs before Recovery, so it must not throw.
func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return requestIDPrefix + hex.EncodeToString(b[:])
	}
	return requestIDPrefix + strconv.FormatInt(time.Now().UnixNano(), 16) +
		"-" + strconv.FormatUint(fallbackSeq.Add(1), 16)
}
