-- M3 operations schema (design sections 3.6, 4.7, 4.10): recharge orders,
-- announcements, and the settings table whose values drive register_mode,
-- arrears_block, limiter defaults and alert thresholds.

-- ---------------------------------------------------------------------------
-- Design 4.7: orders — one recharge request, confirmed by an admin.
CREATE TABLE orders (
    id               bigserial      PRIMARY KEY,
    order_no         varchar(32)    NOT NULL,                    -- YYYYMMDDHHmmss + 4 random digits
    user_id          bigint         NOT NULL,
    amount           numeric(18,6)  NOT NULL,                    -- 元, > 0
    payment_method   varchar(16)    NOT NULL DEFAULT 'manual',   -- manual / alipay (二期)
    status           varchar(16)    NOT NULL DEFAULT 'pending',  -- pending / confirmed / rejected / closed
    proof_image_url  varchar(255)   NULL,                        -- uploads/ 相对路径
    contact_remark   varchar(255)   NULL,                        -- 转账备注/尾号
    reject_reason    varchar(255)   NULL,
    confirmed_by     bigint         NULL,                        -- 管理员 id
    confirmed_at     timestamptz    NULL,
    created_at       timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT orders_order_no_key      UNIQUE (order_no),
    CONSTRAINT orders_amount_check      CHECK (amount > 0),
    CONSTRAINT orders_payment_method_check CHECK (payment_method IN ('manual', 'alipay')),
    CONSTRAINT orders_status_check      CHECK (status IN ('pending', 'confirmed', 'rejected', 'closed')),
    CONSTRAINT orders_user_fkey         FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE RESTRICT,
    CONSTRAINT orders_confirmed_by_fkey FOREIGN KEY (confirmed_by) REFERENCES users (id) ON DELETE SET NULL
);

-- 用户流水页 + 管理端待办列表 (design 4.7 / 5.3).
CREATE INDEX idx_orders_user_created ON orders (user_id, created_at DESC);
CREATE INDEX idx_orders_status_created ON orders (status, created_at DESC);

-- Design 4.8: the recharge ledger row points at its order (FK deferred from 0001).
ALTER TABLE transactions
    ADD CONSTRAINT transactions_order_id_fkey
    FOREIGN KEY (order_id) REFERENCES orders (id);

-- ---------------------------------------------------------------------------
-- Design 4.10: announcements — Markdown content only (no raw HTML, XSS);
-- 下线置 off 不删行.
CREATE TABLE announcements (
    id           bigserial     PRIMARY KEY,
    title        varchar(128)  NOT NULL,
    content      text          NOT NULL,
    level        varchar(16)   NOT NULL DEFAULT 'normal',     -- normal / notice / important
    status       varchar(16)   NOT NULL DEFAULT 'on',         -- on / off
    published_at timestamptz   NULL,                          -- 发布/更新时间
    created_at   timestamptz   NOT NULL DEFAULT now(),
    CONSTRAINT announcements_level_check  CHECK (level IN ('normal', 'notice', 'important')),
    CONSTRAINT announcements_status_check CHECK (status IN ('on', 'off'))
);

CREATE INDEX idx_announcements_status_published ON announcements (status, published_at DESC);

-- ---------------------------------------------------------------------------
-- Design 4.10: settings — the runtime tunables; seeded with the M2 constants
-- so behavior is unchanged until an admin edits them (逐项写审计).
CREATE TABLE settings (
    key        varchar(64)  PRIMARY KEY,
    value      text         NOT NULL,
    updated_at timestamptz  NOT NULL DEFAULT now()
);

INSERT INTO settings (key, value) VALUES
    ('register_mode',            'open'),   -- open / invite_only / closed
    ('arrears_block',            'on'),     -- 欠费拦截开关 (3.4)
    ('key_rate_limit_rpm',       '60'),     -- 5.4 全局默认
    ('key_concurrency',          '5'),
    ('login_fail_threshold',     '5'),      -- 3.5 登录锁定阈值
    ('low_balance_threshold',    '10'),     -- 低余额告警阈值 (元)
    ('channel_fail_rate_pct',    '50'),     -- 3.8 巡检阈值
    ('channel_probe_samples',    '10'),
    ('nonstream_max_retries',    '3')
ON CONFLICT (key) DO NOTHING;
