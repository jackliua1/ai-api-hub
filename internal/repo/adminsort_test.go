// adminsort_test.go: the admin list ORDER BY — an explicit sort expression
// orders by its column with the id tiebreaker (stable paging on ties), and an
// empty orderBy falls back to the default id ordering. The expressions here
// are the exact whitelist literals the admin handlers build.
package repo_test

import (
	"context"
	"testing"
	"time"

	"ai-api-hub/internal/repo"
)

// sortDay builds a distinct timestamp per fixture row.
func sortDay(n int) time.Time {
	return time.Date(2026, 10, n, 12, 0, 0, 0, time.UTC)
}

// idSeq maps the seeded names to the row ids in the returned order.
func idSeq(t *testing.T, seq []string, ids map[string]int64) []int64 {
	t.Helper()
	out := make([]int64, 0, len(seq))
	for _, name := range seq {
		id, ok := ids[name]
		if !ok {
			t.Fatalf("unknown fixture row %q", name)
		}
		out = append(out, id)
	}
	return out
}

// equalIDs compares the returned row order with the expectation.
func equalIDs(got, want []int64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestUserAdminSearchOrderBy covers the /users sort whitelist end to end at
// the repository level: balance, the total_spent scalar subquery,
// last_login_at and created_at, plus the id tiebreak on equal balances.
func TestUserAdminSearchOrderBy(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	users := repo.NewUserAdminRepository(pool)

	ids := map[string]int64{}
	for _, u := range []struct {
		name      string
		balance   float64
		lastLogin time.Time
		createdAt time.Time
	}{
		// last_login/created_at are deliberately out of id order so the
		// assertions cannot pass by coincidence with the id default.
		{"sort-u1", 5, sortDay(4), sortDay(2)},
		{"sort-u2", 5, sortDay(1), sortDay(4)},
		{"sort-u3", 10, sortDay(2), sortDay(1)},
		{"sort-u4", 1, sortDay(3), sortDay(3)},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO users (username, password_hash, status, balance, last_login_at, created_at)
			VALUES ($1, 'sort-placeholder', 'active', $2, $3, $4) RETURNING id`,
			u.name, u.balance, u.lastLogin, u.createdAt).Scan(&id); err != nil {
			t.Fatalf("seed %s: %v", u.name, err)
		}
		ids[u.name] = id
	}
	// Lifetime spend differs from the balance: u1 spent 2, u2 spent 4,
	// u3 spent 1, u4 never called (the subquery must COALESCE to 0).
	for _, s := range []struct {
		user string
		cost float64
	}{
		{"sort-u1", 2}, {"sort-u2", 4}, {"sort-u3", 1},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO usage_logs (request_id, user_id, model, status, cost)
			VALUES ($1, $2, 'sort-model', 'ok', $3)`,
			"sort-usage-"+s.user, ids[s.user], s.cost); err != nil {
			t.Fatalf("seed usage %s: %v", s.user, err)
		}
	}

	const totalSpent = "COALESCE((SELECT SUM(ul.cost) FROM usage_logs ul WHERE ul.user_id = u.id), 0)"
	for _, tt := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"default keeps id desc", "", []string{"sort-u4", "sort-u3", "sort-u2", "sort-u1"}},
		{"balance desc", "u.balance DESC", []string{"sort-u3", "sort-u2", "sort-u1", "sort-u4"}},
		{"balance asc breaks ties by id desc", "u.balance ASC", []string{"sort-u4", "sort-u2", "sort-u1", "sort-u3"}},
		{"total_spent desc", totalSpent + " DESC", []string{"sort-u2", "sort-u1", "sort-u3", "sort-u4"}},
		{"total_spent asc", totalSpent + " ASC", []string{"sort-u4", "sort-u3", "sort-u1", "sort-u2"}},
		{"last_login desc", "u.last_login_at DESC", []string{"sort-u1", "sort-u4", "sort-u3", "sort-u2"}},
		{"created_at asc", "u.created_at ASC", []string{"sort-u3", "sort-u1", "sort-u4", "sort-u2"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := users.Search(ctx, "", "", "", tt.orderBy, 20, 0)
			if err != nil {
				t.Fatalf("Search(%q): %v", tt.orderBy, err)
			}
			if total != len(tt.want) || len(rows) != len(tt.want) {
				t.Fatalf("rows = %d/%d total, want %d", len(rows), total, len(tt.want))
			}
			got := make([]int64, 0, len(rows))
			for _, row := range rows {
				got = append(got, row.ID)
			}
			if want := idSeq(t, tt.want, ids); !equalIDs(got, want) {
				t.Errorf("order %q = %v, want %v", tt.orderBy, got, want)
			}
		})
	}
}

// TestOrderListAdminOrderBy covers the /orders whitelist: amount and
// created_at, plus the id tiebreak on equal amounts.
func TestOrderListAdminOrderBy(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	var userID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, status)
		VALUES ('sort-buyer', 'sort-placeholder', 'active') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("seed buyer: %v", err)
	}
	orders := repo.NewOrderRepository(pool)

	ids := map[string]int64{}
	for _, o := range []struct {
		no        string
		amount    float64
		createdAt time.Time
	}{
		// created_at is out of id order on purpose.
		{"SO-1", 10, sortDay(3)},
		{"SO-2", 10, sortDay(1)},
		{"SO-3", 30, sortDay(4)},
		{"SO-4", 5, sortDay(2)},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO orders (order_no, user_id, amount, created_at)
			VALUES ($1, $2, $3, $4) RETURNING id`, o.no, userID, o.amount, o.createdAt).Scan(&id); err != nil {
			t.Fatalf("seed %s: %v", o.no, err)
		}
		ids[o.no] = id
	}

	for _, tt := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"default keeps id desc", "", []string{"SO-4", "SO-3", "SO-2", "SO-1"}},
		{"amount desc", "o.amount DESC", []string{"SO-3", "SO-2", "SO-1", "SO-4"}},
		{"amount asc breaks ties by id desc", "o.amount ASC", []string{"SO-4", "SO-2", "SO-1", "SO-3"}},
		{"created_at desc", "o.created_at DESC", []string{"SO-3", "SO-1", "SO-4", "SO-2"}},
		{"created_at asc", "o.created_at ASC", []string{"SO-2", "SO-4", "SO-1", "SO-3"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := orders.ListAdmin(ctx, "", "", tt.orderBy, 20, 0)
			if err != nil {
				t.Fatalf("ListAdmin(%q): %v", tt.orderBy, err)
			}
			if total != len(tt.want) || len(rows) != len(tt.want) {
				t.Fatalf("rows = %d/%d total, want %d", len(rows), total, len(tt.want))
			}
			got := make([]int64, 0, len(rows))
			for _, row := range rows {
				got = append(got, row.ID)
			}
			if want := idSeq(t, tt.want, ids); !equalIDs(got, want) {
				t.Errorf("order %q = %v, want %v", tt.orderBy, got, want)
			}
		})
	}
}

// TestSettlementListOrderBy covers the /settlements whitelist (cost is the
// 应扣金额 column of usage_logs).
func TestSettlementListOrderBy(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	var userID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, status)
		VALUES ('sort-debtor', 'sort-placeholder', 'active') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("seed debtor: %v", err)
	}
	settlements := repo.NewSettlementRepository(pool)

	ids := map[string]int64{}
	for _, s := range []struct {
		req       string
		cost      float64
		createdAt time.Time
	}{
		{"sort-set-1", 2.5, sortDay(1)},
		{"sort-set-2", 2.5, sortDay(3)},
		{"sort-set-3", 7, sortDay(2)},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO usage_logs (request_id, user_id, model, status, settlement, cost, created_at)
			VALUES ($1, $2, 'sort-model', 'ok', 'failed', $3, $4) RETURNING id`,
			s.req, userID, s.cost, s.createdAt).Scan(&id); err != nil {
			t.Fatalf("seed %s: %v", s.req, err)
		}
		ids[s.req] = id
	}

	for _, tt := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"default keeps id desc", "", []string{"sort-set-3", "sort-set-2", "sort-set-1"}},
		{"cost desc", "u.cost DESC", []string{"sort-set-3", "sort-set-2", "sort-set-1"}},
		{"cost asc breaks ties by id desc", "u.cost ASC", []string{"sort-set-2", "sort-set-1", "sort-set-3"}},
		{"created_at desc", "u.created_at DESC", []string{"sort-set-2", "sort-set-3", "sort-set-1"}},
		{"created_at asc", "u.created_at ASC", []string{"sort-set-1", "sort-set-3", "sort-set-2"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := settlements.List(ctx, "failed", tt.orderBy, 20, 0)
			if err != nil {
				t.Fatalf("List(%q): %v", tt.orderBy, err)
			}
			if total != len(tt.want) || len(rows) != len(tt.want) {
				t.Fatalf("rows = %d/%d total, want %d", len(rows), total, len(tt.want))
			}
			got := make([]int64, 0, len(rows))
			for _, row := range rows {
				got = append(got, row.ID)
			}
			if want := idSeq(t, tt.want, ids); !equalIDs(got, want) {
				t.Errorf("order %q = %v, want %v", tt.orderBy, got, want)
			}
		})
	}
}

// TestInviteListOrderBy covers the /invites whitelist: used_count and
// max_uses (the coordinator-corrected field names).
func TestInviteListOrderBy(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	var adminID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ('sort-inviter', 'sort-placeholder', 'admin', 'active', 'seed')
		RETURNING id`).Scan(&adminID); err != nil {
		t.Fatalf("seed inviter: %v", err)
	}
	invites := repo.NewInviteAdminRepository(pool)

	ids := map[string]int64{}
	for _, i := range []struct {
		code      string
		maxUses   int
		usedCount int
		createdAt time.Time
	}{
		{"sort-code-1", 5, 2, sortDay(1)},
		{"sort-code-2", 5, 0, sortDay(3)},
		{"sort-code-3", 1, 1, sortDay(2)},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO invites (code, max_uses, used_count, created_by, created_at)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`, i.code, i.maxUses, i.usedCount, adminID, i.createdAt).Scan(&id); err != nil {
			t.Fatalf("seed %s: %v", i.code, err)
		}
		ids[i.code] = id
	}

	for _, tt := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"default keeps id desc", "", []string{"sort-code-3", "sort-code-2", "sort-code-1"}},
		{"used_count desc", "i.used_count DESC", []string{"sort-code-1", "sort-code-3", "sort-code-2"}},
		{"max_uses asc breaks ties by id desc", "i.max_uses ASC", []string{"sort-code-3", "sort-code-2", "sort-code-1"}},
		{"max_uses desc breaks ties by id desc", "i.max_uses DESC", []string{"sort-code-2", "sort-code-1", "sort-code-3"}},
		{"created_at desc", "i.created_at DESC", []string{"sort-code-2", "sort-code-3", "sort-code-1"}},
		{"created_at asc", "i.created_at ASC", []string{"sort-code-1", "sort-code-3", "sort-code-2"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := invites.List(ctx, tt.orderBy, 20, 0)
			if err != nil {
				t.Fatalf("List(%q): %v", tt.orderBy, err)
			}
			if total != len(tt.want) || len(rows) != len(tt.want) {
				t.Fatalf("rows = %d/%d total, want %d", len(rows), total, len(tt.want))
			}
			got := make([]int64, 0, len(rows))
			for _, row := range rows {
				got = append(got, row.ID)
			}
			if want := idSeq(t, tt.want, ids); !equalIDs(got, want) {
				t.Errorf("order %q = %v, want %v", tt.orderBy, got, want)
			}
		})
	}
}

// TestAuditSearchOrderBy covers the /audit-logs whitelist (created_at only).
func TestAuditSearchOrderBy(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	var adminID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ('sort-auditor', 'sort-placeholder', 'admin', 'active', 'seed')
		RETURNING id`).Scan(&adminID); err != nil {
		t.Fatalf("seed auditor: %v", err)
	}
	audit := repo.NewAuditQueryRepository(pool)

	ids := map[string]int64{}
	for _, a := range []struct {
		action    string
		createdAt time.Time
	}{
		{"sort.audit-1", sortDay(2)},
		{"sort.audit-2", sortDay(3)},
		{"sort.audit-3", sortDay(1)},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO audit_logs (admin_id, action, created_at)
			VALUES ($1, $2, $3) RETURNING id`, adminID, a.action, a.createdAt).Scan(&id); err != nil {
			t.Fatalf("seed %s: %v", a.action, err)
		}
		ids[a.action] = id
	}

	for _, tt := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"default keeps id desc", "", []string{"sort.audit-3", "sort.audit-2", "sort.audit-1"}},
		{"created_at desc", "a.created_at DESC", []string{"sort.audit-2", "sort.audit-1", "sort.audit-3"}},
		{"created_at asc", "a.created_at ASC", []string{"sort.audit-3", "sort.audit-1", "sort.audit-2"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := audit.Search(ctx, 0, "", "", "", tt.orderBy, 20, 0)
			if err != nil {
				t.Fatalf("Search(%q): %v", tt.orderBy, err)
			}
			if total != len(tt.want) || len(rows) != len(tt.want) {
				t.Fatalf("rows = %d/%d total, want %d", len(rows), total, len(tt.want))
			}
			got := make([]int64, 0, len(rows))
			for _, row := range rows {
				got = append(got, row.ID)
			}
			if want := idSeq(t, tt.want, ids); !equalIDs(got, want) {
				t.Errorf("order %q = %v, want %v", tt.orderBy, got, want)
			}
		})
	}
}

// TestRequestSearchOrderBy covers the /requests whitelist: the derived
// total_tokens (prompt+completion), cost and latency_ms.
func TestRequestSearchOrderBy(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	var userID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, status)
		VALUES ('sort-caller', 'sort-placeholder', 'active') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("seed caller: %v", err)
	}
	requests := repo.NewRequestSearchRepository(pool)

	ids := map[string]int64{}
	for _, u := range []struct {
		req                string
		prompt, completion int
		latency            int
		cost               float64
		createdAt          time.Time
	}{
		// total_tokens: 30 / 10 / 30 / 0; created_at out of id order.
		{"sort-req-1", 10, 20, 100, 1, sortDay(3)},
		{"sort-req-2", 5, 5, 300, 3, sortDay(1)},
		{"sort-req-3", 15, 15, 200, 2, sortDay(4)},
		{"sort-req-4", 0, 0, 50, 4, sortDay(2)},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO usage_logs (request_id, user_id, model, status, prompt_tokens, completion_tokens, latency_ms, cost, created_at)
			VALUES ($1, $2, 'sort-model', 'ok', $3, $4, $5, $6, $7) RETURNING id`,
			u.req, userID, u.prompt, u.completion, u.latency, u.cost, u.createdAt).Scan(&id); err != nil {
			t.Fatalf("seed %s: %v", u.req, err)
		}
		ids[u.req] = id
	}

	for _, tt := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"default keeps id desc", "", []string{"sort-req-4", "sort-req-3", "sort-req-2", "sort-req-1"}},
		{"total_tokens desc breaks ties by id desc", "(u.prompt_tokens + u.completion_tokens) DESC",
			[]string{"sort-req-3", "sort-req-1", "sort-req-2", "sort-req-4"}},
		{"total_tokens asc breaks ties by id desc", "(u.prompt_tokens + u.completion_tokens) ASC",
			[]string{"sort-req-4", "sort-req-2", "sort-req-3", "sort-req-1"}},
		{"cost asc", "u.cost ASC", []string{"sort-req-1", "sort-req-3", "sort-req-2", "sort-req-4"}},
		{"latency desc", "u.latency_ms DESC", []string{"sort-req-2", "sort-req-3", "sort-req-1", "sort-req-4"}},
		{"created_at desc", "u.created_at DESC", []string{"sort-req-3", "sort-req-1", "sort-req-4", "sort-req-2"}},
		{"created_at asc", "u.created_at ASC", []string{"sort-req-2", "sort-req-4", "sort-req-1", "sort-req-3"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := requests.Search(ctx, repo.RequestFilter{OrderBy: tt.orderBy}, 20, 0)
			if err != nil {
				t.Fatalf("Search(%q): %v", tt.orderBy, err)
			}
			if total != len(tt.want) || len(rows) != len(tt.want) {
				t.Fatalf("rows = %d/%d total, want %d", len(rows), total, len(tt.want))
			}
			got := make([]int64, 0, len(rows))
			for _, row := range rows {
				got = append(got, row.ID)
			}
			if want := idSeq(t, tt.want, ids); !equalIDs(got, want) {
				t.Errorf("order %q = %v, want %v", tt.orderBy, got, want)
			}
		})
	}
}
