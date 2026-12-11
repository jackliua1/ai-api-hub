package repo_test

import (
	"context"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/repo"
)

func seedQueryUser(t *testing.T, pool *pgxpool.Pool, username string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO users (username, password_hash, status)
		VALUES ($1, 'test-placeholder', 'active') RETURNING id`, username).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedQueryUsage(t *testing.T, pool *pgxpool.Pool, userID int64, requestID string, keyID *int64, createdAt time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO usage_logs (user_id, request_id, api_key_id, model, status, cost, created_at)
		VALUES ($1, $2, $3, 'test-model', 'ok', 3, $4) RETURNING id`,
		userID, requestID, keyID, createdAt).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestStatsExplicitDateBounds(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	userID := seedQueryUser(t, pool, "stats-user")
	for i, timestamp := range []string{
		"2026-10-05T23:59:59.999Z", "2026-10-06T00:00:00Z",
		"2026-10-06T23:59:59.999Z", "2026-10-07T00:00:00Z",
	} {
		createdAt, err := time.Parse(time.RFC3339Nano, timestamp)
		if err != nil {
			t.Fatal(err)
		}
		seedQueryUsage(t, pool, userID, []string{"before", "start", "end", "after"}[i], nil, createdAt)
	}
	stats := repo.NewStatsRepository(pool)
	overview, err := stats.Overview(ctx, "2026-10-06")
	if err != nil {
		t.Fatal(err)
	}
	if overview.Calls != 2 || overview.Cost != 6 {
		t.Fatalf("overview = %+v; want two calls costing 6 on requested day", overview)
	}
	rows, err := stats.ByDimension(ctx, "model", "2026-10-06", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Calls != 2 || rows[0].Cost != 6 {
		t.Fatalf("model stats = %+v; want same day bounds as overview", rows)
	}
}

func TestStatsByDimensionOrdering(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	type group struct {
		userID, keyID, channelID, providerID int64
		model                                string
	}
	groups := []group{{model: "aggregate-winner"}, {model: "single-call-winner"}}
	for i := range groups {
		g := &groups[i]
		g.userID = seedQueryUser(t, pool, g.model)
		g.providerID = seedProvider(t, pool)
		g.channelID = seedChannel(t, pool, g.providerID)
		if err := pool.QueryRow(ctx, `
			INSERT INTO api_keys (user_id, name, key_prefix, key_hash)
			VALUES ($1, 'stats-key', 'sk-stats', $2) RETURNING id`, g.userID, g.model).Scan(&g.keyID); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	for i, record := range []struct {
		group, dayOffset int
		cost             float64
	}{
		{0, 0, 3}, {0, 0, 3}, {1, 0, 5},
		{0, -1, 1}, {1, 1, 100},
	} {
		g := groups[record.group]
		if _, err := pool.Exec(ctx, `
			INSERT INTO usage_logs (request_id, user_id, api_key_id, channel_id, provider_id, model, status, cost, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, 'ok', $7, $8)`,
			strconv.Itoa(i), g.userID, g.keyID, g.channelID, g.providerID, g.model, record.cost, day.AddDate(0, 0, record.dayOffset)); err != nil {
			t.Fatal(err)
		}
	}
	stats := repo.NewStatsRepository(pool)
	for _, tt := range []struct {
		dimension string
		value     func(repo.StatsRow) any
		want      any
	}{
		{"model", func(row repo.StatsRow) any { return row.Model }, &groups[0].model},
		{"user", func(row repo.StatsRow) any { return row.UserID }, &groups[0].userID},
		{"key", func(row repo.StatsRow) any { return row.APIKeyID }, &groups[0].keyID},
		{"channel", func(row repo.StatsRow) any { return row.ChannelID }, &groups[0].channelID},
		{"provider", func(row repo.StatsRow) any { return row.ProviderID }, &groups[0].providerID},
	} {
		t.Run(tt.dimension, func(t *testing.T) {
			rows, err := stats.ByDimension(ctx, tt.dimension, "2026-10-06", "")
			if err != nil {
				t.Fatal(err)
			}
			// Two calls costing 3 each must rank above one call costing 5.
			if len(rows) != 2 || rows[0].Cost != 6 || rows[0].Calls != 2 || rows[1].Cost != 5 || rows[1].Calls != 1 {
				t.Fatalf("stats = %+v; want aggregate revenue order 6, 5", rows)
			}
			if !reflect.DeepEqual(tt.value(rows[0]), tt.want) {
				t.Fatalf("first row = %+v; want the aggregate-winning group", rows[0])
			}
		})
	}
	t.Run("day", func(t *testing.T) {
		rows, err := stats.ByDimension(ctx, "day", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 3 {
			t.Fatalf("day stats = %+v; want three days", rows)
		}
		for i, want := range []struct {
			date string
			cost float64
		}{{"2026-10-05", 1}, {"2026-10-06", 11}, {"2026-10-07", 100}} {
			if rows[i].Date == nil || *rows[i].Date != want.date || rows[i].Cost != want.cost {
				t.Errorf("day row %d = %+v; want %s, cost %v in chronological order", i, rows[i], want.date, want.cost)
			}
		}
	})
}

func TestRequestSearchCountMatchesJoinedFilters(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	userID := seedQueryUser(t, pool, "alice-query")
	otherID := seedQueryUser(t, pool, "other-query")
	var keyID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO api_keys (user_id, name, key_prefix, key_hash)
		VALUES ($1, 'test', 'sk-abc', 'query-test-hash') RETURNING id`, userID).Scan(&keyID); err != nil {
		t.Fatal(err)
	}
	for _, requestID := range []string{"request-one", "request-two"} {
		seedQueryUsage(t, pool, userID, requestID, &keyID, time.Now().UTC())
	}
	seedQueryUsage(t, pool, userID, "request-no-key", nil, time.Now().UTC())
	seedQueryUsage(t, pool, otherID, "request-other", nil, time.Now().UTC())
	search := repo.NewRequestSearchRepository(pool)
	for _, tt := range []struct {
		q             string
		limit, offset int
		total, count  int
	}{
		{"alice", 20, 0, 3, 3},
		{"alice", 1, 1, 3, 1},
		{"sk-ABC", 20, 0, 2, 2},
		{"request-one", 20, 0, 1, 1},
		{"no-match", 20, 0, 0, 0},
	} {
		t.Run(tt.q, func(t *testing.T) {
			rows, total, err := search.Search(ctx, repo.RequestFilter{Q: tt.q, Range: "7d"}, tt.limit, tt.offset)
			if err != nil {
				t.Fatal(err)
			}
			if total != tt.total || len(rows) != tt.count {
				t.Fatalf("search = %d total, %d rows; want %d, %d", total, len(rows), tt.total, tt.count)
			}
		})
	}
}

func TestUserTransactionsRangeUsesLedgerDate(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	userID := seedQueryUser(t, pool, "ledger-user")
	otherID := seedQueryUser(t, pool, "other-ledger-user")
	now := time.Now().UTC()
	oldUsage := seedQueryUsage(t, pool, userID, "old-usage", nil, now.AddDate(0, 0, -60))
	newUsage := seedQueryUsage(t, pool, userID, "new-usage", nil, now)
	for _, row := range []struct {
		userID  int64
		type_   string
		usageID *int64
		date    time.Time
	}{
		{userID, "recharge", nil, now.AddDate(0, 0, -1)},
		{userID, "adjust", nil, now.AddDate(0, 0, -20)},
		{userID, "consume", &oldUsage, now.AddDate(0, 0, -1)},
		{userID, "consume", &newUsage, now.AddDate(0, 0, -60)},
		{otherID, "recharge", nil, now},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO transactions (user_id, type, usage_log_id, amount, balance_after, created_at)
			VALUES ($1, $2, $3, 1, 1, $4)`, row.userID, row.type_, row.usageID, row.date); err != nil {
			t.Fatal(err)
		}
	}
	panel := repo.NewUserPanelRepository(pool)
	for _, tt := range []struct {
		range_, type_ string
		want          int
	}{
		{"7d", "", 2}, {"30d", "", 3}, {"7d", "recharge", 1},
		{"7d", "consume", 1}, {"7d", "adjust", 0}, {"30d", "adjust", 1},
	} {
		t.Run(tt.range_+"/"+tt.type_, func(t *testing.T) {
			rows, total, err := panel.UserTransactions(ctx, userID, tt.type_, tt.range_, 20, 0)
			if err != nil {
				t.Fatal(err)
			}
			if total != tt.want || len(rows) != tt.want {
				t.Fatalf("ledger = %d total, %d rows; want %d", total, len(rows), tt.want)
			}
			for _, row := range rows {
				if _, err := time.Parse(time.RFC3339Nano, row.CreatedAt); err != nil {
					t.Errorf("invalid created_at %q: %v", row.CreatedAt, err)
				}
			}
		})
	}
}
