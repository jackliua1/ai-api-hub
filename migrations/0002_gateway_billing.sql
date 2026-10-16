-- M2 gateway and billing schema (design sections 4.4–4.6, 4.9–4.13):
-- providers/channels/channel_models (routing), model_prices/price_rules
-- (billing), usage_logs (metering), alerts, audit_logs.

-- ---------------------------------------------------------------------------
-- Design 4.12: providers — the entity (who we cooperate with, which adapter);
-- channels are the access points below it.
CREATE TABLE providers (
    id                 bigserial      PRIMARY KEY,
    code               varchar(32)    NOT NULL,                        -- deepseek / qwen / kimi / ...
    name               varchar(64)    NOT NULL,
    adapter            varchar(32)    NOT NULL DEFAULT 'openaicompat', -- internal/provider/<name>
    website            varchar(255)   NULL,
    balance            numeric(18,6)  NULL,                            -- last upstream balance seen by inspection (3.8, M3)
    balance_checked_at timestamptz    NULL,
    status             varchar(16)    NOT NULL DEFAULT 'active',       -- active / paused (pauses all channels)
    remark             text           NULL,                            -- contract price, contacts, entity
    created_at         timestamptz    NOT NULL DEFAULT now(),
    updated_at         timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT providers_code_key     UNIQUE (code),
    CONSTRAINT providers_status_check CHECK (status IN ('active', 'paused'))
);

-- ---------------------------------------------------------------------------
-- Design 4.4: channels — one upstream endpoint + key + weights/limits.
CREATE TABLE channels (
    id                bigserial     PRIMARY KEY,
    name              varchar(64)   NOT NULL,                        -- e.g. "DeepSeek-官方"
    provider_id       bigint        NOT NULL,
    base_url          varchar(255)  NOT NULL,
    api_key_encrypted text          NOT NULL,                        -- AES-256-GCM, design section 6
    weight            int           NOT NULL DEFAULT 100,            -- weighted random within a priority group
    priority          int           NOT NULL DEFAULT 100,            -- lower = tried first
    timeout_ms        int           NOT NULL DEFAULT 30000,
    rate_limit_rpm    int           NULL,                            -- upstream-side RPM, NULL = unlimited
    extra_headers     jsonb         NULL,
    status            varchar(16)   NOT NULL DEFAULT 'enabled',      -- enabled / disabled / auto_disabled (3.8, M3)
    created_at        timestamptz   NOT NULL DEFAULT now(),
    updated_at        timestamptz   NOT NULL DEFAULT now(),
    CONSTRAINT channels_status_check        CHECK (status IN ('enabled', 'disabled', 'auto_disabled')),
    CONSTRAINT channels_weight_check        CHECK (weight > 0),
    CONSTRAINT channels_timeout_ms_check    CHECK (timeout_ms > 0),
    CONSTRAINT channels_rate_limit_rpm_check CHECK (rate_limit_rpm IS NULL OR rate_limit_rpm > 0),
    -- Rows are referenced by usage_logs forever; nothing cascades.
    CONSTRAINT channels_provider_id_fkey    FOREIGN KEY (provider_id) REFERENCES providers (id) ON DELETE RESTRICT
);

-- ---------------------------------------------------------------------------
-- Design 4.5: channel_models — per-channel model mapping and purchase price.
CREATE TABLE channel_models (
    id             bigserial      PRIMARY KEY,
    channel_id     bigint         NOT NULL,
    platform_model varchar(128)   NOT NULL,          -- customer-facing name (e.g. deepseek-chat)
    upstream_model varchar(128)   NOT NULL,          -- name actually sent upstream (e.g. deepseek-chat-2025xx)
    input_cost     numeric(12,6)  NOT NULL,          -- 元/百万tokens, per channel
    output_cost    numeric(12,6)  NOT NULL,
    enabled        boolean        NOT NULL DEFAULT true,
    created_at     timestamptz    NOT NULL DEFAULT now(),
    updated_at     timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT channel_models_unique        UNIQUE (channel_id, platform_model),
    CONSTRAINT channel_models_channel_fkey  FOREIGN KEY (channel_id) REFERENCES channels (id) ON DELETE RESTRICT,
    CONSTRAINT channel_models_cost_check    CHECK (input_cost >= 0 AND output_cost >= 0)
);

-- Routing hot path (design 4.5): model → candidate channels.
CREATE INDEX idx_channel_models_platform_model ON channel_models (platform_model);

-- ---------------------------------------------------------------------------
-- Design 4.6: model_prices — the sale side of the margin (cost lives in
-- channel_models). Sale >= max on-sale channel cost is validated at the admin
-- API layer (design 4.6: single-table CHECK cannot see channel costs).
CREATE TABLE model_prices (
    model_name  varchar(128)  PRIMARY KEY,
    input_sale  numeric(12,6) NOT NULL,
    output_sale numeric(12,6) NOT NULL,
    description varchar(255)  NULL,
    status      varchar(16)   NOT NULL DEFAULT 'on',   -- on = callable / off = delisted
    updated_at  timestamptz   NOT NULL DEFAULT now(),
    CONSTRAINT model_prices_status_check CHECK (status IN ('on', 'off')),
    CONSTRAINT model_prices_sale_check   CHECK (input_sale >= 0 AND output_sale >= 0)
);

-- ---------------------------------------------------------------------------
-- Design 4.11: price_rules — per-model daily time windows with multipliers.
-- Same-model overlap is rejected at save time (admin API), never here.
CREATE TABLE price_rules (
    id              bigserial     PRIMARY KEY,
    model_name      varchar(128)  NOT NULL,
    label           varchar(32)   NULL,              -- e.g. "晚高峰"; flows into transaction remarks
    start_time      time          NOT NULL,
    end_time        time          NOT NULL,          -- may cross midnight (23:00–02:00)
    weekdays        smallint[]    NULL,              -- 1=Mon … 7=Sun; NULL = every day
    sale_multiplier numeric(6,2)  NOT NULL DEFAULT 2,
    cost_multiplier numeric(6,2)  NOT NULL DEFAULT 1,
    effective_from  date          NULL,
    effective_to    date          NULL,
    status          varchar(16)   NOT NULL DEFAULT 'on',
    created_at      timestamptz   NOT NULL DEFAULT now(),
    updated_at      timestamptz   NOT NULL DEFAULT now(),
    CONSTRAINT price_rules_multiplier_check CHECK (sale_multiplier >= 1 AND cost_multiplier >= 1),
    CONSTRAINT price_rules_status_check     CHECK (status IN ('on', 'off')),
    CONSTRAINT price_rules_weekdays_check   CHECK (weekdays IS NULL OR weekdays <@ ARRAY[1,2,3,4,5,6,7]::smallint[]),
    CONSTRAINT price_rules_model_fkey       FOREIGN KEY (model_name) REFERENCES model_prices (model_name) ON DELETE CASCADE
);

CREATE INDEX idx_price_rules_model ON price_rules (model_name);

-- ---------------------------------------------------------------------------
-- Design 4.9: usage_logs — every call lands here (success, upstream error,
-- all channels failed, settlement failed); the columns differ, the row exists.
CREATE TABLE usage_logs (
    id                   bigserial      PRIMARY KEY,
    request_id           varchar(64)    NOT NULL,       -- X-Request-Id, correlates with slog
    user_id              bigint         NOT NULL,
    api_key_id           bigint         NULL,
    channel_id           bigint         NULL,           -- NULL when every channel failed
    provider_id          bigint         NULL,           -- redundant from channels for provider stats
    model                varchar(128)   NOT NULL,       -- platform model the client asked for
    upstream_model       varchar(128)   NULL,           -- mapped name actually sent upstream
    attempts             jsonb          NULL,           -- [{no,channel_id,provider,upstream_model,status,error,latency_ms}]
    stream               boolean        NOT NULL DEFAULT false,
    prompt_tokens        int            NOT NULL DEFAULT 0,
    completion_tokens    int            NOT NULL DEFAULT 0,
    usage_source         varchar(16)    NOT NULL DEFAULT 'precise',  -- precise / estimated
    cost                 numeric(18,6)  NOT NULL DEFAULT 0,          -- charged to the customer (rounded before deduct)
    upstream_cost        numeric(18,6)  NOT NULL DEFAULT 0,          -- paid to the vendor (channel prices)
    profit               numeric(18,6)  NOT NULL DEFAULT 0,          -- cost - upstream_cost
    price_multiplier     numeric(6,2)   NOT NULL DEFAULT 1,          -- rule hit at request arrival
    price_snapshot       jsonb          NULL,            -- {input_sale,output_sale,input_cost,output_cost,rule_label}
    settlement           varchar(16)    NULL,            -- settled / failed / collected / waived; NULL = error, no settlement
    balance_at_settlement numeric(18,6) NULL,            -- user balance at the failed settlement instant
    finish_reason        varchar(32)    NULL,
    client_ip            inet           NULL,
    status               varchar(16)    NOT NULL,        -- ok / error
    error_msg            varchar(512)   NULL,
    latency_ms           int            NOT NULL DEFAULT 0,
    created_at           timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT usage_logs_status_check       CHECK (status IN ('ok', 'error')),
    CONSTRAINT usage_logs_usage_source_check CHECK (usage_source IN ('precise', 'estimated')),
    CONSTRAINT usage_logs_settlement_check   CHECK (settlement IS NULL OR settlement IN ('settled', 'failed', 'collected', 'waived')),
    CONSTRAINT usage_logs_amounts_check      CHECK (cost >= 0 AND upstream_cost >= 0),
    CONSTRAINT usage_logs_user_fkey          FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE RESTRICT,
    CONSTRAINT usage_logs_api_key_fkey       FOREIGN KEY (api_key_id) REFERENCES api_keys (id) ON DELETE RESTRICT,
    CONSTRAINT usage_logs_channel_fkey       FOREIGN KEY (channel_id) REFERENCES channels (id) ON DELETE RESTRICT,
    CONSTRAINT usage_logs_provider_fkey      FOREIGN KEY (provider_id) REFERENCES providers (id) ON DELETE RESTRICT
);

-- Index set of design 4.9 (stats and retrieval paths).
CREATE INDEX idx_usage_logs_created_at        ON usage_logs (created_at);
CREATE INDEX idx_usage_logs_request_id        ON usage_logs (request_id);
CREATE INDEX idx_usage_logs_user_created      ON usage_logs (user_id, created_at);
CREATE INDEX idx_usage_logs_model_created     ON usage_logs (model, created_at);
CREATE INDEX idx_usage_logs_api_key_created   ON usage_logs (api_key_id, created_at);
CREATE INDEX idx_usage_logs_channel_created   ON usage_logs (channel_id, created_at);
CREATE INDEX idx_usage_logs_provider_created  ON usage_logs (provider_id, created_at);

-- Design 4.8: the consume ledger row points at its usage record. (The
-- order_id FK waits for the M3 orders table, as commented in 0001.)
ALTER TABLE transactions
    ADD CONSTRAINT transactions_usage_log_id_fkey
    FOREIGN KEY (usage_log_id) REFERENCES usage_logs (id);

-- ---------------------------------------------------------------------------
-- Design 4.13: alerts — dedup key = (source_type, source_id, level); an open
-- duplicate only refreshes last_seen_at (written by the gateway paths and the
-- M3 scheduler).
CREATE TABLE alerts (
    id           bigserial     PRIMARY KEY,
    level        varchar(16)   NOT NULL,                    -- info / warning / critical
    source_type  varchar(16)   NOT NULL,                    -- provider / channel / settlement / system
    source_id    bigint        NULL,
    message      varchar(512)  NOT NULL,
    status       varchar(16)   NOT NULL DEFAULT 'open',     -- open / resolved
    last_seen_at timestamptz   NOT NULL DEFAULT now(),
    created_at   timestamptz   NOT NULL DEFAULT now(),
    resolved_at  timestamptz   NULL,
    CONSTRAINT alerts_level_check       CHECK (level IN ('info', 'warning', 'critical')),
    CONSTRAINT alerts_source_type_check CHECK (source_type IN ('provider', 'channel', 'settlement', 'system')),
    CONSTRAINT alerts_status_check      CHECK (status IN ('open', 'resolved'))
);

CREATE INDEX idx_alerts_status_created ON alerts (status, created_at);
CREATE INDEX idx_alerts_created        ON alerts (created_at);

-- ---------------------------------------------------------------------------
-- Design 4.10: audit_logs — admin operations only, append-only, >= 6 months.
CREATE TABLE audit_logs (
    id          bigserial   PRIMARY KEY,
    admin_id    bigint      NOT NULL,
    action      varchar(64) NOT NULL,                    -- 资源.动作, e.g. channel.update
    target_type varchar(32) NULL,
    target_id   bigint      NULL,
    detail      jsonb       NULL,                        -- before/after diff
    ip          inet        NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT audit_logs_admin_fkey FOREIGN KEY (admin_id) REFERENCES users (id) ON DELETE RESTRICT
);

CREATE INDEX idx_audit_logs_created      ON audit_logs (created_at);
CREATE INDEX idx_audit_logs_admin_created ON audit_logs (admin_id, created_at);
