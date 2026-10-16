package billing_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/testdb"
)

// testPool gives this package its own isolated schema; call it at most once
// per test (every call wipes the schema) and pass the pool down to helpers.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Pool(t, "billing_test")
}

// seedProvider inserts one active provider and returns its id.
func seedProvider(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO providers (code, name, adapter)
		VALUES ($1, $2, 'openaicompat')
		RETURNING id`, "probe-"+randSuffix(t), "Probe Provider").Scan(&id); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	return id
}

// seedChannel inserts one enabled channel under providerID and returns its id.
func seedChannel(t *testing.T, pool *pgxpool.Pool, providerID int64) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO channels (name, provider_id, base_url, api_key_encrypted)
		VALUES ($1, $2, 'https://upstream.example/v1', 'sealed')
		RETURNING id`, "probe-channel-"+randSuffix(t), providerID).Scan(&id); err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	return id
}

// randSuffix keeps seeded codes/names unique across tests in the same run.
func randSuffix(t *testing.T) string {
	t.Helper()
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}
