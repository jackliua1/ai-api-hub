package user_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/contract"
	handleruser "ai-api-hub/internal/handler/user"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/auth"
)

type profileServiceFake struct{}

func (profileServiceFake) Profile(context.Context, int64) (repo.User, error) {
	return repo.User{ID: 7, Username: "alice", Role: "user", Status: "active", Balance: 12, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, nil
}

type profileEnricherFake struct{ called bool }

func (f *profileEnricherFake) Enrich(_ context.Context, userID int64, balance float64) contract.ProfileIndicators {
	f.called = userID == 7 && balance == 12
	low, frozen, arrears, available := true, 0.25, false, 400000.0
	return contract.ProfileIndicators{LowBalance: &low, Frozen: &frozen, Arrears: &arrears, AvailableTokens: &available}
}

func TestProfileAppliesOptionalEnrichment(t *testing.T) {
	gin.SetMode(gin.TestMode)
	enricher := &profileEnricherFake{}
	r := gin.New()
	r.GET("/api/user/profile", func(c *gin.Context) {
		c.Set(middleware.ClaimsContextKey, auth.Claims{UID: 7})
		c.Next()
	}, handleruser.Profile(profileServiceFake{}, enricher))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/user/profile", nil))
	if w.Code != http.StatusOK || !enricher.called {
		t.Fatalf("status=%d enricher_called=%v body=%s", w.Code, enricher.called, w.Body.String())
	}
	var body struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"low_balance": "true", "available_tokens": "400000", "frozen": "0.25", "arrears": "false",
	} {
		if string(body.Data[key]) != want {
			t.Errorf("%s=%s want %s", key, body.Data[key], want)
		}
	}
}
