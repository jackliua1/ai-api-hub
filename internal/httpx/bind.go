package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
)

// MaxBodyBytes caps every business-domain JSON body. The M1 payloads (login,
// registration, key metadata) are tiny; anything beyond this is malformed or
// hostile input (design section 5.0: JSON decoding limits).
const MaxBodyBytes = 64 << 10

// DecodeJSON parses exactly one JSON document into dst — the single request
// decoder of the business domain, so every route enforces the same limits:
//
//   - the body size is capped at MaxBodyBytes (413-class failure becomes a
//     shared 40001, the client sees a parameter error, not a stack);
//   - unknown fields are rejected (40001) so a typo in a field name fails
//     loudly instead of silently dropping the value;
//   - trailing content after the first document is rejected — `{}{}` is not
//     a valid request.
//
// The error is the shared 40001 through the code table; handlers just pass it
// to Error like any service error.
func DecodeJSON(c *gin.Context, dst any) error {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, MaxBodyBytes)
	dec := json.NewDecoder(c.Request.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		return invalidBody(err)
	}
	// A second document (or garbage after the first) is not a valid request.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return invalidBody(fmt.Errorf("unexpected content after JSON body: %w", err))
	}
	return nil
}

// invalidBody builds the shared 40001 for a rejected body: the client-facing
// message names the parameter, the parser detail stays log-only through
// WithCause (design section 5.0: internal detail never reaches a client).
func invalidBody(cause error) error {
	return apperr.New(apperr.CodeMissingParam).
		WithMessage("参数非法：body").
		WithCause(cause)
}
