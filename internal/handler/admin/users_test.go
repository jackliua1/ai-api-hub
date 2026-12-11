package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/repo"
)

type transactionPanel struct {
	rows []repo.UserTransactionsRow
}

func (transactionPanel) UserUsage(context.Context, int64, string, string) ([]repo.StatsRow, error) {
	return nil, nil
}

func (transactionPanel) UserRequests(context.Context, int64, int64, string, string, string, int, int) ([]repo.UserRequestRow, int, error) {
	return nil, 0, nil
}

func (s transactionPanel) UserTransactions(_ context.Context, _ int64, _, _ string, _, _ int) ([]repo.UserTransactionsRow, int, error) {
	return s.rows, len(s.rows), nil
}

func TestAdminTransactionsCreatedAt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const timestamp = "2026-10-06T12:34:56.123Z"
	for _, tt := range []struct {
		name, createdAt string
		status, code    int
	}{
		{"timestamp", timestamp, http.StatusOK, apperr.CodeOK},
		{"invalid timestamp", "invalid", http.StatusInternalServerError, apperr.CodeInternal},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := gin.New()
			r.GET("/users/:id/transactions", getUserTransactions(transactionPanel{rows: []repo.UserTransactionsRow{
				{ID: 9, Type: "adjust", Amount: 10, BalanceAfter: 10, CreatedAt: tt.createdAt},
			}}))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/users/42/transactions", nil))
			var env struct {
				Code int                                 `json:"code"`
				Data contract.Page[contract.Transaction] `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			if w.Code != tt.status || env.Code != tt.code {
				t.Fatalf("response = %d %s; want HTTP %d, code %d", w.Code, w.Body.String(), tt.status, tt.code)
			}
			if tt.status == http.StatusOK {
				want, err := time.Parse(time.RFC3339Nano, timestamp)
				if err != nil {
					t.Fatal(err)
				}
				if len(env.Data.Items) != 1 || !env.Data.Items[0].CreatedAt.Equal(want) {
					t.Fatalf("transactions = %+v; want created_at %s", env.Data.Items, timestamp)
				}
			}
		})
	}
}
