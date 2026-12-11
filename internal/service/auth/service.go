// Package auth implements registration and password login for M1 (plan Task
// 4): register_mode enforcement (open / invite_only / closed), the agreement
// trail, signup_source and active/pending activation rules, atomic invite
// consumption delegated to the repository, and Redis-backed lockout after
// five consecutive failed logins (design sections 3.5 and 5.2).
//
// JWT issuance, Redis sessions and their invalidation paths (login / logout
// / kick / password change) live in token.go (plan Task 5); HTTP handlers
// are Task 7.
package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
)

// DefaultAgreementVersion is recorded in users.agreed_version when the caller
// does not supply one. It stands in for the settings-table value of design
// section 4.10 until that table lands; compliance audits compare it against
// the published agreement text.
const DefaultAgreementVersion = "v1"

// RegisterMode is settings.register_mode (design section 4.10).
type RegisterMode string

const (
	// RegisterModeOpen lets anyone sign up: with an invite code the account
	// activates immediately, without one it waits in review (pending).
	RegisterModeOpen RegisterMode = "open"
	// RegisterModeInviteOnly rejects registrations without a valid invite
	// code with 40304.
	RegisterModeInviteOnly RegisterMode = "invite_only"
	// RegisterModeClosed rejects all registrations with 40303.
	RegisterModeClosed RegisterMode = "closed"
)

// ParseRegisterMode validates a raw settings value.
func ParseRegisterMode(raw string) (RegisterMode, error) {
	switch strings.TrimSpace(raw) {
	case string(RegisterModeOpen):
		return RegisterModeOpen, nil
	case string(RegisterModeInviteOnly):
		return RegisterModeInviteOnly, nil
	case string(RegisterModeClosed):
		return RegisterModeClosed, nil
	default:
		return "", fmt.Errorf("auth: unknown register mode %q", raw)
	}
}

// RegisterModeProvider returns the current registration mode. It is a
// per-request lookup because an administrator can change the setting at any
// time; a nil provider means M1's static default (open) until the settings
// table is wired up.
type RegisterModeProvider func(ctx context.Context) (RegisterMode, error)

// StaticRegisterMode returns a provider pinned to one mode, for callers that
// have no settings source yet.
func StaticRegisterMode(mode RegisterMode) RegisterModeProvider {
	return func(context.Context) (RegisterMode, error) {
		return ParseRegisterMode(string(mode))
	}
}

// UserStore is the persistence the auth service needs. The concrete
// implementation is repo.UserRepository; unit tests substitute a fake.
type UserStore interface {
	Register(ctx context.Context, in repo.CreateUserInput) (repo.User, error)
	FindByUsername(ctx context.Context, username string) (repo.User, error)
	FindByID(ctx context.Context, id int64) (repo.User, error)
	TouchLastLogin(ctx context.Context, id int64) (time.Time, error)
	// UpdatePassword replaces the stored argon2id hash (password change,
	// plan Task 7: PUT /api/user/password).
	UpdatePassword(ctx context.Context, id int64, passwordHash string) error
}

// SessionRevoker invalidates every live session of one user. *TokenService
// implements it; declaring the narrow interface here (instead of depending on
// the concrete type) keeps Service and TokenService decoupled — both live in
// this package, but one must not construct the other.
type SessionRevoker interface {
	RevokeAllSessions(ctx context.Context, userID int64) error
}

// RegisterInput is the validated registration request (design section 5.2:
// username + password + optional invite code + agreement checkbox).
type RegisterInput struct {
	Username      string
	Password      string
	InviteCode    string // optional
	Agreed        bool   // mandatory: users.agreed_at / agreed_version audit trail
	AgreedVersion string // optional; falls back to the service configuration
}

// RegisterResult reports what happened so Task 7 can decide whether to issue
// a token: an active account logs in immediately, a pending one does not
// (design section 5.2: pending registration returns {user} without a token).
type RegisterResult struct {
	User repo.User
}

// IsPending reports whether the new account still waits for admin review.
func (r RegisterResult) IsPending() bool {
	return r.User.Status == repo.StatusPending
}

// Config carries the tunables that design section 4.10 keeps in the settings
// table (login lockout threshold, agreement version). The zero value selects
// the M1 defaults.
type Config struct {
	// FailThreshold is the number of consecutive failed logins that locks a
	// username. <=0 selects DefaultFailThreshold (5). Ignored when
	// FailThresholdFn is set.
	FailThreshold int
	// FailThresholdFn reads login_fail_threshold per login verification (M3:
	// the settings-table value, cached ~30s by the admin Reader, so one call
	// per attempt is negligible next to an argon2id hash). A returned value
	// <=0 selects DefaultFailThreshold — same fallback as the static field.
	// nil keeps the static FailThreshold, which is what every pre-M3 test
	// constructs with.
	FailThresholdFn func(ctx context.Context) int
	// AgreementVersion is recorded when RegisterInput.AgreedVersion is empty.
	// Blank selects DefaultAgreementVersion.
	AgreementVersion string
	// Sessions revokes every session of a user after a password change
	// (design 3.5 改密). nil fails closed: ChangePassword reports 50000
	// instead of rotating the credential while leaving old sessions alive.
	Sessions SessionRevoker
}

// Service validates registration and login.
type Service struct {
	store            UserStore
	failures         FailureStore
	mode             RegisterModeProvider
	failThreshold    func(ctx context.Context) int
	agreementVersion string
	sessions         SessionRevoker
}

// New builds the service. store and failures must not be nil (registration
// only needs store, login needs both); mode may be nil and then defaults to
// open registration; cfg may be nil.
func New(store UserStore, failures FailureStore, mode RegisterModeProvider, cfg *Config) *Service {
	// The threshold resolves per attempt: a settings-backed function when
	// wired, otherwise the static field (or the default) frozen here.
	s := &Service{
		store:            store,
		failures:         failures,
		mode:             mode,
		failThreshold:    staticFailThreshold(DefaultFailThreshold),
		agreementVersion: DefaultAgreementVersion,
	}
	if cfg != nil {
		if cfg.FailThresholdFn != nil {
			s.failThreshold = cfg.FailThresholdFn
		} else if cfg.FailThreshold > 0 {
			s.failThreshold = staticFailThreshold(cfg.FailThreshold)
		}
		if v := strings.TrimSpace(cfg.AgreementVersion); v != "" {
			s.agreementVersion = v
		}
		s.sessions = cfg.Sessions
	}
	return s
}

// staticFailThreshold pins one value; the <=0 guard lives at the read site so
// a settings function and a static value share the same fallback.
func staticFailThreshold(n int) func(context.Context) int {
	return func(context.Context) int { return n }
}

// threshold resolves the effective lockout threshold for one verification.
// A reader that fails or answers <=0 degrades to the design default: an
// unreadable setting must never disable (0) or infinitely tighten (negative)
// the lockout.
func (s *Service) threshold(ctx context.Context) int {
	n := s.failThreshold(ctx)
	if n <= 0 {
		return DefaultFailThreshold
	}
	return n
}

// Register creates an account according to settings.register_mode.
//
// Validation order: request parameters (40001), then the registration mode
// (40303 / 40304), then the invite code is consumed atomically together with
// the user insert inside repo.UserRepository.Register. The account is
// active + signup_source=invite when a code was consumed, pending + open
// otherwise; the initial balance is 0 (design section 3.5).
func (s *Service) Register(ctx context.Context, in RegisterInput) (RegisterResult, error) {
	username := strings.TrimSpace(in.Username)
	inviteCode := strings.TrimSpace(in.InviteCode)

	if err := s.validateRegisterParams(username, in); err != nil {
		return RegisterResult{}, err
	}

	mode, err := s.registerMode(ctx)
	if err != nil {
		return RegisterResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	switch mode {
	case RegisterModeClosed:
		return RegisterResult{}, apperr.New(apperr.CodeRegisterClosed).
			WithCause(errors.New("registration is closed"))
	case RegisterModeInviteOnly:
		if inviteCode == "" {
			return RegisterResult{}, apperr.New(apperr.CodeInviteOnly).
				WithCause(errors.New("invite_only mode without invite code"))
		}
	case RegisterModeOpen:
		// invite code optional
	default:
		return RegisterResult{}, apperr.New(apperr.CodeInternal).
			WithCause(fmt.Errorf("unhandled register mode %q", mode))
	}

	hash, err := hashPassword(in.Password)
	if err != nil {
		return RegisterResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	// Design section 3.5: an invite activates the account, an invite-less
	// signup waits for admin review; signup_source freezes which path was
	// taken so the admin user list can report it (design section 4.1).
	status, source := repo.StatusPending, repo.SourceOpen
	if inviteCode != "" {
		status, source = repo.StatusActive, repo.SourceInvite
	}

	agreedVersion := strings.TrimSpace(in.AgreedVersion)
	if agreedVersion == "" {
		agreedVersion = s.agreementVersion
	}

	user, err := s.store.Register(ctx, repo.CreateUserInput{
		Username:      username,
		PasswordHash:  hash,
		Status:        status,
		SignupSource:  source,
		InviteCode:    inviteCode,
		AgreedAt:      time.Now().UTC(),
		AgreedVersion: agreedVersion,
	})
	switch {
	case errors.Is(err, repo.ErrInviteExhausted):
		return RegisterResult{}, apperr.New(apperr.CodeInviteExhausted).WithCause(err)
	case errors.Is(err, repo.ErrUsernameTaken):
		return RegisterResult{}, apperr.New(apperr.CodeConflict).
			WithMessage("用户名已存在").WithCause(err)
	case err != nil:
		return RegisterResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return RegisterResult{User: user}, nil
}

// validateRegisterParams enforces the mandatory fields of design section 5.2:
// username, password, and — above all — the agreement checkbox, which is a
// compliance precondition (未勾选不得注册).
func (s *Service) validateRegisterParams(username string, in RegisterInput) error {
	switch {
	case username == "":
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：username").WithCause(errors.New("username is empty"))
	case len(username) > repo.UsernameColumnLimit:
		return apperr.New(apperr.CodeMissingParam).
			WithMessage(fmt.Sprintf("用户名最长 %d 个字符", repo.UsernameColumnLimit)).
			WithCause(fmt.Errorf("username is %d bytes", len(username)))
	case in.Password == "":
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：password").WithCause(errors.New("password is empty"))
	case !in.Agreed:
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：agreed").WithCause(errors.New("registration agreement not accepted"))
	}
	return nil
}

// registerMode resolves the current register_mode; an unset provider means
// M1's open default, and any unknown or unreadable value fails closed as an
// internal error rather than guessing.
func (s *Service) registerMode(ctx context.Context) (RegisterMode, error) {
	if s.mode == nil {
		return RegisterModeOpen, nil
	}
	return s.mode(ctx) // ParseRegisterMode inside validates the value
}

// VerifyPassword authenticates username/password for the login flow (design
// section 3.5).
//
// Order of checks: the Redis failure counter first (a locked username is
// rejected with 42900 before any hash work), then the credential itself
// (40100 for unknown users and wrong passwords alike, so responses do not
// reveal which usernames exist), then the account status (40302 pending,
// 40300 disabled). Five consecutive failures lock the username for 15
// minutes; a correct password clears the counter even when the account is
// not yet allowed in, while last_login_at is only stamped for an active
// account that may actually use the product.
func (s *Service) VerifyPassword(ctx context.Context, username, password string) (repo.User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return repo.User{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：username").WithCause(errors.New("username is empty"))
	}
	if password == "" {
		return repo.User{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：password").WithCause(errors.New("password is empty"))
	}
	if s.store == nil || s.failures == nil {
		return repo.User{}, apperr.New(apperr.CodeInternal).
			WithCause(errors.New("auth: service constructed without store/failure store"))
	}

	count, remaining, err := s.failures.Status(ctx, username)
	if err != nil {
		return repo.User{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	// The threshold is read per attempt (design 4.10 keeps it in settings):
	// an administrator lowering it unlocks already-counted users on the very
	// next try, raising it re-locks without a restart.
	if count >= int64(s.threshold(ctx)) {
		return repo.User{}, apperr.New(apperr.CodeRateLimited).
			WithCause(fmt.Errorf("login locked: %d consecutive failures, %s remaining", count, remaining))
	}

	user, err := s.store.FindByUsername(ctx, username)
	if errors.Is(err, repo.ErrNotFound) {
		// Counting unknown usernames keeps the lockout response identical for
		// existing and non-existing accounts (no enumeration signal).
		if _, ferr := s.failures.RecordFailure(ctx, username); ferr != nil {
			return repo.User{}, apperr.New(apperr.CodeInternal).WithCause(ferr)
		}
		return repo.User{}, apperr.New(apperr.CodeUnauthorized).
			WithCause(errors.New("unknown username"))
	}
	if err != nil {
		return repo.User{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	if !passwordMatches(user.PasswordHash, password) {
		if _, ferr := s.failures.RecordFailure(ctx, username); ferr != nil {
			return repo.User{}, apperr.New(apperr.CodeInternal).WithCause(ferr)
		}
		return repo.User{}, apperr.New(apperr.CodeUnauthorized).
			WithCause(errors.New("password mismatch"))
	}

	// The credential is correct: the failure window closes here.
	if err := s.failures.Reset(ctx, username); err != nil {
		return repo.User{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	switch user.Status {
	case repo.StatusActive:
		at, err := s.store.TouchLastLogin(ctx, user.ID)
		if err != nil {
			return repo.User{}, apperr.New(apperr.CodeInternal).WithCause(err)
		}
		user.LastLoginAt = &at
		return user, nil
	case repo.StatusPending:
		return repo.User{}, apperr.New(apperr.CodeAccountNotReviewed).
			WithCause(errors.New("account is pending review"))
	case repo.StatusDisabled:
		return repo.User{}, apperr.New(apperr.CodeForbidden).
			WithMessage("账号已禁用").WithCause(errors.New("account is disabled"))
	default:
		return repo.User{}, apperr.New(apperr.CodeInternal).
			WithCause(fmt.Errorf("unknown user status %q", user.Status))
	}
}

// Profile loads the current record of one authenticated user for the profile
// DTO (design section 5.2: GET /api/user/profile). The session proves the
// user existed at login; a row that has since vanished means the session is
// stale, which is 40100 so the client re-authenticates instead of rendering
// a zero-valued account.
func (s *Service) Profile(ctx context.Context, userID int64) (repo.User, error) {
	if s.store == nil {
		return repo.User{}, apperr.New(apperr.CodeInternal).
			WithCause(errors.New("auth: service constructed without store"))
	}
	if userID <= 0 {
		return repo.User{}, apperr.New(apperr.CodeUnauthorized).
			WithCause(fmt.Errorf("auth: profile without an authenticated uid (%d)", userID))
	}
	user, err := s.store.FindByID(ctx, userID)
	if errors.Is(err, repo.ErrNotFound) {
		return repo.User{}, apperr.New(apperr.CodeUnauthorized).WithCause(err)
	}
	if err != nil {
		return repo.User{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return user, nil
}

// ChangePassword rotates one user's credential (design section 5.2: PUT
// /api/user/password 校验旧密码，成功后该用户全部会话失效).
//
// Order of operations is the security argument of this method: the old
// password must match (40100 旧密码错误), the new hash must land in the
// database, and only then are all sessions revoked — including the device
// that issued the change, so a stolen session cannot outlive a credential
// rotation. The revoker is checked for nil before anything is written: a
// rotation that cannot kick the old sessions must not happen at all.
func (s *Service) ChangePassword(ctx context.Context, userID int64, oldPassword, newPassword string) error {
	if s.store == nil || s.sessions == nil {
		return apperr.New(apperr.CodeInternal).
			WithCause(errors.New("auth: password change needs store and session revoker"))
	}
	if userID <= 0 {
		return apperr.New(apperr.CodeUnauthorized).
			WithCause(fmt.Errorf("auth: password change without an authenticated uid (%d)", userID))
	}
	if oldPassword == "" {
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：old_password").WithCause(errors.New("old_password is empty"))
	}
	if newPassword == "" {
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：new_password").WithCause(errors.New("new_password is empty"))
	}

	user, err := s.store.FindByID(ctx, userID)
	switch {
	case errors.Is(err, repo.ErrNotFound):
		return apperr.New(apperr.CodeUnauthorized).WithCause(err)
	case err != nil:
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	// No failure counting here: the lockout of VerifyPassword defends the
	// unauthenticated login path, while this one already sits behind a live
	// session — an attacker there does not need to guess passwords.
	if !passwordMatches(user.PasswordHash, oldPassword) {
		return apperr.New(apperr.CodeUnauthorized).
			WithMessage("旧密码错误").WithCause(errors.New("old password mismatch"))
	}

	hash, err := hashPassword(newPassword)
	if err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if err := s.store.UpdatePassword(ctx, userID, hash); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return apperr.New(apperr.CodeUnauthorized).WithCause(err)
		}
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}

	// The credential is rotated: every live session dies now. A revocation
	// failure is a server-side event (the password itself is already
	// changed); the client sees 50000 and simply logs in again.
	if err := s.sessions.RevokeAllSessions(ctx, userID); err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return nil
}
