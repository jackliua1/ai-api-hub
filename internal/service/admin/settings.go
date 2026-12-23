// settings.go: the runtime tunables of design section 4.10/5.3 — a validated
// GET/PUT over the settings table, with each changed key audited (before →
// after), plus the cached reader the runtime consumers use (register_mode,
// arrears_block, limiter defaults) so the hot path never hits PostgreSQL.
package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/auth"
)

// Known settings keys (design 4.10) and their validation shapes.
const (
	SettingRegisterMode        = "register_mode"
	SettingArrearsBlock        = "arrears_block"
	SettingKeyRPM              = "key_rate_limit_rpm"
	SettingKeyConcurrency      = "key_concurrency"
	SettingLoginFailThreshold  = "login_fail_threshold"
	SettingLowBalanceThreshold = "low_balance_threshold"
	SettingChannelFailRatePct  = "channel_fail_rate_pct"
	SettingChannelProbeSamples = "channel_probe_samples"
	SettingNonstreamRetries    = "nonstream_max_retries"
)

// settingsSpec validates one key's value shape.
var settingsSpec = map[string]func(string) error{
	SettingRegisterMode: func(v string) error {
		_, err := auth.ParseRegisterMode(v)
		return err
	},
	SettingArrearsBlock:        boolSetting,
	SettingKeyRPM:              positiveIntSetting,
	SettingKeyConcurrency:      positiveIntSetting,
	SettingLoginFailThreshold:  positiveIntSetting,
	SettingLowBalanceThreshold: nonNegativeNumberSetting,
	SettingChannelFailRatePct:  positiveIntSetting,
	SettingChannelProbeSamples: positiveIntSetting,
	SettingNonstreamRetries:    positiveIntSetting,
}

func boolSetting(v string) error {
	if v != "on" && v != "off" {
		return fmt.Errorf("must be on/off, got %q", v)
	}
	return nil
}

func positiveIntSetting(v string) error {
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fmt.Errorf("must be a positive integer, got %q", v)
	}
	return nil
}

func nonNegativeNumberSetting(v string) error {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 {
		return fmt.Errorf("must be a non-negative number, got %q", v)
	}
	return nil
}

// SettingsService serves GET/PUT /api/admin/settings.
type SettingsService struct {
	repo  *repo.SettingRepository
	audit AuditWriter
	cache *redis.Client // invalidation target; nil-safe
}

// NewSettings wires the service; cache is the Redis instance whose
// `settings` snapshot key the readers watch.
func NewSettings(repo *repo.SettingRepository, audit AuditWriter, cache *redis.Client) *SettingsService {
	return &SettingsService{repo: repo, audit: audit, cache: cache}
}

// settingsCacheKey holds the cached snapshot for the runtime readers.
const settingsCacheKey = "settings"

// settingsCacheTTL bounds staleness when an invalidation is lost.
const settingsCacheTTL = 30 * time.Second

// GetAll returns the full settings map.
func (s *SettingsService) GetAll(ctx context.Context) (map[string]string, error) {
	all, err := s.repo.GetAll(ctx)
	if err != nil {
		return nil, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return all, nil
}

// Put validates and applies a partial update, auditing every changed key.
func (s *SettingsService) Put(ctx context.Context, adminID int64, updates map[string]string) (map[string]string, error) {
	if len(updates) == 0 {
		return nil, apperr.New(apperr.CodeMissingParam).WithMessage("参数缺失：更新内容为空")
	}

	current, err := s.repo.GetAll(ctx)
	if err != nil {
		return nil, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	for key, value := range updates {
		validate, known := settingsSpec[key]
		if !known {
			return nil, apperr.New(apperr.CodeMissingParam).
				WithMessage("未知设置项：" + key).WithCause(fmt.Errorf("key %q", key))
		}
		value = strings.TrimSpace(value)
		if err := validate(value); err != nil {
			return nil, apperr.New(apperr.CodeMissingParam).
				WithMessage(fmt.Sprintf("设置项 %s 非法：%v", key, err)).WithCause(err)
		}
		if err := s.repo.Put(ctx, key, value); err != nil {
			return nil, apperr.New(apperr.CodeInternal).WithCause(err)
		}
		if s.audit != nil {
			_ = s.audit.Write(ctx, repo.AuditInput{
				AdminID: adminID, Action: "settings.update", TargetType: "settings",
				Detail: mustJSON(map[string]any{"key": key, "before": current[key], "after": value}),
			})
		}
	}
	s.invalidate(ctx)

	return s.repo.GetAll(ctx)
}

// invalidate drops the runtime readers' cached snapshot.
func (s *SettingsService) invalidate(ctx context.Context) {
	if s.cache != nil {
		_ = s.cache.Del(ctx, settingsCacheKey).Err()
	}
}

// Runtime defaults of the tunables below. Each mirrors the constant its
// consumer pins today (gateway limiter 60/5 and proxy 3, auth lockout 5,
// health inspector 50/10) so a settings row absent/unreadable keeps the exact
// pre-M3 behaviour. Consumers that run without an injected reader fall back
// to their own identical constants — the two sets must stay in sync.
const (
	DefaultKeyRPMSetting         = 60
	DefaultKeyConcurrencySetting = 5
	DefaultLoginFailThreshold    = auth.DefaultFailThreshold // single source of truth for the lockout default
	DefaultChannelFailRatePct    = 50
	DefaultChannelProbeSamples   = 10
	DefaultNonstreamRetries      = 3
)

// Reader is the cached settings reader the runtime consumers use
// (register_mode provider, arrears switch, limiter defaults). A Redis error
// degrades to the database read; both failing yields the caller's default.
type Reader struct {
	repo  *repo.SettingRepository
	cache *redis.Client
}

// NewReader builds the cached reader.
func NewReader(repo *repo.SettingRepository, cache *redis.Client) *Reader {
	return &Reader{repo: repo, cache: cache}
}

// ArrearsBlock reports the 欠费拦截开关 (default on when unset or unreadable —
// fail closed keeps the debt gate honest).
func (r *Reader) ArrearsBlock(ctx context.Context) bool {
	v, err := r.Get(ctx, SettingArrearsBlock)
	if err != nil {
		return true
	}
	return v != "off"
}

// RegisterMode returns the current register_mode via the auth parser. An
// unset row is an explicit deployment choice and stays open; an unreadable
// one must never fall back to open (audit L3) — the error propagates and
// auth.Service fails the registration closed with an internal error.
func (r *Reader) RegisterMode(ctx context.Context) (auth.RegisterMode, error) {
	v, err := r.Get(ctx, SettingRegisterMode)
	if err != nil {
		return "", fmt.Errorf("admin: read register_mode: %w", err)
	}
	return auth.ParseRegisterMode(v)
}

// KeyRPM returns the per-key RPM default of design 5.4 for keys whose own
// rate_limit_rpm is unset (fallback 60).
func (r *Reader) KeyRPM(ctx context.Context) int {
	return r.intSetting(ctx, SettingKeyRPM, DefaultKeyRPMSetting)
}

// KeyConcurrency returns the per-key concurrency default (fallback 5).
func (r *Reader) KeyConcurrency(ctx context.Context) int {
	return r.intSetting(ctx, SettingKeyConcurrency, DefaultKeyConcurrencySetting)
}

// LoginFailThreshold returns the login-lockout threshold of design 3.5
// (fallback 5 — the same value auth.DefaultFailThreshold pins).
func (r *Reader) LoginFailThreshold(ctx context.Context) int {
	return r.intSetting(ctx, SettingLoginFailThreshold, DefaultLoginFailThreshold)
}

// ChannelFailRatePct returns the health-inspection trip threshold of design
// 3.8 (fallback 50).
func (r *Reader) ChannelFailRatePct(ctx context.Context) int {
	return r.intSetting(ctx, SettingChannelFailRatePct, DefaultChannelFailRatePct)
}

// ChannelProbeSamples returns the minimum breaker samples a trip needs
// (fallback 10).
func (r *Reader) ChannelProbeSamples(ctx context.Context) int {
	return r.intSetting(ctx, SettingChannelProbeSamples, DefaultChannelProbeSamples)
}

// NonstreamRetries returns the non-stream retry budget of design 3.2
// (fallback 3).
func (r *Reader) NonstreamRetries(ctx context.Context) int {
	return r.intSetting(ctx, SettingNonstreamRetries, DefaultNonstreamRetries)
}

// intSetting parses key as a positive integer with the ArrearsBlock fallback
// contract: unset, unreadable (Redis down AND database down) or malformed
// values degrade to def instead of failing the runtime path being tuned — a
// settings hiccup must never take the gateway or a scheduler tick with it.
// Values are validated on write (settingsSpec), so the malformed branch only
// fires on out-of-band database edits.
func (r *Reader) intSetting(ctx context.Context, key string, def int) int {
	v, err := r.Get(ctx, key)
	if err != nil {
		return def
	}
	n, perr := strconv.Atoi(strings.TrimSpace(v))
	if perr != nil || n <= 0 {
		return def
	}
	return n
}

// Get returns one setting: cache → database → ("", err).
func (r *Reader) Get(ctx context.Context, key string) (string, error) {
	if r.cache != nil {
		if raw, err := r.cache.HGet(ctx, settingsCacheKey, key).Result(); err == nil {
			return raw, nil
		}
	}
	value, err := r.repo.Get(ctx, key)
	if err != nil {
		return "", err
	}
	if r.cache != nil {
		// Refresh the snapshot field; a failed write just shortens the cache.
		pipe := r.cache.TxPipeline()
		pipe.HSet(ctx, settingsCacheKey, key, value)
		pipe.Expire(ctx, settingsCacheKey, settingsCacheTTL)
		_, _ = pipe.Exec(ctx)
	}
	return value, nil
}

// mustJSON serializes audit detail; a marshal failure yields nil detail —
// the trail row still lands.
func mustJSON(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}
