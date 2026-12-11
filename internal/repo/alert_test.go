// alert_test.go: the admin alerts list (design 5.3/4.13) — status default
// open, level/q filters, the sort whitelist (created_at/resolved_at/level,
// id tiebreaker) and the page window. Fixtures insert straight into the
// alerts table: the scheduler's UpsertOpen path has its own coverage.
package repo_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/repo"
)

// alertDay builds a distinct timestamp per fixture row.
func alertDay(n int) time.Time {
	return time.Date(2026, 10, n, 12, 0, 0, 0, time.UTC)
}

// seedAlert inserts one alerts row with the given created_at and (for
// resolved rows) resolved_at/last_seen_at, returning its id.
func seedAlert(t *testing.T, pool *pgxpool.Pool, name string, row alertFixture) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO alerts (level, source_type, source_id, message, status, last_seen_at, created_at, resolved_at)
		VALUES ($1, 'channel', $2, $3, $4, $5, $6, $7) RETURNING id`,
		row.level, row.sourceID, name, row.status, row.lastSeen, row.created, row.resolvedAt).Scan(&id); err != nil {
		t.Fatalf("seed alert %s: %v", name, err)
	}
	return id
}

type alertFixture struct {
	level      string
	sourceID   *int64
	status     string
	lastSeen   time.Time
	created    time.Time
	resolvedAt *time.Time
}

func alertSourceID(v int64) *int64 { return &v }

// TestAlertListFiltersAndPaging covers the status/level/q filter set and the
// LIMIT/OFFSET window in one schema (testdb.Pool is once-per-test): the
// fixture mixes open and resolved rows across levels and messages.
func TestAlertListFiltersAndPaging(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	alerts := repo.NewAlertRepository(pool)

	fixtures := []struct {
		name string
		row  alertFixture
	}{
		{"open-critical-ch1", alertFixture{level: "critical", sourceID: alertSourceID(1), status: "open",
			lastSeen: alertDay(5), created: alertDay(2)}},
		{"open-warning-ch2", alertFixture{level: "warning", sourceID: alertSourceID(2), status: "open",
			lastSeen: alertDay(6), created: alertDay(3)}},
		{"open-info-system", alertFixture{level: "info", sourceID: alertSourceID(3), status: "open",
			lastSeen: alertDay(7), created: alertDay(4)}},
		{"resolved-warning-ch4", alertFixture{level: "warning", sourceID: alertSourceID(4), status: "resolved",
			lastSeen: alertDay(8), created: alertDay(1), resolvedAt: alertTime(alertDay(9))}},
		{"resolved-critical-ch5", alertFixture{level: "critical", sourceID: alertSourceID(5), status: "resolved",
			lastSeen: alertDay(9), created: alertDay(5), resolvedAt: alertTime(alertDay(10))}},
	}
	ids := map[string]int64{}
	for _, f := range fixtures {
		ids[f.name] = seedAlert(t, pool, f.name, f.row)
	}

	for _, tt := range []struct {
		name         string
		filter       repo.AlertFilter
		limit, off   int
		wantTotal    int
		wantMessages []string
	}{
		{"empty status defaults to open", repo.AlertFilter{}, 20, 0, 3,
			[]string{"open-info-system", "open-warning-ch2", "open-critical-ch1"}},
		{"status open explicit", repo.AlertFilter{Status: "open"}, 20, 0, 3,
			[]string{"open-info-system", "open-warning-ch2", "open-critical-ch1"}},
		{"status resolved", repo.AlertFilter{Status: "resolved"}, 20, 0, 2,
			[]string{"resolved-critical-ch5", "resolved-warning-ch4"}},
		{"status all", repo.AlertFilter{Status: "all"}, 20, 0, 5,
			[]string{"resolved-critical-ch5", "resolved-warning-ch4", "open-info-system", "open-warning-ch2", "open-critical-ch1"}},
		{"level filter over all", repo.AlertFilter{Status: "all", Level: "warning"}, 20, 0, 2,
			[]string{"resolved-warning-ch4", "open-warning-ch2"}},
		{"q fuzzy on message", repo.AlertFilter{Status: "all", Q: "critical"}, 20, 0, 2,
			[]string{"resolved-critical-ch5", "open-critical-ch1"}},
		{"q no match", repo.AlertFilter{Status: "all", Q: "nothing"}, 20, 0, 0,
			[]string{}},
		{"page window", repo.AlertFilter{Status: "all"}, 2, 0, 5,
			[]string{"resolved-critical-ch5", "resolved-warning-ch4"}},
		{"page window offset", repo.AlertFilter{Status: "all"}, 2, 3, 5,
			[]string{"open-warning-ch2", "open-critical-ch1"}},
		{"beyond the end is empty but total holds", repo.AlertFilter{Status: "all"}, 20, 5, 5,
			[]string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := alerts.List(ctx, tt.filter, tt.limit, tt.off)
			if err != nil {
				t.Fatalf("List(%+v): %v", tt.filter, err)
			}
			if total != tt.wantTotal {
				t.Fatalf("total = %d, want %d", total, tt.wantTotal)
			}
			if len(rows) != len(tt.wantMessages) {
				t.Fatalf("rows = %d, want %d", len(rows), len(tt.wantMessages))
			}
			for i, row := range rows {
				if row.Message != tt.wantMessages[i] {
					t.Errorf("row %d = %q, want %q", i, row.Message, tt.wantMessages[i])
				}
			}
		})
	}
}

// alertTime wraps a timestamp for the nullable resolved_at fixture column
// (local twin of apikey_test.go's ptrTime, kept so the file reads standalone).
func alertTime(t time.Time) *time.Time { return &t }

// TestAlertListRowShape pins the serialized row against design 4.13: the
// dedup pair 首次 created_at / 最近 last_seen_at both round-trip, resolved_at
// is null exactly while status is open, and source_id stays nullable.
func TestAlertListRowShape(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	alerts := repo.NewAlertRepository(pool)

	openID := seedAlert(t, pool, "shape-open", alertFixture{
		level: "warning", sourceID: alertSourceID(11), status: "open",
		lastSeen: alertDay(5), created: alertDay(2)})
	resolvedID := seedAlert(t, pool, "shape-resolved", alertFixture{
		level: "critical", status: "resolved",
		lastSeen: alertDay(6), created: alertDay(1), resolvedAt: alertTime(alertDay(9))})
	if _, err := pool.Exec(ctx, `
		INSERT INTO alerts (level, source_type, message, status, last_seen_at, created_at)
		VALUES ('info', 'system', 'shape-nosource', 'open', $1, $2)`, alertDay(7), alertDay(3)); err != nil {
		t.Fatalf("seed no-source alert: %v", err)
	}

	rows, total, err := alerts.List(ctx, repo.AlertFilter{Status: "all"}, 20, 0)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if total != 3 || len(rows) != 3 {
		t.Fatalf("rows = %d/%d, want 3/3", len(rows), total)
	}
	byID := map[int64]repo.AlertRow{}
	for _, row := range rows {
		byID[row.ID] = row
	}

	open := byID[openID]
	if open.Status != "open" || open.Level != "warning" || open.SourceType != "channel" {
		t.Errorf("open row = %+v, want channel/warning/open", open)
	}
	if open.ResolvedAt != nil {
		t.Errorf("open resolved_at = %v, want nil", open.ResolvedAt)
	}
	if !open.CreatedAt.Equal(alertDay(2)) || !open.LastSeenAt.Equal(alertDay(5)) {
		t.Errorf("open timestamps = %v/%v, want %v/%v", open.CreatedAt, open.LastSeenAt, alertDay(2), alertDay(5))
	}
	if open.SourceID == nil || *open.SourceID != 11 {
		t.Errorf("open source_id = %v, want 11", open.SourceID)
	}

	resolved := byID[resolvedID]
	if resolved.ResolvedAt == nil || !resolved.ResolvedAt.Equal(alertDay(9)) {
		t.Errorf("resolved resolved_at = %v, want %v", resolved.ResolvedAt, alertDay(9))
	}
	if resolved.SourceID != nil {
		t.Errorf("resolved source_id = %v, want nil", resolved.SourceID)
	}

	for _, row := range rows {
		if row.Message == "" {
			t.Errorf("row %d has empty message", row.ID)
		}
	}
}

// TestAlertListOrderBy covers the /alerts sort whitelist: created_at,
// resolved_at and the severity CASE for level, each with the id tiebreaker on
// equal values.
func TestAlertListOrderBy(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	alerts := repo.NewAlertRepository(pool)

	ids := map[string]int64{}
	for _, a := range []struct {
		name       string
		level      string
		created    time.Time
		resolvedAt *time.Time
	}{
		// created_at deliberately out of id order; two rows share resolved_at
		// to exercise the tiebreaker, one stays open (NULL resolved_at).
		{"sort-a1", "info", alertDay(3), alertTime(alertDay(8))},
		{"sort-a2", "warning", alertDay(1), alertTime(alertDay(8))},
		{"sort-a3", "critical", alertDay(4), nil},
		{"sort-a4", "warning", alertDay(2), alertTime(alertDay(9))},
	} {
		ids[a.name] = seedAlert(t, pool, a.name, alertFixture{
			level: a.level, sourceID: alertSourceID(1), status: "resolved",
			lastSeen: a.created, created: a.created, resolvedAt: a.resolvedAt})
	}
	// The open row must keep status open for the resolved_at ordering to see
	// a NULL among the values.
	if _, err := pool.Exec(ctx, `UPDATE alerts SET status = 'open' WHERE message = 'sort-a3'`); err != nil {
		t.Fatalf("reopen sort-a3: %v", err)
	}

	// alertLevel is the exact severity CASE the admin handler whitelists.
	const alertLevel = "CASE a.level WHEN 'info' THEN 1 WHEN 'warning' THEN 2 WHEN 'critical' THEN 3 END"
	for _, tt := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"default keeps id desc", "", []string{"sort-a4", "sort-a3", "sort-a2", "sort-a1"}},
		{"created_at desc", "a.created_at DESC", []string{"sort-a3", "sort-a1", "sort-a4", "sort-a2"}},
		{"created_at asc", "a.created_at ASC", []string{"sort-a2", "sort-a4", "sort-a1", "sort-a3"}},
		// Severity, not alphabetical: asc = info → warning (ties by id desc)
		// → critical; desc is the mirror image with the same tiebreak.
		{"level asc", alertLevel + " ASC", []string{"sort-a1", "sort-a4", "sort-a2", "sort-a3"}},
		{"level desc breaks ties by id desc", alertLevel + " DESC", []string{"sort-a3", "sort-a4", "sort-a2", "sort-a1"}},
		// resolved_at: Postgres defaults put NULLs first on DESC (the open
		// row leads) and last on ASC; equal timestamps break ties by id desc.
		{"resolved_at desc", "a.resolved_at DESC", []string{"sort-a3", "sort-a4", "sort-a2", "sort-a1"}},
		{"resolved_at asc", "a.resolved_at ASC", []string{"sort-a2", "sort-a1", "sort-a4", "sort-a3"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := alerts.List(ctx, repo.AlertFilter{Status: "all", OrderBy: tt.orderBy}, 20, 0)
			if err != nil {
				t.Fatalf("List(%q): %v", tt.orderBy, err)
			}
			if total != len(tt.want) || len(rows) != len(tt.want) {
				t.Fatalf("rows = %d/%d total, want %d", len(rows), total, len(tt.want))
			}
			for i, row := range rows {
				if want := ids[tt.want[i]]; row.ID != want {
					t.Errorf("row %d id = %d, want %d (%s)", i, row.ID, want, tt.want[i])
				}
			}
		})
	}
}

// TestAlertListRejectsUnknownStatus pins the defensive branch: only the
// handler-validated status domain reaches the repository, anything else is an
// error instead of silently becoming "no filter".
func TestAlertListRejectsUnknownStatus(t *testing.T) {
	pool := testPool(t)
	alerts := repo.NewAlertRepository(pool)
	if _, _, err := alerts.List(context.Background(), repo.AlertFilter{Status: "paused"}, 20, 0); err == nil {
		t.Fatal("List(status=paused) = nil error, want rejection")
	}
}

// TestAlertResolve covers POST /alerts/:id/resolve's repository contract
// (design 4.13 手动 resolve): an open row flips with resolved_at stamped, the
// repeat call is an idempotent no-op that never rewrites resolved_at, and an
// unknown id is ErrNotFound so the handler can answer 404.
func TestAlertResolve(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	alerts := repo.NewAlertRepository(pool)

	openID := seedAlert(t, pool, "resolve-open", alertFixture{
		level: "warning", sourceID: alertSourceID(21), status: "open",
		lastSeen: alertDay(5), created: alertDay(2)})
	resolvedID := seedAlert(t, pool, "resolve-done", alertFixture{
		level: "critical", status: "resolved",
		lastSeen: alertDay(6), created: alertDay(1), resolvedAt: alertTime(alertDay(9))})

	// Flip the open row.
	resolved, err := alerts.Resolve(ctx, openID)
	if err != nil || !resolved {
		t.Fatalf("Resolve(open) = (%v, %v), want (true, nil)", resolved, err)
	}
	var status string
	var resolvedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT status, resolved_at FROM alerts WHERE id = $1`, openID).
		Scan(&status, &resolvedAt); err != nil {
		t.Fatalf("reload alert: %v", err)
	}
	if status != "resolved" || resolvedAt == nil {
		t.Fatalf("resolved row = %s/%v, want resolved with a stamped resolved_at", status, resolvedAt)
	}
	firstStamp := *resolvedAt

	// The idempotent repeat: success without touching resolved_at again.
	resolved, err = alerts.Resolve(ctx, openID)
	if err != nil || resolved {
		t.Fatalf("repeat Resolve = (%v, %v), want (false, nil)", resolved, err)
	}
	if err := pool.QueryRow(ctx, `SELECT resolved_at FROM alerts WHERE id = $1`, openID).
		Scan(&resolvedAt); err != nil {
		t.Fatalf("reload alert: %v", err)
	}
	if resolvedAt == nil || !resolvedAt.Equal(firstStamp) {
		t.Errorf("repeat resolve rewrote resolved_at: %v → %v", firstStamp, resolvedAt)
	}

	// An already-resolved row also answers the no-op branch, never ErrNotFound.
	resolved, err = alerts.Resolve(ctx, resolvedID)
	if err != nil || resolved {
		t.Errorf("Resolve(already resolved) = (%v, %v), want (false, nil)", resolved, err)
	}

	// Unknown id → the package's not-found sentinel.
	if _, err := alerts.Resolve(ctx, 424242); !errors.Is(err, repo.ErrNotFound) {
		t.Errorf("Resolve(unknown) = %v, want ErrNotFound", err)
	}
}
