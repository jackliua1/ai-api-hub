package user_test

// Order handler tests: thin delegation with the claims middleware stub, like
// keys_test.go — multipart parsing is the interesting part.

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	handleruser "ai-api-hub/internal/handler/user"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/service/auth"
	"ai-api-hub/internal/service/order"
)

type stubOrders struct {
	createIn order.CreateInput
	createID int64
	err      error
	cancels  []int64
	listUID  int64
}

func (s *stubOrders) Create(_ context.Context, userID int64, in order.CreateInput) (contract.Order, error) {
	s.createIn = in
	s.createID = userID
	return contract.Order{ID: 7, OrderNo: "202610161200000001", Amount: in.Amount, Status: "pending", CreatedAt: time.Now().UTC()}, s.err
}

func (s *stubOrders) Cancel(_ context.Context, _ int64, orderID int64) error {
	s.cancels = append(s.cancels, orderID)
	return s.err
}

func (s *stubOrders) List(_ context.Context, userID int64, _, _ int) (contract.Page[contract.Order], error) {
	s.listUID = userID
	return contract.Page[contract.Order]{Items: []contract.Order{}, Total: 0, Page: 1, PageSize: 20}, nil
}

func ordersRouter(t *testing.T, svc *stubOrders) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	handleruser.UploadRoot = t.TempDir() // never write test proofs into the repo
	r := gin.New()
	claims := func(c *gin.Context) {
		c.Set(middleware.ClaimsContextKey, auth.Claims{UID: 7, JTI: "jti"})
		c.Next()
	}
	r.GET("/api/user/orders", claims, handleruser.ListOrders(svc))
	r.POST("/api/user/orders", claims, handleruser.CreateOrder(svc))
	r.POST("/api/user/orders/:id/cancel", claims, handleruser.CancelOrder(svc))
	return r
}

func TestCreateOrderMultipart(t *testing.T) {
	svc := &stubOrders{}
	r := ordersRouter(t, svc)

	body := &strings.Builder{}
	writer := multipart.NewWriter(body)
	_ = writer.WriteField("amount", "66.5")
	_ = writer.WriteField("contact_remark", "尾号 8888")
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.White)
	var proof bytes.Buffer
	if err := png.Encode(&proof, img); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("proof", "proof.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(proof.Bytes()); err != nil {
		t.Fatal(err)
	}
	writer.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/user/orders", strings.NewReader(body.String()))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	if svc.createID != 7 || svc.createIn.Amount != 66.5 || svc.createIn.ContactRemark == nil {
		t.Errorf("stub saw uid=%d in=%+v", svc.createID, svc.createIn)
	}
	var env struct {
		Data contract.Order `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Data.OrderNo != "202610161200000001" {
		t.Errorf("returned order = %+v", env.Data)
	}
}

func TestCreateOrderAllowsMissingProof(t *testing.T) {
	svc := &stubOrders{}
	r := ordersRouter(t, svc)
	body := &strings.Builder{}
	writer := multipart.NewWriter(body)
	if err := writer.WriteField("amount", "15"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/user/orders", strings.NewReader(body.String()))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || svc.createIn.ProofImageURL != nil {
		t.Fatalf("missing proof status=%d proof=%v body=%s", w.Code, svc.createIn.ProofImageURL, w.Body.String())
	}
}

func TestCreateOrderRejectsMalformedMultipart(t *testing.T) {
	svc := &stubOrders{}
	r := ordersRouter(t, svc)
	req := httptest.NewRequest(http.MethodPost, "/api/user/orders", strings.NewReader("malformed multipart body"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=missing-end")
	req.PostForm = url.Values{"amount": {"15"}}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code == http.StatusOK || svc.createID != 0 {
		t.Fatalf("malformed multipart accepted: status=%d created_uid=%d body=%s", w.Code, svc.createID, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "无法解析表单文件") {
		t.Fatalf("response did not distinguish parse failure: %s", w.Body.String())
	}
}

func TestCreateOrderRejectsBadAmount(t *testing.T) {
	svc := &stubOrders{}
	r := ordersRouter(t, svc)

	body := &strings.Builder{}
	writer := multipart.NewWriter(body)
	_ = writer.WriteField("amount", "abc")
	writer.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/user/orders", strings.NewReader(body.String()))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("non-numeric amount = %d, want 400", w.Code)
	}
}

func TestCancelOrderDelegates(t *testing.T) {
	svc := &stubOrders{}
	r := ordersRouter(t, svc)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/user/orders/42/cancel", nil))
	if w.Code != http.StatusOK || len(svc.cancels) != 1 || svc.cancels[0] != 42 {
		t.Errorf("cancel = %d %v", w.Code, svc.cancels)
	}

	// A service conflict maps through the shared envelope untouched.
	svc.err = apperr.New(apperr.CodeOrderProcessed)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/user/orders/42/cancel", nil))
	if w.Code != http.StatusConflict {
		t.Errorf("conflict = %d, want 409", w.Code)
	}
}

func TestListOrdersDefaultPaging(t *testing.T) {
	svc := &stubOrders{}
	r := ordersRouter(t, svc)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/user/orders", nil))
	if w.Code != http.StatusOK || svc.listUID != 7 {
		t.Errorf("list = %d uid=%d", w.Code, svc.listUID)
	}
}
