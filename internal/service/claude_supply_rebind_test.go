//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type rebindTestRepo struct {
	SettingRepository
	raw    string
	reject bool
	writes int
}

func (r *rebindTestRepo) GetValue(context.Context, string) (string, error) {
	if r.raw == "" {
		return "", ErrSettingNotFound
	}
	return r.raw, nil
}
func (r *rebindTestRepo) CompareAndSetClaudeSupply(_ context.Context, _ *Account, key, want, next string) (bool, error) {
	if key != "claude_supply_account:79" || want != r.raw || r.reject {
		return false, nil
	}
	r.raw = next
	r.writes++
	return true, nil
}

func TestClaudeSupplyRebindExistingOnly(t *testing.T) {
	ctx := context.Background()
	c := &config.Config{}
	c.JWT.Secret = "offline fixture"
	now := time.Now().UTC()
	a := &Account{ID: 79, CreatedAt: now, UpdatedAt: now, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "synthetic"}}
	sample := func(state string, expiry time.Time) string {
		return fmt.Sprintf(`{"account_id":79,"revision":3,"state":%q,"platform":"anthropic","auth_type":"apikey","order":4,"binding":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","approved_by":2,"authorization_ref":"fixture","changed_at":%q,"expires_at":%q,"extra_field":{"keep":true}}`, state, now.Format(time.RFC3339Nano), expiry.Format(time.RFC3339Nano))
	}
	r := &rebindTestRepo{raw: sample("enabled", now.Add(time.Hour))}
	s := NewSettingService(r, c)
	original := r.raw
	status, err := s.ClaudeSupplyStatus(ctx, a)
	require.NoError(t, err)
	require.False(t, status.BindingCurrent)
	version := status.ReviewVersion
	drift := *a
	drift.UpdatedAt = now.Add(time.Second)
	require.ErrorIs(t, s.RebindClaudeSupply(ctx, &drift, 3, version, 5), errClaudeSupplyRebindConflict)
	require.ErrorIs(t, s.RebindClaudeSupply(ctx, a, 2, version, 5), errClaudeSupplyRebindConflict)
	r.reject = true
	require.ErrorIs(t, s.RebindClaudeSupply(ctx, a, 3, version, 5), errClaudeSupplyRebindConflict)
	require.Equal(t, original, r.raw)
	r.reject = false
	require.NoError(t, s.RebindClaudeSupply(ctx, a, 3, version, 5))
	require.Equal(t, 1, r.writes)
	status, err = s.ClaudeSupplyStatus(ctx, a)
	require.NoError(t, err)
	require.True(t, status.BindingCurrent)
	require.EqualValues(t, 4, status.Revision)
	var before, after map[string]any
	require.NoError(t, json.Unmarshal([]byte(original), &before))
	require.NoError(t, json.Unmarshal([]byte(r.raw), &after))
	for _, k := range []string{"binding", "revision", "changed_at", "approved_by"} {
		delete(before, k)
		delete(after, k)
	}
	require.Equal(t, before, after)
	require.Contains(t, r.raw, `"approved_by":5`)
	require.NoError(t, s.RebindClaudeSupply(ctx, a, 4, version, 5))
	require.Equal(t, 1, r.writes)
	for _, raw := range []string{"", sample("revoked", now.Add(time.Hour)), sample("enabled", now.Add(-time.Hour))} {
		r.raw = raw
		require.ErrorIs(t, s.RebindClaudeSupply(ctx, a, 3, version, 5), errClaudeSupplyRebindConflict)
		require.Equal(t, raw, r.raw)
	}
}

func TestClaudeSupplyTogglePreservesLegacyExpiryAndAllowsReviewedRotation(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{}
	cfg.JWT.Secret = "synthetic"
	now := time.Now().UTC()
	a := &Account{ID: 79, CreatedAt: now, UpdatedAt: now, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "before"}}
	r := &rebindTestRepo{}
	s := NewSettingService(r, cfg)
	legacy := func() string {
		return fmt.Sprintf(`{"account_id":79,"revision":1,"state":"enabled","platform":"anthropic","auth_type":"apikey","order":4,"binding":%q,"approved_by":2,"authorization_ref":"fixture","changed_at":%q,"expires_at":%q}`, s.claudeSupplyBinding(a), now.Format(time.RFC3339Nano), now.Add(time.Hour).Format(time.RFC3339Nano))
	}
	t.Run("disable_does_not_remove_legacy_expiry", func(t *testing.T) {
		r.raw = legacy()
		require.NoError(t, s.SetClaudeSupplyEnabled(ctx, a, 1, false, "", 2))
		got, _, err := s.loadClaudeSupplyAccountAdmission(ctx, 79)
		require.NoError(t, err)
		require.NotNil(t, got.ExpiresAt)
		require.True(t, got.ExpiresAt.Equal(now.Add(time.Hour)))
	})
	t.Run("disabled_credential_rotation_requires_fresh_review", func(t *testing.T) {
		r.raw = legacy()
		st, err := s.ClaudeSupplyStatus(ctx, a)
		require.NoError(t, err)
		require.NoError(t, s.SetClaudeSupplyEnabled(ctx, a, 1, false, "", 2))
		rotated := *a
		rotated.Credentials = map[string]any{"api_key": "after"}
		rotated.UpdatedAt = now.Add(time.Second)
		require.ErrorIs(t, s.SetClaudeSupplyEnabled(ctx, &rotated, 2, true, st.ReviewVersion, 2), errClaudeSupplyStateConflict)
		fresh, err := s.ClaudeSupplyStatus(ctx, &rotated)
		require.NoError(t, err)
		require.NoError(t, s.SetClaudeSupplyEnabled(ctx, &rotated, 2, true, fresh.ReviewVersion, 2))
		fresh, err = s.ClaudeSupplyStatus(ctx, &rotated)
		require.NoError(t, err)
		require.True(t, fresh.BindingCurrent)
		require.Equal(t, "enabled", fresh.State)
	})
}
