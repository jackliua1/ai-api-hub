// Package user holds the handlers of the user panel routes of design section
// 5.2. Each function below is a thin adapter: parse the request, call the
// service, and emit the result through internal/httpx — the single response
// exit. No handler in this package builds JSON by hand or invents a status
// code (design 5.0).
//
// Route registration (paths, HTTP methods, middleware.Authenticate) belongs
// to plan Task 7: these functions are mounted there, e.g.
//
//	router.GET("/api/user/keys", middleware.Authenticate(tokens, sessions), user.ListKeys(keys))
package user

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/service/apikey"
)

const (
	// defaultPage and defaultPageSize are the pagination defaults of design
	// section 5.0 (page 从 1 起, page_size 默认 20). The upper bound of 100
	// lives in the service so the rule exists exactly once.
	defaultPage     = 1
	defaultPageSize = apikey.DefaultPageSize

	// maxBodyBytes caps POST/PUT bodies. Key metadata is tiny; anything
	// beyond this is malformed or hostile input (design 5.0: JSON decoding
	// limits).
	maxBodyBytes = 64 << 10
)

// KeyService is the slice of internal/service/apikey these handlers call;
// *apikey.Service is the production implementation. The narrow interface
// keeps the HTTP layer unit-testable without a database, while the concrete
// types (apikey.IssueInput as the request DTO, apikey.APIKey as the response
// view) keep the design 5.6 field names in one place: the service package.
type KeyService interface {
	Issue(ctx context.Context, userID int64, in apikey.IssueInput) (apikey.APIKey, string, error)
	List(ctx context.Context, userID int64, page, pageSize int) (apikey.Page[apikey.APIKey], error)
	Update(ctx context.Context, userID, keyID int64, in apikey.UpdateInput) error
	Revoke(ctx context.Context, userID, keyID int64) error
}

// issuedKey is the response of POST /api/user/keys: the ordinary key view
// plus the plaintext credential. It is the only value in the whole site that
// carries a plaintext key, and it appears exactly once — in this response, at
// issuance (design 5.6: 明文 Key 仅签发接口响应含 key 字段，一次性).
// List, update and revoke have no path to it whatsoever.
type issuedKey struct {
	apikey.APIKey
	Key string `json:"key"`
}

// ListKeys handles GET /api/user/keys: the caller's keys in the site-wide
// pagination envelope {items, total, page, page_size} (design 5.0).
func ListKeys(svc KeyService) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		page, pageSize, err := paging(c)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		keys, err := svc.List(c.Request.Context(), uid, page, pageSize)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, keys)
	}
}

// IssueKey handles POST /api/user/keys: validates the requested limits,
// mints the credential and returns it with the one-time `key` field
// (design 5.2 签发响应含 key 明文字段，仅此一次).
func IssueKey(svc KeyService) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		var in apikey.IssueInput
		if err := decodeBody(c, &in); err != nil {
			httpx.Error(c, err)
			return
		}
		key, plaintext, err := svc.Issue(c.Request.Context(), uid, in)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, issuedKey{APIKey: key, Key: plaintext})
	}
}

// UpdateKey handles PUT /api/user/keys/:id: rename, enable/disable and every
// per-key limit (design 5.2). The response carries no data — the service
// returns only an error, so there is structurally nothing to leak.
func UpdateKey(svc KeyService) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		id, ok := keyID(c)
		if !ok {
			return
		}
		var in apikey.UpdateInput
		if err := decodeBody(c, &in); err != nil {
			httpx.Error(c, err)
			return
		}
		if err := svc.Update(c.Request.Context(), uid, id, in); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}

// RevokeKey handles DELETE /api/user/keys/:id. Revocation is a state change
// (status=revoked), never a row delete, and it is idempotent (design 3.5).
func RevokeKey(svc KeyService) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		id, ok := keyID(c)
		if !ok {
			return
		}
		if err := svc.Revoke(c.Request.Context(), uid, id); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}

// callerID extracts the authenticated user. middleware.Authenticate has
// already rejected unauthenticated requests on the routes of design 5.2, so a
// missing claim here means the route was mounted without the middleware —
// treat it as 40100 rather than running a handler with a zero identity.
func callerID(c *gin.Context) (int64, bool) {
	uid, ok := middleware.UserID(c)
	if !ok {
		httpx.Error(c, apperr.New(apperr.CodeUnauthorized).
			WithCause(errors.New("handler/user: request carries no authenticated claims")))
		return 0, false
	}
	return uid, true
}

// paging reads `page` / `page_size` per design 5.0. An absent parameter
// falls back to the documented defaults; a present-but-unparsable one is
// 40001 — the range itself (≥ 1, ≤ 100) is enforced once, in the service.
func paging(c *gin.Context) (page, pageSize int, err error) {
	page, pageSize = defaultPage, defaultPageSize

	if raw, present := c.GetQuery("page"); present {
		page, err = strconv.Atoi(raw)
		if err != nil {
			return 0, 0, invalidParam("page", raw, err)
		}
	}
	if raw, present := c.GetQuery("page_size"); present {
		pageSize, err = strconv.Atoi(raw)
		if err != nil {
			return 0, 0, invalidParam("page_size", raw, err)
		}
	}
	return page, pageSize, nil
}

// keyID parses the :id route parameter of /api/user/keys/:id.
func keyID(c *gin.Context) (int64, bool) {
	raw := c.Param("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		if err == nil {
			err = fmt.Errorf("key id = %d", id)
		}
		httpx.Error(c, invalidParam("id", raw, err))
		return 0, false
	}
	return id, true
}

// decodeBody parses exactly one JSON document into dst. Unknown fields and
// trailing content are rejected (40001) so a typo in a limit name fails
// loudly instead of silently dropping the field, and the body size is capped.
// The decoded value is the service's own input DTO, so the design 5.6 field
// names cannot drift between the wire and the service.
func decodeBody(c *gin.Context, dst any) error {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes)
	dec := json.NewDecoder(c.Request.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		return invalidParam("body", "", err)
	}
	// A second document (or garbage after the first) is not a valid request.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return invalidParam("body", "", fmt.Errorf("unexpected content after JSON body: %v", err))
	}
	return nil
}

// invalidParam builds the shared 40001: the client-facing message names the
// offending parameter, the raw value and parser detail stay log-only through
// WithCause (design 5.0: internal detail never reaches a client).
func invalidParam(param, raw string, cause error) error {
	msg := "参数非法：" + param
	if raw != "" {
		msg += "=" + raw
	}
	return apperr.New(apperr.CodeMissingParam).WithMessage(msg).WithCause(cause)
}
