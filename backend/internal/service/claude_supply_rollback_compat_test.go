//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestClaudeSupplyRollbackReadsWithoutReactivation(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	expired := now.Add(-time.Hour)
	for _, tc := range []struct {
		name, state string
		expiry      *time.Time
		eligible    bool
	}{
		{"enabled", "enabled", nil, true},
		{"disabled", "disabled", nil, false},
		{"revoked", "revoked", nil, false},
		{"expired_enabled", "enabled", &expired, false},
		{"expired_disabled", "disabled", &expired, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			order := 1
			account := &Account{ID: 4242, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
				CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour), Credentials: map[string]any{"api_key": "synthetic-rollback-fixture"}}
			cfg := &config.Config{}
			cfg.JWT.Secret = "synthetic rollback fixture"
			fixture := &rebindTestRepo{}
			svc := NewSettingService(fixture, cfg)
			binding := svc.claudeSupplyBinding(account)
			require.NotEmpty(t, binding)
			initial := claudeSupplyRecord{ClaudeSupplyAdmission: ClaudeSupplyAdmission{
				AccountID: account.ID, Platform: account.Platform, AuthType: account.Type, State: tc.state, Revision: 9,
				ApprovedBy: 3, ChangedAt: &now, ExpiresAt: tc.expiry, Order: &order, AuthorizationRef: "synthetic"}, Binding: binding}
			raw, err := json.Marshal(initial)
			require.NoError(t, err)
			fixture.raw = string(raw)
			record, original, err := svc.loadClaudeSupplyAccountAdmission(ctx, account.ID)
			require.NoError(t, err)
			require.Equal(t, string(raw), *original)
			require.Equal(t, tc.state, record.State)
			require.EqualValues(t, 9, record.Revision)
			require.Equal(t, tc.expiry, record.ExpiresAt)
			require.Equal(t, tc.eligible, claudeSupplyAdmissionEligible(record, account.Platform, now))
			status, err := svc.ClaudeSupplyStatus(ctx, account)
			require.NoError(t, err)
			require.Equal(t, tc.state, status.State)
			require.True(t, status.BindingCurrent, "binding is not eligibility")
			if !tc.eligible {
				require.ErrorIs(t, svc.RebindClaudeSupply(ctx, account, 9, status.ReviewVersion, 10), errClaudeSupplyRebindConflict)
			}
			require.ErrorIs(t, svc.RebindClaudeSupply(ctx, account, 8, status.ReviewVersion, 10), errClaudeSupplyRebindConflict)
			require.Equal(t, string(raw), fixture.raw)
		})
	}
}
