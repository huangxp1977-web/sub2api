//go:build unit

package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSubscriptionLedgerWithoutPrivateFiveHour(t *testing.T) {
	require.NotContains(t, authorizedAccountsLedgerQuery, "five_hour")
	require.NotContains(t, authorizedAccountsLedgerQuery, "us.*")
	for _, retained := range []string{"usage_logs", "subscription_id", "weekly_window_start", "weekly_usage_usd", "user_allowed_groups"} {
		require.True(t, strings.Contains(authorizedAccountsLedgerQuery, retained), retained)
	}
}
