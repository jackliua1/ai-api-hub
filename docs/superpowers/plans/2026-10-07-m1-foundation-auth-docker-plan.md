# M1 Foundation, Authentication, and Docker Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Build the Docker-first M1 foundation: Go service, PostgreSQL/Redis startup, migrations, unified API responses/errors, registration/login/session validation, and platform API Key lifecycle.

**Architecture:** A small Gin service uses `handler → service → repository` layers. PostgreSQL stores users, invites, API keys, and sessions are represented by Redis-backed JWT JTIs. Docker Compose runs PostgreSQL, Redis, the Go gateway, and an Nginx web placeholder; migrations run as an explicit one-shot command before the gateway starts.

**Tech Stack:** Go 1.22+, Gin, pgx/v5, PostgreSQL 16, Redis 7, go-redis/v9, argon2id, golang-jwt/jwt/v5, Docker Compose, Go testing.

## Global Constraints

- All business responses use `{code,message,data}`; handlers must not hand-build error JSON.
- All errors use the shared `internal/apperr` mapping; internal details never reach clients.
- JWT access tokens expire after 24 hours and every request also verifies `session:{jti}` in Redis.
- Passwords use argon2id; API Keys use `crypto/rand`, store only SHA-256 plus a display prefix, and return plaintext only at issuance.
- Every balance mutation must be in the same PostgreSQL transaction as its `transactions` row.
- SQL is parameterized through pgx; no ORM is introduced.
- `docker compose up` must be the normal local startup path; secrets are supplied through `.env`, never committed.
- M1 does not implement the gateway billing path, provider routing, admin UI, or real provider calls.

---

### Task 1: Docker-first repository and Go module skeleton

**Files:**
- Create: `go.mod`
- Create: `cmd/server/main.go`
- Create: `cmd/migrate/main.go`
- Create: `internal/config/config.go`
- Create: `internal/database/database.go`
- Create: `Dockerfile`
- Create: `deploy/docker-compose.yml`
- Create: `deploy/nginx.conf`
- Create: `deploy/.env.example`
- Create: `Makefile`
- Test: `internal/config/config_test.go`

**Interfaces:**
- `config.Load() (config.Config, error)` reads `DATABASE_URL`, `REDIS_ADDR`, `JWT_SECRET`, `ENCRYPT_KEY`, `PORT`, `ADMIN_USERNAME`, and `ADMIN_PASSWORD`.
- `database.Open(ctx, databaseURL) (*pgxpool.Pool, error)` opens a PostgreSQL pool; `database.OpenRedis(ctx, addr) (*redis.Client, error)` opens Redis.
- `cmd/migrate` accepts `--seed-admin` and is idempotent.

- [ ] Write tests asserting missing `DATABASE_URL`/`JWT_SECRET` fails and valid environment values load with the default port `8080`.
- [ ] Run `go test ./internal/config/...`; verify the new tests fail because the package does not exist.
- [ ] Add the module and minimal config/database packages with explicit required-variable validation and `context`-aware ping helpers.
- [ ] Add a multi-stage Dockerfile: `golang:1.22` builder, `debian:bookworm-slim` runtime, non-root `app` user, binary at `/app/server`.
- [ ] Add Compose services `postgres:16-alpine`, `redis:7-alpine`, `gateway`, `migrate`, and `web:nginx:alpine`; add healthchecks and `depends_on: condition: service_healthy`.
- [ ] Add Nginx routes for `/api/` and `/healthz` to gateway, with a static placeholder for `/`.
- [ ] Add `make test`, `make lint`, `make build`, `make migrate`, and `make compose-up` commands.
- [ ] Run `go test ./...`, `docker compose -f deploy/docker-compose.yml config`; verify both pass.
- [ ] Commit: `chore: bootstrap dockerized go service`.

### Task 2: Migration framework and M1 database schema

**Files:**
- Create: `migrations/0001_init.sql`
- Create: `internal/database/migrate.go`
- Modify: `cmd/migrate/main.go`
- Create: `internal/database/migrate_test.go`

**Interfaces:**
- `database.RunMigrations(ctx, pool, fs.FS) error` applies numbered migrations once using a `schema_migrations` table.
- Tables: `users`, `invites`, `api_keys`, and `transactions`; foreign keys and required indexes match design sections 4.1–4.3 and 4.8.

- [ ] Write an integration test that runs migration twice and asserts the second run is a no-op.
- [ ] Run the test against the Compose PostgreSQL service; verify it fails before migration code exists.
- [ ] Add `0001_init.sql` with numeric balance precision, `CHECK (balance >= 0)`, statuses, timestamps, unique usernames/emails/key hashes/invite codes, and transaction indexes.
- [ ] Implement migration discovery in lexical filename order and transactional execution per migration.
- [ ] Add `--seed-admin`: insert an argon2id-hashed admin only when the configured username is absent; never use a default password.
- [ ] Run `docker compose run --rm migrate`; then query migration state with `docker compose exec postgres psql` and verify one applied version.
- [ ] Commit: `feat: add m1 database migrations`.

### Task 3: Unified errors, response envelopes, and request IDs

**Files:**
- Create: `internal/apperr/error.go`
- Create: `internal/apperr/codes.go`
- Create: `internal/httpx/respond.go`
- Create: `internal/middleware/request_id.go`
- Create: `internal/middleware/recovery.go`
- Create: `internal/httpx/respond_test.go`

**Interfaces:**
- `apperr.Error{Code, HTTPStatus, Message, OpenAIType}` implements `error`.
- `httpx.OK(c, data)` writes `{"code":0,"message":"ok","data":...}`.
- `httpx.Error(c, err)` maps all errors to the business envelope and safe HTTP status.
- Request middleware generates or validates a bounded `X-Request-Id`, writes it to the response, and stores it in Gin context.

- [ ] Write table-driven tests for 40001, 40100, 40200, 40301–40304, 40401, 40901–40903, 42900, and 50000 response status/body pairs.
- [ ] Run the tests and verify failure before implementation.
- [ ] Implement the error table and `errors.As` mapping; unknown errors become 50000 with a generic message.
- [ ] Implement response helpers and panic recovery; log stack details with `slog`, never return them.
- [ ] Add a test proving a supplied request ID is echoed and an absent one is generated.
- [ ] Run `go test ./internal/apperr/... ./internal/httpx/... ./internal/middleware/...` and commit `feat: add unified api errors and request ids`.

### Task 4: Repository and service for registration and login

**Files:**
- Create: `internal/repo/user.go`
- Create: `internal/repo/invite.go`
- Create: `internal/service/auth/password.go`
- Create: `internal/service/auth/service.go`
- Create: `internal/service/auth/service_test.go`

**Interfaces:**
- `UserRepository.Create(ctx, tx, input) (User, error)` creates a user and optional invite consumption in one transaction.
- `UserRepository.FindByUsername(ctx, username) (User, error)` and `FindByID(ctx, id) (User, error)` return domain records.
- `AuthService.Register(ctx, RegisterInput) (RegisterResult, error)` enforces `register_mode`, agreement, invite atomicity, and active/pending status.
- `AuthService.VerifyPassword(ctx, username, password) (User, error)` verifies argon2id and applies Redis-backed five-failure/15-minute lockout.

- [ ] Write unit tests for open registration with/without invite, invite-only without invite (40304), closed registration (40303), missing agreement (40001), and pending users.
- [ ] Write an integration test proving two concurrent registrations cannot exceed `invites.max_uses`.
- [ ] Run tests and verify they fail before service/repository code exists.
- [ ] Implement argon2id parameters from section 6 and constant-time password verification.
- [ ] Implement registration in one DB transaction: invite `UPDATE ... WHERE status='active' AND used_count < max_uses`, then user insert with `signup_source` and agreement fields.
- [ ] Implement login failure counters keyed by username, lockout TTL, and reset-on-success.
- [ ] Run `go test -race ./internal/service/auth/... ./internal/repo/...`; commit `feat: implement registration and password authentication`.

### Task 5: JWT sessions and authentication middleware

**Files:**
- Create: `internal/service/auth/token.go`
- Create: `internal/middleware/auth.go`
- Create: `internal/service/auth/token_test.go`
- Modify: `internal/service/auth/service.go`

**Interfaces:**
- `TokenService.Issue(userID int64, role string) (token string, jti string, expiresAt time.Time, error)`.
- `TokenService.Parse(token string) (Claims, error)` validates signature, issuer, expiry, and required `uid`, `role`, `jti` claims.
- `SessionStore.Create(ctx, uid, jti, ttl) error`, `Exists(ctx, jti) (bool,error)`, `Delete(ctx,jti) error`, and `DeleteAll(ctx,uid) error`.
- Middleware sets authenticated user claims in Gin context and rejects missing/invalid/evicted sessions with 40100.

- [ ] Write tests for valid token, expired token, wrong secret, missing JTI, deleted session, and logout invalidation.
- [ ] Implement HS256 with 24-hour expiry and Redis `session:{jti}` plus `sessions:{uid}` membership.
- [ ] Add logout and password-change session invalidation methods; password change must delete all user sessions.
- [ ] Add middleware tests using a fake session store.
- [ ] Run `go test -race ./internal/service/auth/... ./internal/middleware/...` and commit `feat: add redis-backed jwt sessions`.

### Task 6: API Key issuance, listing, update, and revocation

**Files:**
- Create: `internal/repo/apikey.go`
- Create: `internal/service/apikey/service.go`
- Create: `internal/service/apikey/service_test.go`
- Create: `internal/handler/user/keys.go`

**Interfaces:**
- `APIKeyService.Issue(ctx, userID, IssueInput) (APIKey, plaintext string, error)` returns plaintext exactly once.
- `APIKeyService.List(ctx, userID, page, pageSize) (Page[APIKey], error)` never returns plaintext.
- `APIKeyService.Update(ctx, userID, keyID, UpdateInput) error` validates limits and ownership.
- `APIKeyService.Revoke(ctx, userID, keyID) error` sets `status=revoked`; it never deletes the row.

- [ ] Write tests proving generated keys have `sk-` prefix, hashes are stored, plaintext is absent from list/update responses, and revoked rows remain.
- [ ] Implement 48 random hex bytes using `crypto/rand`, SHA-256 lookup hash, prefix storage, and ownership predicates in every query.
- [ ] Add nullable limit fields: concurrency, RPM, daily spend, allowed models, IP whitelist, expiry; do not implement gateway enforcement in M1.
- [ ] Add `/api/user/keys` GET/POST and `/api/user/keys/:id` PUT/DELETE routes through the unified response helpers.
- [ ] Run `go test -race ./internal/service/apikey/... ./internal/handler/user/...`; commit `feat: add platform api key lifecycle`.

### Task 7: Auth HTTP routes and profile DTO contract

**Files:**
- Create: `internal/handler/auth.go`
- Create: `internal/handler/user/profile.go`
- Create: `internal/contract/user.go`
- Create: `internal/router/router.go`
- Create: `internal/handler/handler_test.go`
- Modify: `cmd/server/main.go`

**Interfaces:**
- Routes: `POST /api/auth/register`, `POST /api/auth/login`, `POST /api/auth/logout`, `GET /api/user/profile`, `PUT /api/user/password`, `GET/POST /api/user/keys`, `PUT/DELETE /api/user/keys/:id`.
- `contract.UserProfile` uses exact shared names: `id, username, role, status, balance, email, last_login_at, created_at`; profile-only derived fields are included as nullable/explicit values.
- Active login/register returns `{token,user}`; pending register returns `{user}` without token.

- [ ] Write `httptest` tests for the full register → login → profile → key issue → logout flow, including response envelopes and `X-Request-Id`.
- [ ] Implement request validation, JSON decoding limits, route wiring, and same profile serializer for login/register/profile.
- [ ] Ensure unauthorized profile/key routes return 40100 and disabled/pending users are rejected.
- [ ] Add a basic `/healthz` route that checks DB and Redis and `/readyz` that reports migration readiness.
- [ ] Run `go test ./...`; run the service in Compose and verify with curl requests.
- [ ] Commit `feat: expose m1 auth and key api`.

### Task 8: M1 Docker acceptance and CI quality gates

**Files:**
- Create: `.dockerignore`
- Create: `.github/workflows/ci.yml`
- Modify: `Makefile`
- Create: `docs/superpowers/plans/m1-acceptance.md`

- [ ] Add `.dockerignore` excluding `.git`, `tmp`, `web/node_modules`, local env files, and test artifacts.
- [ ] Add CI steps for `gofmt -l`, `go vet ./...`, `go test -race ./...`, and `go build ./...`.
- [ ] Add Compose acceptance commands: `docker compose ... up -d postgres redis`, `run --rm migrate`, `up -d gateway web`, then curl `/healthz` and `/readyz`.
- [ ] Verify seeded admin login, pending/open registration behavior, JWT logout invalidation, and one-time plaintext Key issuance against the running containers.
- [ ] Run `docker compose ... down` without deleting volumes; confirm no source or secret files were changed.
- [ ] Commit `test: add m1 docker acceptance and ci gates`.

## Self-review checklist

- M1 tasks cover Docker startup, migrations, unified errors, request IDs, registration, invite atomicity, argon2id login lockout, JWT session eviction, profile DTO reuse, and API Key lifecycle.
- Billing, providers, admin operations, and Vue screens are intentionally outside M1 and belong to M2/M3.
- Every balance mutation path is constrained to transaction-backed repository methods; M1 has no balance mutation endpoint except the future admin path.
- No plaintext API Key is returned by list/detail/update methods.
- No task depends on an undefined function or external service beyond the declared Compose dependencies.
