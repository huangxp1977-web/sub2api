-- Local development only. Independent first-settled-request five-hour subscription window.
ALTER TABLE groups ADD COLUMN IF NOT EXISTS five_hour_limit_enabled boolean NOT NULL DEFAULT false;
ALTER TABLE groups ADD COLUMN IF NOT EXISTS five_hour_limit_usd numeric(20,8) CHECK (five_hour_limit_usd >= 0);
ALTER TABLE user_subscriptions ADD COLUMN IF NOT EXISTS five_hour_window_start timestamptz;
ALTER TABLE user_subscriptions ADD COLUMN IF NOT EXISTS five_hour_usage_usd numeric(20,10) NOT NULL DEFAULT 0;
