//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAuthorizedUpstreamSnapshotRequiresObservationAndReset(t *testing.T) {
	now := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	card := authorizedLedgerCard{SessionWindowEnd: &reset, Extra: map[string]any{}}
	require.Nil(t, authorizedUpstreamSnapshot(card, now), "session end alone is not observed utilization")
	card.Extra["session_window_utilization"] = 0.0
	card.Extra["passive_usage_7d_utilization"] = 0.42
	card.Extra["passive_usage_7d_reset"] = float64(reset.Unix())
	got := authorizedUpstreamSnapshot(card, now)
	require.NotNil(t, got)
	require.Equal(t, 0.0, *got.FiveHour.Utilization)
	require.Equal(t, 42.0, *got.SevenDay.Utilization)
	require.Equal(t, "upstream_passive", got.SevenDay.Source)
	require.Nil(t, got.SevenDay.UsageUSD)
	require.Nil(t, got.SevenDay.WindowStart)
	require.Nil(t, authorizedUpstreamSnapshot(card, reset), "expired snapshots must not become invented zero windows")
	delete(card.Extra, "passive_usage_7d_utilization")
	delete(card.Extra, "session_window_utilization")
	require.Nil(t, authorizedUpstreamSnapshot(card, now), "reset without utilization is unknown")
}

func TestAuthorizedUpstreamAndLedgerWindowsRemainSeparate(t *testing.T) {
	now := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	anchor := now.Add(-time.Hour)
	projection := projectAuthorizedLedger([]authorizedLedgerSubscription{{ID: 2, GroupID: 3, StartsAt: anchor, ExpiresAt: reset, WeekStart: &anchor, Cards: []authorizedLedgerCard{{ID: 7, SessionWindowEnd: &reset, Extra: map[string]any{"session_window_utilization": 0.25}}}}}, nil, now)
	require.Len(t, projection.Accounts, 1)
	card := projection.Accounts[0]
	require.Equal(t, "retained_subscription_ledger", card.SevenDay.Source)
	require.Equal(t, "upstream_passive", card.UpstreamUsage.FiveHour.Source)
	require.Nil(t, card.UpstreamUsage.SevenDay, "ledger weekly is not upstream seven-day")
}
