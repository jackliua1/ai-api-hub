// orders.go: the user-side recharge endpoints (design 5.2): create with a
// multipart proof upload, list, and self-cancel. The proof is capped and
// renamed by internal/storage; the handler never trusts the client filename.
package user

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/service/order"
	"ai-api-hub/internal/storage"
)

// OrderService is the slice the order handlers call; *order.Service in
// production.
type OrderService interface {
	Create(ctx context.Context, userID int64, in order.CreateInput) (contract.Order, error)
	Cancel(ctx context.Context, userID, orderID int64) error
	List(ctx context.Context, userID int64, page, pageSize int) (contract.Page[contract.Order], error)
}

// UploadRoot is where proof images are stored; main.go sets it per deploy.
var UploadRoot = "uploads"

// ListOrders handles GET /api/user/orders.
func ListOrders(svc OrderService) gin.HandlerFunc {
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
		result, err := svc.List(c.Request.Context(), uid, page, pageSize)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

// CreateOrder handles POST /api/user/orders — multipart/form-data with
// amount (required), contact_remark (optional) and proof (optional file;
// image, ≤5MB, renamed to a random hex name).
func CreateOrder(svc OrderService) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		amount, err := strconv.ParseFloat(c.PostForm("amount"), 64)
		if err != nil {
			httpx.Error(c, apperr.New(apperr.CodeInvalidAmount).
				WithMessage("参数非法：amount").WithCause(err))
			return
		}

		in := order.CreateInput{Amount: amount, PaymentMethod: c.PostForm("payment_method")}
		if remark := c.PostForm("contact_remark"); remark != "" {
			in.ContactRemark = &remark
		}
		file, header, ferr := c.Request.FormFile("proof")
		if ferr == nil {
			defer file.Close()
			rel, serr := storage.SaveProof(UploadRoot, header.Filename, file)
			if serr != nil {
				httpx.Error(c, apperr.New(apperr.CodeMissingParam).
					WithMessage("凭证上传失败："+uploadMsg(serr)).WithCause(serr))
				return
			}
			in.ProofImageURL = &rel
		} else if !errors.Is(ferr, http.ErrMissingFile) {
			httpx.Error(c, apperr.New(apperr.CodeMissingParam).
				WithMessage("凭证上传失败：无法解析表单文件").WithCause(ferr))
			return
		}

		created, err := svc.Create(c.Request.Context(), uid, in)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, created)
	}
}

// CancelOrder handles POST /api/user/orders/:id/cancel.
func CancelOrder(svc OrderService) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		id, ok := pathInt64(c)
		if !ok {
			return
		}
		if err := svc.Cancel(c.Request.Context(), uid, id); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}

// pathInt64 parses a positive :id parameter (order-scoped sibling of keyID).
func pathInt64(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		if err == nil {
			err = errors.New("id must be positive")
		}
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：id").WithCause(err))
		return 0, false
	}
	return id, true
}

// uploadMsg flattens the storage rejection into a client-safe hint.
func uploadMsg(err error) string {
	if errors.Is(err, storage.ErrUploadRejected) {
		return "仅支持 jpg/png/webp 且不超过 5MB"
	}
	return "服务器暂无法保存文件"
}
