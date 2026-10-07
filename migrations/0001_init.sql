-- M1 initial schema: users, invites, api_keys, transactions.
-- Field lists, constraints, and indexes follow the design document sections
-- 4.1 (users), 4.2 (api_keys), 4.3 (invites), and 4.8 (transactions).
--
-- Applied exactly once by cmd/migrate through
-- internal/database.RunMigrations, which records the version `0001_init`
-- in schema_migrations. DDL runs inside one transaction per file.

CREATE TABLE users (
    id             bigserial     PRIMARY KEY,
    username       varchar(64)   NOT NULL,
    password_hash  text          NOT NULL,                       -- argon2id PHC string (design section 6)
    role           varchar(16)   NOT NULL DEFAULT 'user',        -- user / admin
    status         varchar(16)   NOT NULL DEFAULT 'pending',     -- pending / active / disabled
    balance        numeric(18,6) NOT NULL DEFAULT 0,
    invited_by     bigint        NULL,                           -- inviter (owner of the invite code used at signup)
    signup_source  varchar(16)   NOT NULL DEFAULT 'open',        -- open / invite / admin / seed
    email          varchar(128)  NULL,                           -- optional contact (no mail delivery in phase 1)
    agreed_at      timestamptz   NULL,                           -- registration agreement audit trail
    agreed_version varchar(32)   NULL,
    remark         text          NULL,                           -- admin note
    last_login_at  timestamptz   NULL,
    created_at     timestamptz   NOT NULL DEFAULT now(),
    updated_at     timestamptz   NOT NULL DEFAULT now(),
    CONSTRAINT users_username_key      UNIQUE (username),
    CONSTRAINT users_email_key         UNIQUE (email),
    CONSTRAINT users_balance_check     CHECK (balance >= 0),
    CONSTRAINT users_role_check        CHECK (role IN ('user', 'admin')),
    CONSTRAINT users_status_check      CHECK (status IN ('pending', 'active', 'disabled')),
    CONSTRAINT users_signup_source_check CHECK (signup_source IN ('open', 'invite', 'admin', 'seed')),
    -- Self-reference: deleting an inviter clears the pointer instead of
    -- cascading to the invited accounts.
    CONSTRAINT users_invited_by_fkey   FOREIGN KEY (invited_by) REFERENCES users (id) ON DELETE SET NULL
);

-- Design 4.1: index on status (admin user list filters).
CREATE INDEX idx_users_status ON users (status);

CREATE TABLE invites (
    id         bigserial    PRIMARY KEY,
    code       varchar(32)  NOT NULL,
    max_uses   integer      NOT NULL DEFAULT 1,
    used_count integer      NOT NULL DEFAULT 0,
    status     varchar(16)  NOT NULL DEFAULT 'active',           -- active / disabled
    created_by bigint       NOT NULL,                            -- usually an admin
    created_at timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT invites_code_key        UNIQUE (code),
    CONSTRAINT invites_status_check    CHECK (status IN ('active', 'disabled')),
    CONSTRAINT invites_max_uses_check  CHECK (max_uses > 0),
    CONSTRAINT invites_used_count_check CHECK (used_count >= 0),
    -- Invite codes must outlive admin account edits; user rows holding
    -- invites are never deleted in M1-M3.
    CONSTRAINT invites_created_by_fkey FOREIGN KEY (created_by) REFERENCES users (id) ON DELETE RESTRICT
);

CREATE TABLE api_keys (
    id                bigserial      PRIMARY KEY,
    user_id           bigint         NOT NULL,
    name              varchar(64)    NULL,                       -- display label
    key_prefix        varchar(12)    NOT NULL,                   -- e.g. `sk-ab12cd`, shown in lists
    key_hash          varchar(64)    NOT NULL,                   -- SHA-256 hex of the full key; plaintext is never stored
    status            varchar(16)    NOT NULL DEFAULT 'enabled', -- enabled / disabled / revoked (row kept, never deleted)
    concurrency_limit integer        NULL,                       -- NULL = global default
    rate_limit_rpm    integer        NULL,                       -- NULL = global default
    daily_spend_limit numeric(18,6)  NULL,                       -- yuan; NULL = unlimited
    allowed_models    jsonb          NULL,                       -- model allow-list; NULL = all on-sale models
    ip_whitelist      jsonb          NULL,                       -- source IP/CIDR allow-list; NULL = unlimited
    expires_at        timestamptz    NULL,                       -- NULL = no expiry
    last_used_at      timestamptz    NULL,
    created_at        timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT api_keys_key_hash_key UNIQUE (key_hash),
    CONSTRAINT api_keys_status_check CHECK (status IN ('enabled', 'disabled', 'revoked')),
    CONSTRAINT api_keys_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE RESTRICT,
    CONSTRAINT api_keys_daily_spend_limit_check CHECK (daily_spend_limit IS NULL OR daily_spend_limit >= 0),
    CONSTRAINT api_keys_concurrency_limit_check CHECK (concurrency_limit IS NULL OR concurrency_limit > 0),
    CONSTRAINT api_keys_rate_limit_rpm_check CHECK (rate_limit_rpm IS NULL OR rate_limit_rpm > 0)
);

-- Task 6 lists keys per user; revoked rows stay in the table for attribution.
CREATE INDEX idx_api_keys_user_id ON api_keys (user_id);

CREATE TABLE transactions (
    id            bigserial      PRIMARY KEY,
    user_id       bigint         NOT NULL,
    order_id      bigint         NULL,                           -- FK added together with the orders table (design 4.7, M2+)
    usage_log_id  bigint         NULL,                           -- no FK until usage_logs exists (design 4.9, M2+)
    type          varchar(16)    NOT NULL,                       -- recharge / consume / adjust
    amount        numeric(18,6)  NOT NULL,                       -- signed: recharge +, consume -
    balance_after numeric(18,6)  NOT NULL,                       -- balance right after this entry (reconciliation)
    remark        varchar(255)   NULL,
    created_at    timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT transactions_type_check CHECK (type IN ('recharge', 'consume', 'adjust')),
    CONSTRAINT transactions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE RESTRICT
);

-- Design 4.8: per-user statement ordering.
CREATE INDEX idx_transactions_user_created ON transactions (user_id, created_at DESC);
