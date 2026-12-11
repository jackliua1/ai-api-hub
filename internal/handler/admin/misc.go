// misc.go: the admin invite-code and announcement endpoints plus the public
// announcements read (design 5.2/5.3).
package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/repo"
)

// InvitesService manages invite codes (design 5.3).
type InvitesService struct {
	repo *repo.InviteAdminRepository
	pool *pgxpool.Pool
}

// NewInvites wires the service.
func NewInvites(repo *repo.InviteAdminRepository, pool *pgxpool.Pool) *InvitesService {
	return &InvitesService{repo: repo, pool: pool}
}

// Create generates count codes with the given max_uses (≤500 per batch); the
// codes are 16 hex chars from crypto/rand and returned exactly once.
func (s *InvitesService) Create(ctx context.Context, adminID int64, count, maxUses int) ([]string, error) {
	if count < 1 || count > 500 {
		return nil, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：count 须为 1-500").WithCause(fmt.Errorf("count %d", count))
	}
	if maxUses < 1 {
		return nil, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：max_uses 须为正整数").WithCause(fmt.Errorf("max_uses %d", maxUses))
	}
	codes := make([]string, 0, count)
	for i := 0; i < count; i++ {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, apperr.New(apperr.CodeInternal).WithCause(err)
		}
		codes = append(codes, hex.EncodeToString(b[:]))
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, code := range codes {
		if _, err := s.repo.CreateTx(ctx, tx, code, maxUses, adminID); err != nil {
			return nil, apperr.New(apperr.CodeInternal).WithCause(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return codes, nil
}

// List returns the invite page; orderBy is the sort whitelist literal
// ("" = default id ordering).
func (s *InvitesService) List(ctx context.Context, orderBy string, page, pageSize int) (contract.Page[contract.Invite], error) {
	if page < 1 || pageSize < 1 || pageSize > 100 {
		return contract.Page[contract.Invite]{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：page/page_size")
	}
	rows, total, err := s.repo.List(ctx, orderBy, pageSize, (page-1)*pageSize)
	if err != nil {
		return contract.Page[contract.Invite]{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	items := make([]contract.Invite, 0, len(rows))
	for _, row := range rows {
		items = append(items, contract.Invite{
			ID: row.ID, Code: row.Code, MaxUses: row.MaxUses, UsedCount: row.UsedCount,
			Status: row.Status, CreatedByName: row.CreatedByName, CreatedAt: row.CreatedAt,
		})
	}
	return contract.Page[contract.Invite]{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// Update changes max_uses/status.
func (s *InvitesService) Update(ctx context.Context, id int64, maxUses *int, status *string) error {
	if err := s.repo.Update(ctx, id, maxUses, status); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return apperr.New(apperr.CodeNotFound).WithCause(err)
		}
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return nil
}

// Delete removes an unused invite; a consumed one is 40903.
func (s *InvitesService) Delete(ctx context.Context, id int64) error {
	if err := s.repo.Delete(ctx, id); err != nil {
		if errors.Is(err, repo.ErrInviteUsed) {
			return apperr.New(apperr.CodeInviteUsed).WithCause(err)
		}
		if errors.Is(err, repo.ErrNotFound) {
			return apperr.New(apperr.CodeNotFound).WithCause(err)
		}
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return nil
}
