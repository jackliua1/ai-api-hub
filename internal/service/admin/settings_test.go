package admin_test

// Settings/invites/announcements tests (plan Task 7): the validation surface,
// the cached reader, and the register_mode/arrears wiring end to end.

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/testdb"

	"ai-api-hub/internal/apperr"
	adminhandler "ai-api-hub/internal/handler/admin"
	"ai-api-hub/internal/repo"
	adminsvc "ai-api-hub/internal/service/admin"
	"ai-api-hub/internal/service/auth"
)

type opsFixture struct {
	pool     *pgxpool.Pool
	settings *adminsvc.SettingsService
	reader   *adminsvc.Reader
	invites  *adminhandler.InvitesService
	annc     *adminhandler.AnnouncementsService
	authSvc  *auth.Service
	adminID  int64
}

func newOpsFixture(t *testing.T) opsFixture {
	t.Helper()
	pool := testdbPool(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	audit := &auditRecorder{}
	settings := adminsvc.NewSettings(repo.NewSettingRepository(pool), audit, rdb)
	reader := adminsvc.NewReader(repo.NewSettingRepository(pool), rdb)
	invites := adminhandler.NewInvites(repo.NewInviteAdminRepository(pool), pool)
	annc := adminhandler.NewAnnouncements(repo.NewAnnouncementRepository(pool))
	authSvc := auth.New(repo.NewUserRepository(pool), newFakeFailures(), reader.RegisterMode, nil)

	var adminID int64
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ($1, 'argon2id-placeholder', 'admin', 'active', 'seed') RETURNING id`,
		"opsadmin-"+suffix).Scan(&adminID); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	return opsFixture{
		settings: settings, reader: reader, invites: invites, annc: annc,
		authSvc: authSvc, adminID: adminID, pool: pool,
	}
}

func TestSettingsValidationAndAudit(t *testing.T) {
	f := newOpsFixture(t)
	ctx := context.Background()

	// Unknown key rejected.
	if _, err := f.settings.Put(ctx, f.adminID, map[string]string{"bogus": "1"}); !apperr.HasCode(err, apperr.CodeMissingParam) {
		t.Errorf("unknown key err = %v, want 40001", err)
	}
	// Bad register_mode rejected.
	if _, err := f.settings.Put(ctx, f.adminID, map[string]string{"register_mode": "sometimes"}); !apperr.HasCode(err, apperr.CodeMissingParam) {
		t.Errorf("bad register_mode err = %v, want 40001", err)
	}
	// Valid change lands and the reader sees it.
	if _, err := f.settings.Put(ctx, f.adminID, map[string]string{"register_mode": "invite_only"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	mode, err := f.reader.RegisterMode(ctx)
	if err != nil {
		t.Fatalf("RegisterMode: %v", err)
	}
	if mode != auth.RegisterModeInviteOnly {
		t.Errorf("mode = %q, want invite_only", mode)
	}
	// Arrears switch flips off.
	if _, err := f.settings.Put(ctx, f.adminID, map[string]string{"arrears_block": "off"}); err != nil {
		t.Fatalf("Put arrears: %v", err)
	}
	if f.reader.ArrearsBlock(ctx) {
		t.Error("arrears_block=off not honored by the reader")
	}
}

func TestRegisterModeInviteOnlyEndToEnd(t *testing.T) {
	f := newOpsFixture(t)
	ctx := context.Background()

	if _, err := f.settings.Put(ctx, f.adminID, map[string]string{"register_mode": "invite_only"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	// An open (invite-less) registration now fails with 40304 via the
	// settings-driven provider.
	_, err := f.authSvc.Register(ctx, auth.RegisterInput{
		Username: "wannabe", Password: "pass-123456", Agreed: true,
	})
	if !apperr.HasCode(err, apperr.CodeInviteOnly) {
		t.Errorf("register err = %v, want 40304 (settings-driven mode)", err)
	}
}

func TestInviteLifecycle(t *testing.T) {
	f := newOpsFixture(t)
	ctx := context.Background()

	codes, err := f.invites.Create(ctx, f.adminID, 3, 5)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(codes) != 3 {
		t.Fatalf("codes = %d, want 3", len(codes))
	}
	for _, code := range codes {
		if len(code) != 16 {
			t.Errorf("code %q is not 16 hex chars", code)
		}
	}

	page, err := f.invites.List(ctx, 1, 20)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if page.Total != 3 {
		t.Errorf("total = %d, want 3", page.Total)
	}

	// Update max_uses.
	if err := f.invites.Update(ctx, page.Items[0].ID, intPtr2(9), nil); err != nil {
		t.Fatalf("Update: %v", err)
	}

	// Unused invite deletes fine; a used one is 40903.
	if err := f.invites.Delete(ctx, page.Items[1].ID); err != nil {
		t.Fatalf("Delete unused: %v", err)
	}
	if err := f.pool.QueryRow(ctx, `
		UPDATE invites SET used_count = 1 WHERE id = $1 RETURNING used_count`, page.Items[2].ID).Scan(new(int)); err != nil {
		t.Fatalf("consume invite: %v", err)
	}
	if err := f.invites.Delete(ctx, page.Items[2].ID); !apperr.HasCode(err, apperr.CodeInviteUsed) {
		t.Errorf("delete used err = %v, want 40903", err)
	}
}

func TestAnnouncementsPublishAndPublicRead(t *testing.T) {
	f := newOpsFixture(t)
	ctx := context.Background()

	created, err := f.annc.Create(ctx, "维护公告", "今晚 **23:00** 维护", "important")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Status != "on" || created.PublishedAt == nil {
		t.Errorf("created = %+v, want published on", created)
	}

	pub, err := f.annc.ListPublished(ctx)
	if err != nil {
		t.Fatalf("ListPublished: %v", err)
	}
	if len(pub) != 1 || pub[0].Title != "维护公告" {
		t.Errorf("public list = %+v", pub)
	}

	// 下线 = status off,行保留 (design 4.10).
	if _, err := f.annc.Update(ctx, created.ID, "维护公告", "内容", "normal", "off"); err != nil {
		t.Fatalf("Update: %v", err)
	}
	pub, err = f.annc.ListPublished(ctx)
	if err != nil {
		t.Fatalf("ListPublished after off: %v", err)
	}
	if len(pub) != 0 {
		t.Errorf("public list after off = %d items, want 0", len(pub))
	}
}

func intPtr2(i int) *int { return &i }

// testdbPool gives this package its own isolated schema (call once per test).
func testdbPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Pool(t, "adminops_test")
}

// newFakeFailures reuses the M1 fake via the auth package's test support;
// the login-failure path is not exercised here, so a stub suffices.
type fakeFailuresStub struct{}

func (fakeFailuresStub) Status(context.Context, string) (int64, time.Duration, error) {
	return 0, 0, nil
}
func (fakeFailuresStub) RecordFailure(context.Context, string) (int64, error) {
	return 0, nil
}
func (fakeFailuresStub) Reset(context.Context, string) error { return nil }

func newFakeFailures() auth.FailureStore { return fakeFailuresStub{} }
