ALTER TABLE user_subscriptions ADD COLUMN IF NOT EXISTS service_term_initialized_at timestamptz;
ALTER TABLE user_subscriptions ADD COLUMN IF NOT EXISTS service_term_source_account_id bigint REFERENCES accounts(id);
