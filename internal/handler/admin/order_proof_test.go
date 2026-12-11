package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/router"
	"ai-api-hub/internal/service/auth"
	"ai-api-hub/internal/storage"
)

type proofOrders struct {
	find func(context.Context, int64, int64) (repo.Order, error)
}

func (s proofOrders) FindByID(ctx context.Context, id, userID int64) (repo.Order, error) {
	return s.find(ctx, id, userID)
}

func newProofEngine(t *testing.T, orders proofOrders, root string) (*gin.Engine, *auth.TokenService, string, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	sessions := auth.NewRedisSessionStore(redisFor(t, miniredisFor(t)))
	tokens, err := auth.NewTokenService("order-proof-test-signing-key", sessions, 0)
	if err != nil {
		t.Fatal(err)
	}
	adminToken, _, _, err := tokens.Login(context.Background(), 1, repo.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	userToken, _, _, err := tokens.Login(context.Background(), 2, repo.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	engine := router.New(router.Deps{
		Tokens: tokens, Sessions: sessions, OrderProofs: orders, UploadRoot: root,
	})
	return engine, tokens, adminToken, userToken
}

func proofCall(engine *gin.Engine, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func assertProofError(t *testing.T, w *httptest.ResponseRecorder, status, code int) {
	t.Helper()
	var env struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("not a business error envelope: %v (%s)", err, w.Body.String())
	}
	if w.Code != status || env.Code != code || string(env.Data) != "null" {
		t.Fatalf("response = %d %s; want HTTP %d, code %d, data null", w.Code, w.Body.String(), status, code)
	}
	if code == apperr.CodeInternal && env.Message != apperr.MessageInternal {
		t.Fatalf("internal error exposed details: %s", w.Body.String())
	}
}

func TestOrderProofRequiresLiveAdminJWT(t *testing.T) {
	calls := 0
	orders := proofOrders{find: func(context.Context, int64, int64) (repo.Order, error) {
		calls++
		return repo.Order{}, repo.ErrOrderNotFound
	}}
	engine, tokens, adminToken, userToken := newProofEngine(t, orders, t.TempDir())
	revoked, jti, _, err := tokens.Login(context.Background(), 3, repo.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := tokens.Logout(context.Background(), jti); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, token, path string
		status, code      int
	}{
		{"missing", "", "/api/admin/orders/42/proof", 401, apperr.CodeUnauthorized},
		{"query token", "", "/api/admin/orders/42/proof?token=" + adminToken, 401, apperr.CodeUnauthorized},
		{"API key", "sk-cannot-read-proofs", "/api/admin/orders/42/proof", 401, apperr.CodeUnauthorized},
		{"tampered", adminToken + "x", "/api/admin/orders/42/proof", 401, apperr.CodeUnauthorized},
		{"revoked", revoked, "/api/admin/orders/42/proof", 401, apperr.CodeUnauthorized},
		{"user", userToken, "/api/admin/orders/42/proof", 403, apperr.CodeNotAdmin},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertProofError(t, proofCall(engine, tt.path, tt.token), tt.status, tt.code)
		})
	}
	if calls != 0 {
		t.Fatalf("order repository called %d times before authentication", calls)
	}
}

func TestOrderProofServesStoredImageWithHeaders(t *testing.T) {
	root := t.TempDir()
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	rel, err := storage.SaveProof(root, "receipt.png", bytes.NewReader(imageData.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	orders := proofOrders{find: func(_ context.Context, id, userID int64) (repo.Order, error) {
		if id != 42 || userID != 0 {
			t.Fatalf("lookup = id %d user %d; want order 42, unscoped admin lookup", id, userID)
		}
		return repo.Order{ID: id, ProofImageURL: &rel}, nil
	}}
	engine, _, token, _ := newProofEngine(t, orders, root)
	w := proofCall(engine, "/api/admin/orders/42/proof?path=../private.png", token)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), imageData.Bytes()) {
		t.Fatalf("response = %d, %d bytes; want stored PNG", w.Code, w.Body.Len())
	}
	for name, want := range map[string]string{
		"Content-Type":           "image/png",
		"Content-Length":         strconv.Itoa(imageData.Len()),
		"Cache-Control":          "private, no-store",
		"X-Content-Type-Options": "nosniff",
		"Vary":                   "Authorization",
	} {
		if got := w.Header().Get(name); got != want {
			t.Errorf("%s = %q; want %q", name, got, want)
		}
	}
	disposition, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
	if err != nil || disposition != "inline" || params["filename"] != "order-42-proof.png" {
		t.Errorf("Content-Disposition = %q (%v)", w.Header().Get("Content-Disposition"), err)
	}
	if w.Header().Get("X-Request-Id") == "" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Error("missing request correlation or content security headers")
	}
	for _, path := range []string{"/uploads/" + rel, "/" + rel} {
		if got := proofCall(engine, path, token); got.Code != http.StatusNotFound {
			t.Errorf("%s returned %d; upload directories must not be mounted", path, got.Code)
		}
	}
}

func TestOrderProofErrorEnvelope(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "proofs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "proofs", "html.png"), []byte("<!DOCTYPE html><script>alert(1)</script>"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, path, rel string
		nilProof        bool
		err             error
		status, code    int
	}{
		{name: "missing order", path: "42", err: repo.ErrOrderNotFound, status: 404, code: apperr.CodeNotFound},
		{name: "repository error", path: "42", err: errors.New("database private details"), status: 500, code: apperr.CodeInternal},
		{name: "no proof", path: "42", nilProof: true, status: 404, code: apperr.CodeNotFound},
		{name: "empty path", path: "42", status: 404, code: apperr.CodeNotFound},
		{name: "missing file", path: "42", rel: "proofs/missing.png", status: 404, code: apperr.CodeNotFound},
		{name: "traversal", path: "42", rel: "proofs/../../private.png", status: 404, code: apperr.CodeNotFound},
		{name: "HTML", path: "42", rel: "proofs/html.png", status: 404, code: apperr.CodeNotFound},
		{name: "SVG", path: "42", rel: "proofs/receipt.svg", status: 404, code: apperr.CodeNotFound},
		{name: "invalid ID", path: "abc", status: 400, code: apperr.CodeMissingParam},
		{name: "zero ID", path: "0", status: 400, code: apperr.CodeMissingParam},
		{name: "negative ID", path: "-1", status: 400, code: apperr.CodeMissingParam},
		{name: "overflow ID", path: "9223372036854775808", status: 400, code: apperr.CodeMissingParam},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			orders := proofOrders{find: func(context.Context, int64, int64) (repo.Order, error) {
				calls++
				row := repo.Order{ID: 42}
				if !tt.nilProof {
					row.ProofImageURL = &tt.rel
				}
				return row, tt.err
			}}
			engine, _, token, _ := newProofEngine(t, orders, root)
			w := proofCall(engine, "/api/admin/orders/"+tt.path+"/proof", token)
			assertProofError(t, w, tt.status, tt.code)
			if tt.status == http.StatusBadRequest && calls != 0 {
				t.Error("invalid order ID reached repository")
			}
			if strings.Contains(w.Body.String(), root) || strings.Contains(w.Body.String(), "private details") {
				t.Error("error response exposed internal details")
			}
		})
	}
}
