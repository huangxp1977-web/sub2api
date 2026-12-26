-- Append-only official Claude utilization sample table for Phase 4 dynamic
-- 5h/7d quota calibration. Idempotent and safe on fresh databases without a
-- pre-existing hosting schema.
CREATE SCHEMA IF NOT EXISTS hosting;

CREATE TABLE IF NOT EXISTS hosting.official_usage_sample (
    sample_id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL,
    plan_code TEXT NOT NULL,
    window_kind TEXT NOT NULL CHECK (window_kind IN ('5h', '7d')),
    window_reset_at TIMESTAMPTZ NOT NULL,
    utilization DOUBLE PRECISION NOT NULL CHECK (utilization >= 0 AND utilization <= 2),
    sampled_at TIMESTAMPTZ NOT NULL,
    source TEXT NOT NULL DEFAULT 'passive_header'
);

CREATE INDEX IF NOT EXISTS official_usage_sample_acct_kind_reset_sampled_idx
    ON hosting.official_usage_sample (account_id, window_kind, window_reset_at, sampled_at);
