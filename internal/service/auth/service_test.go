package auth_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/passhash"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/auth"
)

// --- fakes ---------------------------------------------------------------

// fakeStore is an in-memory auth.UserStore. Register mirrors what the real
// repository does with the input it is given (status/signup_source are the
// service's decision), so unit tests can assert on the recorded input.
type fakeStore struct {
	mu sync.Mutex

	registerInput *repo.CreateUserInput
	registerUser  repo.User
	registerErr   error

	users     map[string]repo.User
	byID      map[int64]repo.User
	findErr   error
	findCalls int

	touched  []int64
	touchErr error
	touchAt  time.Time
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		users:   map[string]repo.User{},
		byID:    map[int64]repo.User{},
		touchAt: time.Now().UTC(),
	}
}

func (f *fakeStore) Register(_ context.Context, in repo.CreateUserInput) (repo.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.registerErr != nil {
		return repo.User{}, f.registerErr
	}
	f.registerInput = &in
	u := f.registerUser
	if u.ID == 0 {
		u.ID = 42
	}
	if u.Username == "" {
		u.Username = in.Username
	}
	if u.Status == "" {
		u.Status = in.Status
	}
	if u.SignupSource == "" {
		u.SignupSource = in.SignupSource
	}
	if u.PasswordHash == "" {
		u.PasswordHash = in.PasswordHash
	}
	f.registerUser = u
	return u, nil
}

func (f *fakeStore) FindByUsername(_ context.Context, username string) (repo.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.findCalls++
	if f.findErr != nil {
		return repo.User{}, f.findErr
	}
	u, ok := f.users[username]
	if !ok {
		return repo.User{}, repo.ErrNotFound
	}
	return u, nil
}

func (f *fakeStore) FindByID(_ context.Context, id int64) (repo.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findErr != nil {
		return repo.User{}, f.findErr
	}
	u, ok := f.byID[id]
	if !ok {
		return repo.User{}, repo.ErrNotFound
	}
	return u, nil
}

func (f *fakeStore) TouchLastLogin(_ context.Context, id int64) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.touchErr != nil {
		return time.Time{}, f.touchErr
	}
	f.touched = append(f.touched, id)
	return f.touchAt, nil
}

// fakeFailures implements auth.FailureStore with the same semantics as the
// Redis store (counter per username, reset on success) so the lockout policy
// itself — 5 consecutive failures — is what the tests exercise.
type fakeFailures struct {
	mu sync.Mutex

	counts    map[string]int64
	statusErr error
	incrErr   error
	resetErr  error
	resets    int
}

func newFakeFailures() *fakeFailures {
	return &fakeFailures{counts: map[string]int64{}}
}

func (f *fakeFailures) Status(_ context.Context, username string) (int64, time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusErr != nil {
		return 0, 0, f.statusErr
	}
	return f.counts[username], 0, nil
}

func (f *fakeFailures) RecordFailure(_ context.Context, username string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.incrErr != nil {
		return 0, f.incrErr
	}
	f.counts[username]++
	return f.counts[username], nil
}

func (f *fakeFailures) Reset(_ context.Context, username string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resetErr != nil {
		return f.resetErr
	}
	delete(f.counts, username)
	f.resets++
	return nil
}

func (f *fakeFailures) count(username string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[username]
}

// --- helpers ---------------------------------------------------------------

func newService(store auth.UserStore, failures auth.FailureStore, mode auth.RegisterModeProvider) *auth.Service {
	return auth.New(store, failures, mode, nil)
}

func openMode() auth.RegisterModeProvider {
	return auth.StaticRegisterMode(auth.RegisterModeOpen)
}

func inviteOnlyMode() auth.RegisterModeProvider {
	return auth.StaticRegisterMode(auth.RegisterModeInviteOnly)
}

func closedMode() auth.RegisterModeProvider {
	return auth.StaticRegisterMode(auth.RegisterModeClosed)
}

func validRegisterInput() auth.RegisterInput {
	return auth.RegisterInput{
		Username:   "alice",
		Password:   "s3cret-passphrase",
		Agreed:     true,
		InviteCode: "",
	}
}

// activeUser returns a stored user with a real argon2id hash so login tests
// exercise the same verification path as production.
func activeUser(t *testing.T, status string) repo.User {
	t.Helper()
	hash, err := passhash.Hash("s3cret-passphrase")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	return repo.User{
		ID:           7,
		Username:     "alice",
		PasswordHash: hash,
		Role:         repo.RoleUser,
		Status:       status,
		SignupSource: repo.SourceInvite,
		CreatedAt:    time.Now().UTC(),
	}
}

func wantCode(t *testing.T, err error, code int) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want code %d", code)
	}
	if !apperr.HasCode(err, code) {
		t.Fatalf("error = %v (code mismatch), want code %d", err, code)
	}
}

// --- register: register_mode ---------------------------------------------

func TestRegisterOpenWithoutInviteCreatesPendingUser(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, openMode())

	res, err := svc.Register(context.Background(), validRegisterInput())
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if res.User.Status != repo.StatusPending {
		t.Errorf("status = %q, want pending (no invite code, design 3.5)", res.User.Status)
	}
	if !res.IsPending() {
		t.Error("IsPending() = false, want true")
	}
	if store.registerInput == nil {
		t.Fatal("store.Register not called")
	}
	in := store.registerInput
	if in.SignupSource != repo.SourceOpen {
		t.Errorf("signup_source = %q, want open", in.SignupSource)
	}
	if in.InviteCode != "" {
		t.Errorf("invite_code = %q, want empty", in.InviteCode)
	}
	if in.InvitedBy != nil {
		t.Errorf("invited_by = %v, want nil", in.InvitedBy)
	}
	if !strings.HasPrefix(in.PasswordHash, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Errorf("password_hash = %q, want argon2id PHC hash (design section 6)", in.PasswordHash)
	}
	if in.PasswordHash == "s3cret-passphrase" {
		t.Error("password stored in plaintext")
	}
	if in.AgreedAt.IsZero() {
		t.Error("agreed_at not recorded although agreed = true")
	}
	if in.AgreedVersion == "" {
		t.Error("agreed_version not recorded")
	}
	if in.Status != repo.StatusPending {
		t.Errorf("store input status = %q, want pending", in.Status)
	}
}

func TestRegisterOpenWithInviteCreatesActiveUser(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, openMode())

	in := validRegisterInput()
	in.InviteCode = "INVITE-CODE"
	res, err := svc.Register(context.Background(), in)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if res.User.Status != repo.StatusActive || res.IsPending() {
		t.Errorf("status = %q pending=%v, want active", res.User.Status, res.IsPending())
	}
	if got := store.registerInput.SignupSource; got != repo.SourceInvite {
		t.Errorf("signup_source = %q, want invite", got)
	}
	if got := store.registerInput.InviteCode; got != "INVITE-CODE" {
		t.Errorf("invite_code = %q, want INVITE-CODE", got)
	}
	if got := store.registerInput.Status; got != repo.StatusActive {
		t.Errorf("store input status = %q, want active", got)
	}
}

func TestRegisterInviteOnlyWithoutCodeRejected(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, inviteOnlyMode())

	_, err := svc.Register(context.Background(), validRegisterInput())
	wantCode(t, err, apperr.CodeInviteOnly)
	if store.registerInput != nil {
		t.Error("store.Register called despite missing invite code")
	}
}

func TestRegisterInviteOnlyWithCodeSucceeds(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, inviteOnlyMode())

	in := validRegisterInput()
	in.InviteCode = "ONLY-WAY-IN"
	if _, err := svc.Register(context.Background(), in); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if store.registerInput.SignupSource != repo.SourceInvite {
		t.Errorf("signup_source = %q, want invite", store.registerInput.SignupSource)
	}
}

func TestRegisterClosedRejected(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, closedMode())

	in := validRegisterInput()
	in.InviteCode = "STILL-NOT-ENOUGH"
	_, err := svc.Register(context.Background(), in)
	wantCode(t, err, apperr.CodeRegisterClosed)
	if store.registerInput != nil {
		t.Error("store.Register called although registration is closed")
	}
}

func TestRegisterUnknownModeFailsClosed(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, func(context.Context) (auth.RegisterMode, error) {
		return auth.RegisterMode("weird"), nil
	})

	_, err := svc.Register(context.Background(), validRegisterInput())
	wantCode(t, err, apperr.CodeInternal)
	if store.registerInput != nil {
		t.Error("store.Register called with an unknown register mode")
	}
}

func TestRegisterModeProviderErrorFailsClosed(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, func(context.Context) (auth.RegisterMode, error) {
		return "", errors.New("settings unavailable")
	})

	_, err := svc.Register(context.Background(), validRegisterInput())
	wantCode(t, err, apperr.CodeInternal)
}

func TestRegisterDefaultsToOpenWithoutProvider(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, nil)

	if _, err := svc.Register(context.Background(), validRegisterInput()); err != nil {
		t.Fatalf("Register with nil mode provider: %v", err)
	}
	if store.registerInput.Status != repo.StatusPending {
		t.Errorf("status = %q, want pending (M1 default is open registration)", store.registerInput.Status)
	}
}

// --- register: agreement and parameter validation -------------------------

func TestRegisterRequiresAgreement(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, openMode())

	in := validRegisterInput()
	in.Agreed = false
	_, err := svc.Register(context.Background(), in)
	wantCode(t, err, apperr.CodeMissingParam)
	if store.registerInput != nil {
		t.Error("store.Register called although the agreement was not accepted (design 5.2)")
	}
}

func TestRegisterValidatesRequiredParameters(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*auth.RegisterInput)
	}{
		{"missing username", func(in *auth.RegisterInput) { in.Username = "   " }},
		{"missing password", func(in *auth.RegisterInput) { in.Password = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, failures := newFakeStore(), newFakeFailures()
			svc := newService(store, failures, openMode())

			in := validRegisterInput()
			tt.mutate(&in)
			_, err := svc.Register(context.Background(), in)
			wantCode(t, err, apperr.CodeMissingParam)
			if store.registerInput != nil {
				t.Error("store.Register called with an invalid input")
			}
		})
	}
}

func TestRegisterRejectsUsernameLongerThanColumn(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, openMode())

	in := validRegisterInput()
	in.Username = strings.Repeat("a", 65)
	_, err := svc.Register(context.Background(), in)
	wantCode(t, err, apperr.CodeMissingParam)
	if store.registerInput != nil {
		t.Error("store.Register called with a username longer than varchar(64)")
	}
}

func TestRegisterTrimsUsernameAndAgreementVersion(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := auth.New(store, failures, openMode(), &auth.Config{AgreementVersion: "2026-10-01"})

	in := validRegisterInput()
	in.Username = "  bob  "
	if _, err := svc.Register(context.Background(), in); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got := store.registerInput.Username; got != "bob" {
		t.Errorf("username = %q, want trimmed %q", got, "bob")
	}
	if got := store.registerInput.AgreedVersion; got != "2026-10-01" {
		t.Errorf("agreed_version = %q, want 2026-10-01", got)
	}

	// An explicit input version wins over the configured default.
	in2 := validRegisterInput()
	in2.Username = "carol"
	in2.AgreedVersion = "explicit"
	if _, err := svc.Register(context.Background(), in2); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got := store.registerInput.AgreedVersion; got != "explicit" {
		t.Errorf("agreed_version = %q, want explicit", got)
	}
}

// --- register: store error mapping ---------------------------------------

func TestRegisterMapsInviteExhausted(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	store.registerErr = repo.ErrInviteExhausted
	svc := newService(store, failures, openMode())

	in := validRegisterInput()
	in.InviteCode = "USED-UP"
	_, err := svc.Register(context.Background(), in)
	wantCode(t, err, apperr.CodeInviteExhausted)
}

func TestRegisterMapsDuplicateUsername(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	store.registerErr = repo.ErrUsernameTaken
	svc := newService(store, failures, openMode())

	_, err := svc.Register(context.Background(), validRegisterInput())
	wantCode(t, err, apperr.CodeConflict)
}

func TestRegisterUnknownStoreErrorIsInternal(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	store.registerErr = errors.New("connection reset")
	svc := newService(store, failures, openMode())

	_, err := svc.Register(context.Background(), validRegisterInput())
	wantCode(t, err, apperr.CodeInternal)
	// Internal detail stays log-only: the client message must be generic.
	if apperr.From(err).Message != apperr.MessageInternal {
		t.Errorf("message = %q, want %q", apperr.From(err).Message, apperr.MessageInternal)
	}
}

// --- verify password: success paths --------------------------------------

func TestVerifyPasswordSuccess(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	user := activeUser(t, repo.StatusActive)
	store.users[user.Username] = user
	store.byID[user.ID] = user
	svc := newService(store, failures, openMode())

	got, err := svc.VerifyPassword(context.Background(), "  alice ", "s3cret-passphrase")
	if err != nil {
		t.Fatalf("VerifyPassword: %v", err)
	}
	if got.ID != user.ID || got.Username != "alice" {
		t.Errorf("user = %+v, want the stored record with a trimmed username lookup", got)
	}
	if failures.resets != 1 {
		t.Errorf("failure counter resets = %d, want 1 (reset on success, design 3.5)", failures.resets)
	}
	if len(store.touched) != 1 || store.touched[0] != user.ID {
		t.Errorf("touched = %v, want [%d] (last_login_at update)", store.touched, user.ID)
	}
	if got.LastLoginAt == nil {
		t.Error("LastLoginAt not populated on successful login")
	}
}

func TestVerifyPasswordRejectsMissingParameters(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, openMode())

	if _, err := svc.VerifyPassword(context.Background(), "", "pw"); !apperr.HasCode(err, apperr.CodeMissingParam) {
		t.Errorf("empty username = %v, want 40001", err)
	}
	if _, err := svc.VerifyPassword(context.Background(), "alice", ""); !apperr.HasCode(err, apperr.CodeMissingParam) {
		t.Errorf("empty password = %v, want 40001", err)
	}
	if store.findCalls != 0 {
		t.Errorf("FindByUsername called %d times for invalid input, want 0", store.findCalls)
	}
}

// --- verify password: failure counting and lockout ------------------------

func TestVerifyPasswordCountsConsecutiveFailuresUntilLocked(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	user := activeUser(t, repo.StatusActive)
	store.users[user.Username] = user
	svc := newService(store, failures, openMode())

	ctx := context.Background()
	// Five wrong passwords must be rejected as bad credentials and counted.
	for i := 1; i <= auth.DefaultFailThreshold; i++ {
		if _, err := svc.VerifyPassword(ctx, user.Username, "wrong-password"); !apperr.HasCode(err, apperr.CodeUnauthorized) {
			t.Fatalf("attempt %d = %v, want 40100", i, err)
		}
		if got := failures.count(user.Username); got != int64(i) {
			t.Fatalf("failure count after attempt %d = %d, want %d", i, got, i)
		}
	}

	// Once locked, even the correct password is rejected — before any hash
	// work, so the store is never consulted.
	before := store.findCalls
	if _, err := svc.VerifyPassword(ctx, user.Username, "s3cret-passphrase"); !apperr.HasCode(err, apperr.CodeRateLimited) {
		t.Fatalf("locked attempt = %v, want 42900", err)
	}
	if store.findCalls != before {
		t.Errorf("FindByUsername called %d time(s) while locked, want 0", store.findCalls-before)
	}
}

func TestVerifyPasswordUnknownUserCountsFailure(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, openMode())
	ctx := context.Background()

	for i := 1; i <= auth.DefaultFailThreshold; i++ {
		if _, err := svc.VerifyPassword(ctx, "ghost", "whatever"); !apperr.HasCode(err, apperr.CodeUnauthorized) {
			t.Fatalf("attempt %d = %v, want 40100", i, err)
		}
	}
	// Counting unknown usernames keeps the lockout behaviour identical for
	// existing and non-existing accounts (no user enumeration signal).
	if got := failures.count("ghost"); got != auth.DefaultFailThreshold {
		t.Errorf("failure count for unknown user = %d, want %d", got, auth.DefaultFailThreshold)
	}
	if _, err := svc.VerifyPassword(ctx, "ghost", "whatever"); !apperr.HasCode(err, apperr.CodeRateLimited) {
		t.Errorf("attempt while locked = %v, want 42900", err)
	}
}

func TestVerifyPasswordWrongPasswordCountsFailure(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	user := activeUser(t, repo.StatusActive)
	store.users[user.Username] = user
	svc := newService(store, failures, openMode())

	if _, err := svc.VerifyPassword(context.Background(), user.Username, "nope"); !apperr.HasCode(err, apperr.CodeUnauthorized) {
		t.Fatalf("wrong password = %v, want 40100", err)
	}
	if got := failures.count(user.Username); got != 1 {
		t.Errorf("failure count = %d, want 1", got)
	}
	if len(store.touched) != 0 {
		t.Errorf("last_login_at touched on a failed login: %v", store.touched)
	}
}

func TestVerifyPasswordLockedStoreErrorIsInternal(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	failures.statusErr = errors.New("redis down")
	svc := newService(store, failures, openMode())

	_, err := svc.VerifyPassword(context.Background(), "alice", "pw")
	wantCode(t, err, apperr.CodeInternal)
}

// --- verify password: account status -------------------------------------

func TestVerifyPasswordPendingUserRejected(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	user := activeUser(t, repo.StatusPending)
	store.users[user.Username] = user
	svc := newService(store, failures, openMode())

	_, err := svc.VerifyPassword(context.Background(), user.Username, "s3cret-passphrase")
	wantCode(t, err, apperr.CodeAccountNotReviewed)
	// The password was correct: the counter resets even though no session
	// may be issued yet (design 5.2: pending registration returns no token).
	if failures.resets != 1 {
		t.Errorf("failure counter resets = %d, want 1", failures.resets)
	}
	if len(store.touched) != 0 {
		t.Errorf("last_login_at touched for a pending user: %v", store.touched)
	}
}

func TestVerifyPasswordDisabledUserRejected(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	user := activeUser(t, repo.StatusDisabled)
	store.users[user.Username] = user
	svc := newService(store, failures, openMode())

	_, err := svc.VerifyPassword(context.Background(), user.Username, "s3cret-passphrase")
	wantCode(t, err, apperr.CodeForbidden)
	if len(store.touched) != 0 {
		t.Errorf("last_login_at touched for a disabled user: %v", store.touched)
	}
}

// --- password hashing (shared Task 2 implementation) ----------------------

// TestPasswordHashIsSharedWithSeed proves registration writes the exact hash
// format the `--seed-admin` path (Task 2) produced, so both flows verify
// through one implementation.
func TestPasswordHashIsSharedWithSeed(t *testing.T) {
	store, failures := newFakeStore(), newFakeFailures()
	svc := newService(store, failures, openMode())

	if _, err := svc.Register(context.Background(), validRegisterInput()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	stored := store.registerInput.PasswordHash
	if !passhash.Verify(stored, "s3cret-passphrase") {
		t.Error("stored hash does not verify against the registered password")
	}
	if passhash.Verify(stored, "s3cret-passphras") {
		t.Error("stored hash verifies against a wrong password")
	}
}
