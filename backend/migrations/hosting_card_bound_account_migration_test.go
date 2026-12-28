package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHostingCardBoundAccountMigration(t *testing.T) {
	content, err := FS.ReadFile("258_hosting_card_bound_account_and_indexes.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "DO $$")
	require.Contains(t, sql, "IF to_regclass('hosting.usage_attribution') IS NOT NULL THEN")
	require.Contains(t, sql, "CREATE INDEX IF NOT EXISTS usage_attribution_pending_idx ON hosting.usage_attribution (pending_reason, usage_log_id) WHERE status = 'pending';")
	require.Contains(t, sql, "CREATE INDEX IF NOT EXISTS usage_attribution_assigned_null_usage_at_idx ON hosting.usage_attribution (card_id, usage_log_id) WHERE status = 'assigned' AND usage_at IS NULL;")
	require.Contains(t, sql, "IF to_regclass('hosting.card') IS NOT NULL THEN")
	require.Contains(t, sql, "ALTER TABLE hosting.card ADD COLUMN IF NOT EXISTS bound_account_id BIGINT REFERENCES public.accounts(id) ON DELETE SET NULL;")
	require.Contains(t, sql, "CREATE INDEX IF NOT EXISTS card_bound_account_idx ON hosting.card (bound_account_id) WHERE bound_account_id IS NOT NULL;")

	// 1:1 backfill of active cards to native Claude accounts in user's active hosting group
	require.Contains(t, sql, "ROW_NUMBER() OVER (PARTITION BY")
	require.Contains(t, sql, "platform = 'anthropic'")
	require.Contains(t, sql, "type IN ('oauth', 'setup-token')")
	require.Contains(t, sql, "deleted_at IS NULL")
	require.Contains(t, sql, "subscription_type = 'hosting'")

	// Deterministic 10-30 min stagger for same-timestamp active cards with historical attribution guard
	require.Contains(t, sql, "IF to_regclass('hosting.usage_attribution') IS NOT NULL AND to_regclass('public.usage_logs') IS NOT NULL THEN")
	require.Contains(t, sql, "600 + ((ABS(card_id * 2654435761)) % 1201)")
	require.Contains(t, sql, "NOT EXISTS (")
	require.Contains(t, sql, "FROM hosting.usage_attribution ua")
	require.Contains(t, sql, "ua.status = 'assigned'")
	require.Contains(t, sql, "COALESCE(ua.usage_at")
	require.Contains(t, sql, "END $$;")
}
