-- Explicit per-key business ownership; no historical fallback attribution is invented.
CREATE TABLE IF NOT EXISTS subscription_service_card_routes (
 api_key_id bigint PRIMARY KEY REFERENCES api_keys(id),
 subscription_id bigint NOT NULL REFERENCES user_subscriptions(id),
 card_account_id bigint NOT NULL REFERENCES accounts(id),
 assigned_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS subscription_service_card_usage (
 request_id text NOT NULL,
 api_key_id bigint NOT NULL,
 subscription_id bigint NOT NULL REFERENCES user_subscriptions(id),
 user_id bigint NOT NULL,
 group_id bigint NOT NULL,
 card_account_id bigint REFERENCES accounts(id),
 routed_account_id bigint NOT NULL,
 actual_cost numeric(20,8) NOT NULL,
 settled_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(request_id,api_key_id)
);
CREATE INDEX IF NOT EXISTS idx_service_card_usage_window ON subscription_service_card_usage(user_id,subscription_id,card_account_id,settled_at);
