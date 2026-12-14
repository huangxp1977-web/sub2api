package repository

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"testing"
	"testing/fstest"

	"github.com/Wei-Shaw/sub2api/migrations"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestApplyMigrationsFS_ProductionCompatibility(t *testing.T) {
	dsn := os.Getenv("AUTHORIZED_LEDGER_TEST_DSN")
	if dsn == "" {
		t.Skip("AUTHORIZED_LEDGER_TEST_DSN is not set")
	}

	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()

	ctx := context.Background()

	// 1. Create a dedicated test schema to ensure total isolation and search_path control
	schemaName := "mig_runner_compat_test"
	_, err = db.ExecContext(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE; CREATE SCHEMA %s;", schemaName, schemaName))
	require.NoError(t, err)
	defer func() {
		_, _ = db.ExecContext(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE;", schemaName))
	}()

	// Connect with search_path set to the isolated schema
	isolatedDSN := fmt.Sprintf("%s search_path=%s,pg_catalog", dsn, schemaName)
	isoDB, err := sql.Open("postgres", isolatedDSN)
	require.NoError(t, err)
	defer isoDB.Close()

	// 2. Pre-create production baseline schema & pre-populate schema_migrations with 250..253
	initBaselineSQL := fmt.Sprintf(`
		SET search_path = %s, pg_catalog;

		CREATE TABLE IF NOT EXISTS groups (
			id bigint PRIMARY KEY,
			five_hour_limit_enabled boolean NOT NULL DEFAULT false,
			five_hour_limit_usd numeric(20,8) CHECK (five_hour_limit_usd >= 0)
		);
		CREATE TABLE IF NOT EXISTS user_subscriptions (
			id bigint PRIMARY KEY,
			group_id bigint REFERENCES groups(id),
			five_hour_window_start timestamptz,
			five_hour_usage_usd numeric(20,10) NOT NULL DEFAULT 0,
			service_term_initialized_at timestamptz,
			service_term_source_account_id bigint
		);
		CREATE TABLE IF NOT EXISTS accounts (
			id bigint PRIMARY KEY
		);
		CREATE TABLE IF NOT EXISTS api_keys (
			id bigint PRIMARY KEY
		);
		CREATE TABLE IF NOT EXISTS usage_logs (
			id bigint PRIMARY KEY
		);
		CREATE TABLE IF NOT EXISTS channel_model_pricing (
			id bigint PRIMARY KEY
		);
		CREATE TABLE IF NOT EXISTS channel_pricing_intervals (
			id bigint PRIMARY KEY
		);
		CREATE TABLE IF NOT EXISTS channel_account_stats_model_pricing (
			id bigint PRIMARY KEY
		);
		CREATE TABLE IF NOT EXISTS channel_account_stats_pricing_intervals (
			id bigint PRIMARY KEY
		);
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
			PRIMARY KEY(request_id, api_key_id)
		);
		CREATE INDEX IF NOT EXISTS idx_service_card_usage_window ON subscription_service_card_usage(user_id, subscription_id, card_account_id, settled_at);

		-- schema_migrations
		CREATE TABLE IF NOT EXISTS schema_migrations (
			filename TEXT PRIMARY KEY,
			checksum TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);

		-- Pre-populate 250..253 exactly with production records
		INSERT INTO schema_migrations (filename, checksum) VALUES
			('250_subscription_five_hour.sql', '6655262b71928bb0d8d255b96a5be2de655a30a1f075d0ded49f584dee130410'),
			('251_service_card_ledger.sql', 'c91d4b53bc421e0ad65628f6c08acec10cc43bb541e7d11edc52d0cc7662d25f'),
			('252_service_card_snapshots.sql', '09e5b80c25bf070d110a84a6c90d9b7c7bc170c6b1a643b13036d09585da1910'),
			('253_service_term_initialization.sql', '5d927a9d7c071a8ae7ac7ace97526457a7ac2909fbd19d9bd0af27056b0b9b09');
	`, schemaName)
	_, err = isoDB.ExecContext(ctx, initBaselineSQL)
	require.NoError(t, err)

	// Pre-insert sample ledger row to ensure data is preserved across runner invocation
	_, err = isoDB.ExecContext(ctx, fmt.Sprintf(`
		SET search_path = %s, pg_catalog;
		INSERT INTO groups (id) VALUES (1);
		INSERT INTO user_subscriptions (id, group_id) VALUES (10, 1);
		INSERT INTO accounts (id) VALUES (100);
		INSERT INTO api_keys (id) VALUES (1000);
		INSERT INTO subscription_service_card_usage (request_id, api_key_id, subscription_id, user_id, group_id, routed_account_id, actual_cost)
		VALUES ('req-sample-01', 1000, 10, 5, 1, 100, 0.05);
	`, schemaName))
	require.NoError(t, err)

	// Build in-memory FS matching 250..254 with official contents
	migFS := fstest.MapFS{}
	for _, name := range []string{
		"250_subscription_five_hour.sql",
		"251_service_card_ledger.sql",
		"252_service_card_snapshots.sql",
		"253_service_term_initialization.sql",
		"254_openai_cache_write_ttl.sql",
	} {
		content, rErr := fs.ReadFile(migrations.FS, name)
		require.NoError(t, rErr)
		migFS[name] = &fstest.MapFile{Data: content}
	}

	// 3. Execute actual applyMigrationsFS
	err = applyMigrationsFS(ctx, isoDB, migFS)
	require.NoError(t, err, "applyMigrationsFS should succeed")

	// 4. Assertions:
	// 4.1 Verify 254 was applied and recorded
	var chk254 string
	err = isoDB.QueryRowContext(ctx, fmt.Sprintf("SELECT checksum FROM %s.schema_migrations WHERE filename = '254_openai_cache_write_ttl.sql'", schemaName)).Scan(&chk254)
	require.NoError(t, err)
	require.Equal(t, "532551ce7aee86b2ee0a78d397d422424ceed4051e31d5f542277c80c21b8b98", chk254)

	// 4.2 Verify 250..253 checksums remained intact
	rows, err := isoDB.QueryContext(ctx, fmt.Sprintf("SELECT filename, checksum FROM %s.schema_migrations ORDER BY filename", schemaName))
	require.NoError(t, err)
	defer rows.Close()

	recorded := make(map[string]string)
	for rows.Next() {
		var f, c string
		require.NoError(t, rows.Scan(&f, &c))
		recorded[f] = c
	}
	require.Equal(t, "6655262b71928bb0d8d255b96a5be2de655a30a1f075d0ded49f584dee130410", recorded["250_subscription_five_hour.sql"])
	require.Equal(t, "c91d4b53bc421e0ad65628f6c08acec10cc43bb541e7d11edc52d0cc7662d25f", recorded["251_service_card_ledger.sql"])
	require.Equal(t, "09e5b80c25bf070d110a84a6c90d9b7c7bc170c6b1a643b13036d09585da1910", recorded["252_service_card_snapshots.sql"])
	require.Equal(t, "5d927a9d7c071a8ae7ac7ace97526457a7ac2909fbd19d9bd0af27056b0b9b09", recorded["253_service_term_initialization.sql"])

	// 4.3 Verify new columns from 254 exist
	var colExists bool
	err = isoDB.QueryRowContext(ctx, fmt.Sprintf(`
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = '%s' AND table_name = 'usage_logs' AND column_name = 'cache_creation_12h_tokens'
		)
	`, schemaName)).Scan(&colExists)
	require.NoError(t, err)
	require.True(t, colExists, "cache_creation_12h_tokens column should exist in usage_logs")

	// 4.4 Verify dropped tables (e.g. sora_tasks, ops_retry_attempts) DO NOT exist in schema
	var soraExists, retryExists bool
	_ = isoDB.QueryRowContext(ctx, fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = '%s' AND table_name = 'sora_tasks')", schemaName)).Scan(&soraExists)
	_ = isoDB.QueryRowContext(ctx, fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = '%s' AND table_name = 'ops_retry_attempts')", schemaName)).Scan(&retryExists)
	require.False(t, soraExists, "dropped sora_tasks table must not be resurrected")
	require.False(t, retryExists, "dropped ops_retry_attempts table must not be resurrected")

	// 4.5 Verify sample ledger row is preserved
	var actualCost float64
	err = isoDB.QueryRowContext(ctx, fmt.Sprintf("SELECT actual_cost FROM %s.subscription_service_card_usage WHERE request_id = 'req-sample-01'", schemaName)).Scan(&actualCost)
	require.NoError(t, err)
	require.Equal(t, 0.05, actualCost)

	// 5. Test runner idempotency: running again should succeed cleanly with 0 errors
	err = applyMigrationsFS(ctx, isoDB, migFS)
	require.NoError(t, err, "second run of applyMigrationsFS should be completely idempotent")
}
