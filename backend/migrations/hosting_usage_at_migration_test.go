package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHostingUsageAtMigration(t *testing.T) {
	content, err := FS.ReadFile("256_hosting_usage_at.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "DO $$")
	require.Contains(t, sql, "IF to_regclass('hosting.usage_attribution') IS NOT NULL THEN")
	require.Contains(t, sql, "ALTER TABLE hosting.usage_attribution ADD COLUMN IF NOT EXISTS usage_at TIMESTAMPTZ")
	require.Contains(t, sql, "CREATE INDEX IF NOT EXISTS usage_attribution_assigned_card_usage_at_idx ON hosting.usage_attribution (card_id, usage_at) WHERE status = 'assigned' AND usage_at IS NOT NULL;")
	require.Contains(t, sql, "UPDATE hosting.usage_attribution a SET usage_at = u.created_at FROM public.usage_logs u")
	require.Contains(t, sql, "a.status = 'assigned'")
	require.Contains(t, sql, "a.usage_at IS NULL")
	require.Contains(t, sql, "CREATE OR REPLACE FUNCTION hosting.check_usage_attribution()")
	require.Contains(t, sql, "$fn$")
	require.Contains(t, sql, "effective_time := COALESCE(NEW.usage_at, source_time)")
	require.Contains(t, sql, "source_user IS DISTINCT FROM target.user_id")
	require.Contains(t, sql, "effective_time < target.effective_at")
	require.Contains(t, sql, "effective_time >= target.expires_at")
	require.NotContains(t, sql, "source_time < target.effective_at")
	require.NotContains(t, sql, "source_time >= target.expires_at")
	require.Contains(t, sql, "ERRCODE = '23514'")
	require.Contains(t, sql, "END IF;")
	require.Contains(t, sql, "END $$;")
}
