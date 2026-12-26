package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMigration257_OfficialUsageSamples(t *testing.T) {
	content, err := FS.ReadFile("257_hosting_official_usage_samples.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "CREATE SCHEMA IF NOT EXISTS hosting;")
	require.Contains(t, sql, "CREATE TABLE IF NOT EXISTS hosting.official_usage_sample")
	require.Contains(t, sql, "account_id BIGINT NOT NULL")
	require.Contains(t, sql, "plan_code TEXT NOT NULL")
	require.Contains(t, sql, "window_kind TEXT NOT NULL CHECK (window_kind IN ('5h', '7d'))")
	require.Contains(t, sql, "window_reset_at TIMESTAMPTZ NOT NULL")
	require.Contains(t, sql, "utilization DOUBLE PRECISION NOT NULL CHECK (utilization >= 0 AND utilization <= 2)")
	require.Contains(t, sql, "sampled_at TIMESTAMPTZ NOT NULL")
	require.Contains(t, sql, "CREATE INDEX IF NOT EXISTS official_usage_sample_acct_kind_reset_sampled_idx")
}
