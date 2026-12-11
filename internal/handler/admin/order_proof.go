package admin

import (
	"context"
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/storage"
)

// OrderProofReader is the read-only order lookup, separate from the order
// approval service. *repo.OrderRepository implements it in production.
type OrderProofReader interface {
	FindByID(ctx context.Context, id, userID int64) (repo.Order, error)
}

// OrderProof handles GET /api/admin/orders/:id/proof on the JWT + admin group.
// The stored relative path is never accepted from the request or exposed as a
// filesystem URL. Errors keep the business envelope; success is image bytes.
func OrderProof(orders OrderProofReader, uploadRoot string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; sandbox")
		c.Header("Vary", "Authorization")

		id, ok := pathID(c)
		if !ok {
			return
		}
		order, err := orders.FindByID(c.Request.Context(), id, 0)
		if errors.Is(err, repo.ErrOrderNotFound) {
			httpx.Error(c, apperr.New(apperr.CodeNotFound).WithCause(err))
			return
		}
		if err != nil {
			httpx.Error(c, internal(err))
			return
		}
		if order.ProofImageURL == nil || *order.ProofImageURL == "" {
			httpx.Error(c, apperr.New(apperr.CodeNotFound))
			return
		}

		data, contentType, err := storage.ReadProof(uploadRoot, *order.ProofImageURL)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, storage.ErrInvalidProof) {
				httpx.Error(c, apperr.New(apperr.CodeNotFound).WithCause(err))
			} else {
				httpx.Error(c, internal(err))
			}
			return
		}
		filename := "order-" + strconv.FormatInt(id, 10) + "-proof" + strings.ToLower(filepath.Ext(*order.ProofImageURL))
		c.Header("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": filename}))
		c.Header("Content-Length", strconv.Itoa(len(data)))
		c.Data(http.StatusOK, contentType, data)
	}
}
