package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// M3 operations repositories: invite codes, announcements and settings.

// InviteRow is one row of invites (design 4.3) as the admin list shows it —
// the join name of the creating admin included (design 5.3).
type InviteRow struct {
	ID            int64
	Code          string
	MaxUses       int
	UsedCount     int
	Status        string
	CreatedByName *string
	CreatedAt     time.Time
}

// InviteAdminRepository manages invite codes (design 5.3 邀请码管理).
type InviteAdminRepository struct {
	pool *pgxpool.Pool
}

// NewInviteAdminRepository binds the repository.
func NewInviteAdminRepository(pool *pgxpool.Pool) *InviteAdminRepository {
	return &InviteAdminRepository{pool: pool}
}

// ErrInviteUsed reports a delete attempt on a consumed invite (40903).
var ErrInviteUsed = errors.New("repo: invite already used")

// CreateTx inserts one invite row inside the caller's transaction (batch
// generation is all-or-nothing).
func (r *InviteAdminRepository) CreateTx(ctx context.Context, tx pgx.Tx, code string, maxUses int, createdBy int64) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO invites (code, max_uses, status, created_by)
		VALUES ($1, $2, 'active', $3) RETURNING id`, code, maxUses, createdBy).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("repo: create invite: %w", err)
	}
	return id, nil
}

// List returns the admin invite page; orderBy is the sort whitelist literal
// ("" = default id ordering).
func (r *InviteAdminRepository) List(ctx context.Context, orderBy string, limit, offset int) ([]InviteRow, int, error) {
	var total int
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM invites`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count invites: %w", err)
	}
	rows, err := r.pool.Query(ctx, `
		SELECT i.id, i.code, i.max_uses, i.used_count, i.status, a.username, i.created_at
		FROM invites i
		LEFT JOIN users a ON a.id = i.created_by`+
		adminOrderClause(orderBy, "i.id DESC")+fmt.Sprintf(" LIMIT $1 OFFSET $2"), limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: list invites: %w", err)
	}
	defer rows.Close()

	out := []InviteRow{}
	for rows.Next() {
		var v InviteRow
		if err := rows.Scan(&v.ID, &v.Code, &v.MaxUses, &v.UsedCount, &v.Status, &v.CreatedByName, &v.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("repo: scan invite: %w", err)
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// Update changes max_uses and/or status (design 5.3: PUT 改 max_uses/启停).
func (r *InviteAdminRepository) Update(ctx context.Context, id int64, maxUses *int, status *string) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE invites SET
		       max_uses = COALESCE($2, max_uses),
		       status = COALESCE($3, status)
		WHERE id = $1`, id, maxUses, status)
	if err != nil {
		return fmt.Errorf("repo: update invite: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: update invite %d: %w", id, ErrNotFound)
	}
	return nil
}

// Delete removes an invite that was never used (design 5.3: used_count>0 →
// 40903); the FK from users would also block it, but the explicit check
// gives the right error.
func (r *InviteAdminRepository) Delete(ctx context.Context, id int64) error {
	var used int
	if err := r.pool.QueryRow(ctx,
		`SELECT used_count FROM invites WHERE id = $1`, id).Scan(&used); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("repo: delete invite %d: %w", id, ErrNotFound)
		}
		return fmt.Errorf("repo: read invite: %w", err)
	}
	if used > 0 {
		return ErrInviteUsed
	}
	tag, err := r.pool.Exec(ctx, `DELETE FROM invites WHERE id = $1 AND used_count = 0`, id)
	if err != nil {
		return fmt.Errorf("repo: delete invite: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrInviteUsed
	}
	return nil
}

// ---------------------------------------------------------------------------
// Announcements (design 4.10): Markdown content only; 下线置 off 不删行.

// Announcement is one row of announcements.
type Announcement struct {
	ID          int64
	Title       string
	Content     string
	Level       string
	Status      string
	PublishedAt *time.Time
	CreatedAt   time.Time
}

// AnnouncementRepository manages announcements.
type AnnouncementRepository struct {
	pool *pgxpool.Pool
}

// NewAnnouncementRepository binds the repository.
func NewAnnouncementRepository(pool *pgxpool.Pool) *AnnouncementRepository {
	return &AnnouncementRepository{pool: pool}
}

const announcementColumns = `id, title, content, level, status, published_at, created_at`

// Create publishes one announcement (published_at = now, design 4.10).
func (r *AnnouncementRepository) Create(ctx context.Context, title, content, level string) (Announcement, error) {
	return scanAnnouncement(r.pool.QueryRow(ctx, `
		INSERT INTO announcements (title, content, level, status, published_at)
		VALUES ($1, $2, $3, 'on', now())
		RETURNING `+announcementColumns, title, content, level))
}

// Update rewrites title/content/level/status; republishing refreshes
// published_at (design 4.10: published_at = 发布/更新时间).
func (r *AnnouncementRepository) Update(ctx context.Context, id int64, title, content, level, status string) (Announcement, error) {
	return scanAnnouncement(r.pool.QueryRow(ctx, `
		UPDATE announcements SET title = $2, content = $3, level = $4, status = $5,
		       published_at = now()
		WHERE id = $1
		RETURNING `+announcementColumns, id, title, content, level, status))
}

// Delete removes one announcement row (the admin UI confirms; 下线用 status).
func (r *AnnouncementRepository) Delete(ctx context.Context, id int64) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM announcements WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("repo: delete announcement: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: delete announcement %d: %w", id, ErrNotFound)
	}
	return nil
}

// List returns every announcement for the admin table.
func (r *AnnouncementRepository) List(ctx context.Context) ([]Announcement, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT `+announcementColumns+` FROM announcements ORDER BY id DESC`)
	if err != nil {
		return nil, fmt.Errorf("repo: list announcements: %w", err)
	}
	defer rows.Close()

	out := []Announcement{}
	for rows.Next() {
		a, err := scanAnnouncement(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListPublished returns the public page: status='on', newest published first
// (design 5.2).
func (r *AnnouncementRepository) ListPublished(ctx context.Context) ([]Announcement, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+announcementColumns+` FROM announcements
		WHERE status = 'on'
		ORDER BY published_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("repo: list published announcements: %w", err)
	}
	defer rows.Close()

	out := []Announcement{}
	for rows.Next() {
		a, err := scanAnnouncement(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func scanAnnouncement(row pgx.Row) (Announcement, error) {
	var a Announcement
	if err := row.Scan(&a.ID, &a.Title, &a.Content, &a.Level, &a.Status, &a.PublishedAt, &a.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Announcement{}, ErrNotFound
		}
		return Announcement{}, fmt.Errorf("repo: scan announcement: %w", err)
	}
	return a, nil
}

// ---------------------------------------------------------------------------
// Settings (design 4.10): a key-value table whose values drive the runtime.

// SettingRepository reads and writes the settings table.
type SettingRepository struct {
	pool *pgxpool.Pool
}

// NewSettingRepository binds the repository.
func NewSettingRepository(pool *pgxpool.Pool) *SettingRepository {
	return &SettingRepository{pool: pool}
}

// GetAll returns the full settings map.
func (r *SettingRepository) GetAll(ctx context.Context) (map[string]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT key, value FROM settings ORDER BY key`)
	if err != nil {
		return nil, fmt.Errorf("repo: list settings: %w", err)
	}
	defer rows.Close()

	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("repo: scan setting: %w", err)
		}
		out[k] = v
	}
	return out, rows.Err()
}

// Get returns one setting; a missing key is ErrNotFound.
func (r *SettingRepository) Get(ctx context.Context, key string) (string, error) {
	var v string
	err := r.pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, key).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("repo: setting %q: %w", key, ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("repo: read setting: %w", err)
	}
	return v, nil
}

// Put upserts one setting and stamps updated_at.
func (r *SettingRepository) Put(ctx context.Context, key, value string) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = now()`, key, value)
	if err != nil {
		return fmt.Errorf("repo: put setting: %w", err)
	}
	return nil
}
