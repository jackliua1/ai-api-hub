// Package apikey implements the platform API key lifecycle of plan Task 6
// (design sections 3.5, 4.2, 5.2 and 5.6): issuance of an sk- credential from
// crypto/rand, listing, limit updates and revocation.
//
// Two invariants govern this package:
//
//  1. The plaintext key exists exactly once — in Issue's second return value —
//     and is handed to the client at issuance only. The database keeps the
//     SHA-256 hash plus a display prefix (design 3.5), and the client-facing
//     APIKey view below has no field that could ever carry the secret or the
//     hash, so list/detail/update/revoke responses are leak-proof by
//     construction, not by discipline.
//  2. Every store call is scoped to the authenticated user id, and revocation
//     is a terminal state (status=revoked), never a delete: usage attribution
//     references the row forever (design 4.2).
//
// HTTP wiring lives in internal/handler/user/keys.go; route registration is
// plan Task 7.
package apikey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
)

const (
	// KeyPrefix is the mandatory prefix of every platform key (design 3.5:
	// sk- + 48 位随机 hex). It keeps platform credentials instantly
	// distinguishable from upstream provider keys in logs and dumps.
	KeyPrefix = "sk-"

	// KeyRandomHexLen is the length of the random hex tail: 48 hex chars =
	// 24 bytes from crypto/rand = 192 bits of entropy.
	KeyRandomHexLen = 48

	// KeyDisplayPrefixLen is how much of the plaintext the stored
	// key_prefix keeps: "sk-" + 6 hex chars = 9 characters, which fits
	// api_keys.key_prefix varchar(12) (design 4.2). It identifies a key in
	// lists ("which of my keys was that?") while leaving 42 hex chars of
	// secret unseen — the prefix alone can never authenticate.
	KeyDisplayPrefixLen = len(KeyPrefix) + 6

	// DefaultPageSize and MaxPageSize are the pagination bounds of design
	// section 5.0 (page_size 默认 20，上限 100); page starts at 1.
	DefaultPageSize = 20
	MaxPageSize     = 100

	// NameColumnLimit mirrors api_keys.name varchar(64) (design 4.2).
	NameColumnLimit = repo.KeyNameColumnLimit

	// EntryColumnLimit caps each element of allowed_models / ip_whitelist.
	// The columns are unbounded jsonb; the cap keeps a single key row small
	// enough to stay a cheap read on the gateway hot path.
	EntryColumnLimit = 255
)

// Page is the site-wide pagination envelope of design section 5.0:
// data = {items, total, page, page_size}. Items is never nil, so an empty
// list serializes as `[]` and not as `null`.
type Page[T any] struct {
	Items    []T `json:"items"`
	Total    int `json:"total"`
	Page     int `json:"page"`
	PageSize int `json:"page_size"`
}

// APIKey is the client-facing view of one key — the shared field set of
// design section 5.6, used verbatim by list items and by the issuance
// response (which adds the one-time `key` field in the handler).
//
// Deliberately absent: the plaintext credential (returned only as Issue's
// second result), key_hash (server-internal), and user_id (management-side
// field, see 5.6). Removing any field here breaks the API contract; adding
// one requires a design 5.6 update first.
type APIKey struct {
	ID               int64      `json:"id"`
	Name             *string    `json:"name"`
	KeyPrefix        string     `json:"key_prefix"`
	Status           string     `json:"status"`
	RateLimitRPM     *int       `json:"rate_limit_rpm"`
	ConcurrencyLimit *int       `json:"concurrency_limit"`
	DailySpendLimit  *float64   `json:"daily_spend_limit"`
	AllowedModels    []string   `json:"allowed_models"`
	IPWhitelist      []string   `json:"ip_whitelist"`
	ExpiresAt        *time.Time `json:"expires_at"`
	LastUsedAt       *time.Time `json:"last_used_at"`
	CreatedAt        time.Time  `json:"created_at"`
}

// CacheInvalidator drops the gateway's auth-cache entry for one key hash
// (design 3.1: key:{sha256} 缓存 60s，签发/吊销/限制变更时主动失效). The
// gateway package provides the production implementation; declaring the
// narrow interface here keeps this service free of gateway imports.
type CacheInvalidator interface {
	InvalidateAuthCache(ctx context.Context, keyHash string) error
}

// KeyStore is the persistence the service needs. The concrete implementation
// is repo.APIKeyRepository; unit tests substitute a fake. Every method
// enforces user ownership internally — a foreign row is ErrKeyNotFound, which
// this service reports as 40401 (design 40401 Key 不存在).
type KeyStore interface {
	Create(ctx context.Context, in repo.CreateAPIKeyInput) (repo.APIKey, error)
	List(ctx context.Context, userID int64, limit, offset int) ([]repo.APIKey, int, error)
	FindByID(ctx context.Context, userID, id int64) (repo.APIKey, error)
	Update(ctx context.Context, userID, id int64, in repo.UpdateAPIKeyInput) (repo.APIKey, error)
	Revoke(ctx context.Context, userID, id int64) (repo.APIKey, error)
}

// IssueInput is the validated POST /api/user/keys body. All fields are
// optional: an unnamed key with global defaults is a valid issuance. The
// struct doubles as the wire DTO so the handler decodes JSON straight into it
// (field names are the design 5.6 contract).
type IssueInput struct {
	Name             *string    `json:"name"`
	ConcurrencyLimit *int       `json:"concurrency_limit"`
	RateLimitRPM     *int       `json:"rate_limit_rpm"`
	DailySpendLimit  *float64   `json:"daily_spend_limit"`
	AllowedModels    []string   `json:"allowed_models"`
	IPWhitelist      []string   `json:"ip_whitelist"`
	ExpiresAt        *time.Time `json:"expires_at"`
}

// UpdateInput is the PUT /api/user/keys/:id body. PUT semantics: it replaces
// every mutable column, so an omitted (or null) field is *cleared* back to
// NULL — name removed, limits returned to the global defaults. The client
// sends the complete state it has just rendered, which is also what makes
// clearing a limit possible at all. Status is mandatory and may be enabled or
// disabled; revoked keys can only be revoked, never edited (40900).
type UpdateInput struct {
	Name             *string    `json:"name"`
	Status           *string    `json:"status"`
	ConcurrencyLimit *int       `json:"concurrency_limit"`
	RateLimitRPM     *int       `json:"rate_limit_rpm"`
	DailySpendLimit  *float64   `json:"daily_spend_limit"`
	AllowedModels    []string   `json:"allowed_models"`
	IPWhitelist      []string   `json:"ip_whitelist"`
	ExpiresAt        *time.Time `json:"expires_at"`
}

// Config carries the optional tunables of the service; nil means defaults.
type Config struct {
	// Rand is the randomness source of key issuance; nil selects
	// crypto/rand.Reader. Tests inject a deterministic reader to pin the
	// wire format and a failing one to exercise the error path.
	Rand io.Reader
	// Invalidator drops the gateway auth-cache entry on issue/update/revoke
	// (design 3.1). nil = no cache wired (M1 deployments without the /v1
	// gateway); invalidation failures never fail the lifecycle call.
	Invalidator CacheInvalidator
}

// Service validates and executes the API key lifecycle.
type Service struct {
	store       KeyStore
	rand        io.Reader
	invalidator CacheInvalidator // optional; nil = no auth cache to invalidate
}

// New builds the service. store must not be nil; cfg may be nil.
func New(store KeyStore, cfg *Config) *Service {
	s := &Service{store: store, rand: rand.Reader}
	if cfg != nil {
		if cfg.Rand != nil {
			s.rand = cfg.Rand
		}
		s.invalidator = cfg.Invalidator
	}
	return s
}

// Issue mints a new key and returns it together with the plaintext — the one
// and only moment the secret exists anywhere (design 3.5: 全量 Key 仅签发时
// 返回一次，丢失即吊销重签，无「再次查看」接口).
//
// Order of operations: parameters (40001/40002), then the random secret, then
// the single INSERT. The secret is generated before the write so a failing
// entropy source can never leave a row nobody can use; the stored values are
// its SHA-256 hash and display prefix.
func (s *Service) Issue(ctx context.Context, userID int64, in IssueInput) (APIKey, string, error) {
	if err := requireUser(userID); err != nil {
		return APIKey{}, "", err
	}
	limits, err := validateLimits(in.limitParams())
	if err != nil {
		return APIKey{}, "", err
	}

	plaintext, err := s.generateKey()
	if err != nil {
		return APIKey{}, "", apperr.New(apperr.CodeInternal).WithCause(err)
	}
	sum := sha256.Sum256([]byte(plaintext))
	hash := hex.EncodeToString(sum[:])

	row, err := s.store.Create(ctx, repo.CreateAPIKeyInput{
		UserID:           userID,
		Name:             limits.name,
		KeyPrefix:        plaintext[:KeyDisplayPrefixLen],
		KeyHash:          hash,
		ConcurrencyLimit: limits.concurrencyLimit,
		RateLimitRPM:     limits.rateLimitRPM,
		DailySpendLimit:  limits.dailySpendLimit,
		AllowedModels:    limits.allowedModels,
		IPWhitelist:      limits.ipWhitelist,
		ExpiresAt:        limits.expiresAt,
	})
	switch {
	case errors.Is(err, repo.ErrKeyHashTaken):
		// A collision inside 192 bits of entropy is cryptographically
		// unreachable; if it ever happens it is a server-side event, so it
		// surfaces as 50000 instead of anything a caller could probe.
		return APIKey{}, "", apperr.New(apperr.CodeInternal).
			WithCause(fmt.Errorf("api key hash collision: %w", err))
	case err != nil:
		return APIKey{}, "", apperr.New(apperr.CodeInternal).WithCause(err)
	}
	s.invalidate(ctx, hash)
	return toView(row), plaintext, nil
}

// List returns one page of the caller's keys, newest first, in the design 5.0
// pagination envelope. Revoked keys remain listed — they carry the status
// badge and keep the historical attribution alive (design 4.2). The response
// can only contain APIKey views, so no plaintext or hash can escape.
func (s *Service) List(ctx context.Context, userID int64, page, pageSize int) (Page[APIKey], error) {
	if err := requireUser(userID); err != nil {
		return Page[APIKey]{}, err
	}
	if page < 1 {
		return Page[APIKey]{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：page 须从 1 开始").
			WithCause(fmt.Errorf("page = %d", page))
	}
	if pageSize < 1 {
		return Page[APIKey]{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：page_size 须为正整数").
			WithCause(fmt.Errorf("page_size = %d", pageSize))
	}
	if pageSize > MaxPageSize {
		return Page[APIKey]{}, apperr.New(apperr.CodeMissingParam).
			WithMessage(fmt.Sprintf("参数非法：page_size 上限 %d", MaxPageSize)).
			WithCause(fmt.Errorf("page_size = %d", pageSize))
	}

	rows, total, err := s.store.List(ctx, userID, pageSize, (page-1)*pageSize)
	if err != nil {
		return Page[APIKey]{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	items := make([]APIKey, 0, len(rows))
	for _, row := range rows {
		items = append(items, toView(row))
	}
	return Page[APIKey]{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// Update applies the full replacement state of PUT /api/user/keys/:id:
// rename, enable/disable, and every limit of design 4.2.
//
// Validation order: parameters (40001/40002), then ownership (40401), then
// the revoked guard (40900). Revocation is terminal — the repository's
// `status <> 'revoked'` predicate re-checks it inside the UPDATE, so a PUT
// racing a DELETE resolves as 40900 instead of resurrecting the credential.
// The method returns no data at all: there is nothing to send back that the
// client does not already have, and least of all a secret.
func (s *Service) Update(ctx context.Context, userID, keyID int64, in UpdateInput) error {
	if err := requireUser(userID); err != nil {
		return err
	}
	status, err := validateStatus(in.Status)
	if err != nil {
		return err
	}
	limits, err := validateLimits(in.limitParams())
	if err != nil {
		return err
	}

	existing, err := s.store.FindByID(ctx, userID, keyID)
	switch {
	case errors.Is(err, repo.ErrKeyNotFound):
		return apperr.New(apperr.CodeKeyNotFound).WithCause(err)
	case err != nil:
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if existing.Status == repo.KeyStatusRevoked {
		return apperr.New(apperr.CodeConflict).
			WithMessage("API Key 已吊销，不可修改").
			WithCause(fmt.Errorf("api key %d is revoked", keyID))
	}
	defer s.invalidate(ctx, existing.KeyHash) // limits changed → drop the cached identity

	_, err = s.store.Update(ctx, userID, keyID, repo.UpdateAPIKeyInput{
		Name:             limits.name,
		Status:           status,
		ConcurrencyLimit: limits.concurrencyLimit,
		RateLimitRPM:     limits.rateLimitRPM,
		DailySpendLimit:  limits.dailySpendLimit,
		AllowedModels:    limits.allowedModels,
		IPWhitelist:      limits.ipWhitelist,
		ExpiresAt:        limits.expiresAt,
	})
	switch {
	case errors.Is(err, repo.ErrKeyNotFound):
		// The row existed moments ago and rows are never deleted, so the only
		// zero-row outcome is a concurrent revocation losing the guard race.
		return apperr.New(apperr.CodeConflict).
			WithMessage("API Key 已吊销，不可修改").
			WithCause(fmt.Errorf("api key %d revoked concurrently: %w", keyID, err))
	case err != nil:
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return nil
}

// Revoke sets status='revoked' on one of the caller's keys. It never deletes
// the row (design 3.5/4.2: 吊销只置 revoked，行保留), it is idempotent for an
// already revoked key, and a key of another user is 40401 — indistinguishable
// from one that never existed.
func (s *Service) Revoke(ctx context.Context, userID, keyID int64) error {
	if err := requireUser(userID); err != nil {
		return err
	}
	row, err := s.store.Revoke(ctx, userID, keyID)
	switch {
	case errors.Is(err, repo.ErrKeyNotFound):
		return apperr.New(apperr.CodeKeyNotFound).WithCause(err)
	case err != nil:
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	s.invalidate(ctx, row.KeyHash) // the credential must die faster than the 60s TTL
	return nil
}

// invalidate drops the gateway auth-cache entry for one hash; a failed
// invalidation never fails the lifecycle call — the 60s TTL backstop bounds
// the staleness window.
func (s *Service) invalidate(ctx context.Context, keyHash string) {
	if s.invalidator == nil || keyHash == "" {
		return
	}
	if err := s.invalidator.InvalidateAuthCache(ctx, keyHash); err != nil {
		// Log-only: the credential check still consults the authoritative
		// store when the cache misses, and the TTL heals any staleness.
		slog.Warn("apikey: invalidate auth cache failed", "error", err)
	}
}

// --- key material -----------------------------------------------------------

// generateKey mints "sk-" + 48 hex chars from the configured random source
// (design 3.5). Any entropy failure aborts issuance: half a key is worse than
// no key.
func (s *Service) generateKey() (string, error) {
	buf := make([]byte, KeyRandomHexLen/2) // 24 bytes → 48 hex chars
	if _, err := io.ReadFull(s.rand, buf); err != nil {
		return "", fmt.Errorf("apikey: read %d bytes of randomness: %w", len(buf), err)
	}
	return KeyPrefix + hex.EncodeToString(buf), nil
}

// --- validation ---------------------------------------------------------------

// limitParams is the shared view of IssueInput and UpdateInput fields that
// validation works on, so both entry points run one implementation.
type limitParams struct {
	name             *string
	concurrencyLimit *int
	rateLimitRPM     *int
	dailySpendLimit  *float64
	allowedModels    []string
	ipWhitelist      []string
	expiresAt        *time.Time
}

func (in IssueInput) limitParams() limitParams {
	return limitParams{
		name:             in.Name,
		concurrencyLimit: in.ConcurrencyLimit,
		rateLimitRPM:     in.RateLimitRPM,
		dailySpendLimit:  in.DailySpendLimit,
		allowedModels:    in.AllowedModels,
		ipWhitelist:      in.IPWhitelist,
		expiresAt:        in.ExpiresAt,
	}
}

func (in UpdateInput) limitParams() limitParams {
	return limitParams{
		name:             in.Name,
		concurrencyLimit: in.ConcurrencyLimit,
		rateLimitRPM:     in.RateLimitRPM,
		dailySpendLimit:  in.DailySpendLimit,
		allowedModels:    in.AllowedModels,
		ipWhitelist:      in.IPWhitelist,
		expiresAt:        in.ExpiresAt,
	}
}

// validatedLimits is the normalized result of validateLimits: blank input has
// been trimmed or dropped, and empty lists have been folded to nil so the
// database stores NULL (design 4.2: NULL = 全局默认 / 不限 / 全部在售模型).
type validatedLimits struct {
	name             *string
	concurrencyLimit *int
	rateLimitRPM     *int
	dailySpendLimit  *float64
	allowedModels    []string
	ipWhitelist      []string
	expiresAt        *time.Time
}

// validateLimits enforces the column constraints of design 4.2 before the
// database ever sees the values, so callers get a 40001/40002 with a precise
// message instead of a CHECK violation rolling back a transaction:
//
//   - name ≤ 64 chars, blank = no label (NULL);
//   - concurrency_limit / rate_limit_rpm > 0 (CHECK: NULL or positive);
//   - daily_spend_limit ≥ 0 → 40002 金额非法 for negatives;
//   - allowed_models entries: non-blank, ≤ 255 chars;
//   - ip_whitelist entries: parseable as IP or CIDR (a typo in a whitelist is
//     a locked-out customer, so it is caught at save time);
//   - expires_at must be in the future (a key born expired is a mistake).
//
// An empty model/IP list normalizes to nil rather than `[]` — an empty
// whitelist would mean "block everything", which is never what a user typing
// an empty list means (design 4.2: NULL = all models / unlimited).
func validateLimits(p limitParams) (validatedLimits, error) {
	var out validatedLimits

	if p.name != nil {
		trimmed := strings.TrimSpace(*p.name)
		if len(trimmed) > NameColumnLimit {
			return out, apperr.New(apperr.CodeMissingParam).
				WithMessage(fmt.Sprintf("名称最长 %d 个字符", NameColumnLimit)).
				WithCause(fmt.Errorf("name is %d bytes", len(trimmed)))
		}
		if trimmed != "" {
			out.name = &trimmed
		}
	}

	if p.concurrencyLimit != nil {
		if *p.concurrencyLimit <= 0 {
			return out, apperr.New(apperr.CodeMissingParam).
				WithMessage("参数非法：concurrency_limit 须为正整数").
				WithCause(fmt.Errorf("concurrency_limit = %d", *p.concurrencyLimit))
		}
		out.concurrencyLimit = p.concurrencyLimit
	}

	if p.rateLimitRPM != nil {
		if *p.rateLimitRPM <= 0 {
			return out, apperr.New(apperr.CodeMissingParam).
				WithMessage("参数非法：rate_limit_rpm 须为正整数").
				WithCause(fmt.Errorf("rate_limit_rpm = %d", *p.rateLimitRPM))
		}
		out.rateLimitRPM = p.rateLimitRPM
	}

	if p.dailySpendLimit != nil {
		if *p.dailySpendLimit < 0 {
			return out, apperr.New(apperr.CodeInvalidAmount).
				WithMessage("参数非法：daily_spend_limit 不能为负数").
				WithCause(fmt.Errorf("daily_spend_limit = %f", *p.dailySpendLimit))
		}
		out.dailySpendLimit = p.dailySpendLimit
	}

	models, err := validateEntries(p.allowedModels, "allowed_models")
	if err != nil {
		return out, err
	}
	out.allowedModels = models

	ips, err := validateIPList(p.ipWhitelist)
	if err != nil {
		return out, err
	}
	out.ipWhitelist = ips

	if p.expiresAt != nil {
		when := p.expiresAt.UTC()
		if !when.After(time.Now()) {
			return out, apperr.New(apperr.CodeMissingParam).
				WithMessage("参数非法：expires_at 须为未来时间").
				WithCause(fmt.Errorf("expires_at = %s", when))
		}
		out.expiresAt = &when
	}
	return out, nil
}

// validateEntries trims one jsonb string list and rejects blank or oversized
// elements; an empty input folds to nil (NULL = defaults apply).
func validateEntries(entries []string, field string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		switch {
		case trimmed == "":
			return nil, apperr.New(apperr.CodeMissingParam).
				WithMessage(fmt.Sprintf("参数非法：%s 不得含空项", field)).
				WithCause(fmt.Errorf("%s contains a blank entry", field))
		case len(trimmed) > EntryColumnLimit:
			return nil, apperr.New(apperr.CodeMissingParam).
				WithMessage(fmt.Sprintf("参数非法：%s 每项最长 %d 个字符", field, EntryColumnLimit)).
				WithCause(fmt.Errorf("%s entry is %d bytes", field, len(trimmed)))
		}
		out = append(out, trimmed)
	}
	return out, nil
}

// validateIPList validates a source IP / CIDR allow-list (design 4.2: 来源
// IP/CIDR 白名单) and folds an empty list to nil (= unlimited).
func validateIPList(entries []string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return nil, apperr.New(apperr.CodeMissingParam).
				WithMessage("参数非法：ip_whitelist 不得含空项").
				WithCause(errors.New("ip_whitelist contains a blank entry"))
		}
		if len(trimmed) > EntryColumnLimit {
			return nil, apperr.New(apperr.CodeMissingParam).
				WithMessage(fmt.Sprintf("参数非法：ip_whitelist 每项最长 %d 个字符", EntryColumnLimit)).
				WithCause(fmt.Errorf("ip_whitelist entry is %d bytes", len(trimmed)))
		}
		if net.ParseIP(trimmed) == nil {
			if _, _, err := net.ParseCIDR(trimmed); err != nil {
				return nil, apperr.New(apperr.CodeMissingParam).
					WithMessage("参数非法：ip_whitelist 须为 IP 或 CIDR").
					WithCause(fmt.Errorf("ip_whitelist entry %q: %v", trimmed, err))
			}
		}
		out = append(out, trimmed)
	}
	return out, nil
}

// validateStatus normalizes and checks the enable/disable switch of PUT.
// "revoked" is deliberately not accepted: 吊销 happens exclusively through
// DELETE /api/user/keys/:id so every revocation goes through Revoke, which
// guarantees the row survives (design 3.5).
func validateStatus(status *string) (string, error) {
	if status == nil {
		return "", apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：status").
			WithCause(errors.New("status is required"))
	}
	trimmed := strings.TrimSpace(*status)
	switch trimmed {
	case repo.KeyStatusEnabled, repo.KeyStatusDisabled:
		return trimmed, nil
	default:
		return "", apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：status 须为 enabled 或 disabled").
			WithCause(fmt.Errorf("status = %q", *status))
	}
}

// requireUser rejects a call that carries no authenticated identity. The
// middleware guarantees a uid on every route of design 5.2, so reaching this
// with a zero id means wiring is broken — and an unscoped repository call
// must never happen on that path.
func requireUser(userID int64) error {
	if userID <= 0 {
		return apperr.New(apperr.CodeUnauthorized).
			WithCause(errors.New("apikey: call without an authenticated user"))
	}
	return nil
}

// toView projects a stored row onto the client-facing DTO. This is the single
// place where a database row becomes API data, which is why key_hash and
// user_id cannot leak by accident: they simply are not copied.
func toView(k repo.APIKey) APIKey {
	return APIKey{
		ID:               k.ID,
		Name:             k.Name,
		KeyPrefix:        k.KeyPrefix,
		Status:           k.Status,
		RateLimitRPM:     k.RateLimitRPM,
		ConcurrencyLimit: k.ConcurrencyLimit,
		DailySpendLimit:  k.DailySpendLimit,
		AllowedModels:    k.AllowedModels,
		IPWhitelist:      k.IPWhitelist,
		ExpiresAt:        k.ExpiresAt,
		LastUsedAt:       k.LastUsedAt,
		CreatedAt:        k.CreatedAt,
	}
}
