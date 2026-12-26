package repository

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestMigrationsExcludeRetiredSubscriptionCustomFiles(t *testing.T) {
	retired := []string{
		"250_subscription_five_hour.sql",
		"251_service_card_ledger.sql",
		"252_service_card_snapshots.sql",
		"253_service_term_initialization.sql",
	}
	for _, name := range retired {
		_, err := fs.Stat(migrations.FS, name)
		require.ErrorIs(t, err, fs.ErrNotExist, "retired custom migration %s must be removed", name)
	}

	retained := []string{
		"250_openai_cache_write_ttl.sql",
		"255_group_portal_key_hidden.sql",
		"256_hosting_usage_at.sql",
		"257_hosting_official_usage_samples.sql",
	}
	for _, name := range retained {
		_, err := fs.Stat(migrations.FS, name)
		require.NoError(t, err, "retained migration %s must stay present", name)
	}
}

func TestAuthorizedAccountsQueryDoesNotReferenceRemovedFiveHourColumns(t *testing.T) {
	srcPath := filepath.Join("..", "service", "subscription_authorized_accounts.go")
	content, err := os.ReadFile(srcPath)
	if os.IsNotExist(err) {
		// v0.2.32 upgrade line no longer ships the retired legacy authorized-accounts endpoint.
		return
	}
	require.NoError(t, err)
	src := string(content)

	for _, col := range []string{
		"five_hour_limit_enabled",
		"five_hour_limit_usd",
		"five_hour_window_start",
		"five_hour_usage_usd",
	} {
		require.NotContains(t, src, col, "subscription_authorized_accounts.go must not reference removed column %s", col)
	}
}
