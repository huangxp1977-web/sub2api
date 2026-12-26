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
func (r *rebindTestRepo) CreateClaudeSupply(_ context.Context, _ *Account, key, next string) (bool, error) {
	if key != "claude_supply_account:79" || r.raw != "" || r.reject {
		return false, nil
	}
	r.raw = next
	r.writes++
	return true, nil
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

func TestClaudeSupplySetEnabledLifecycle(t *testing.T) {
	ctx := context.Background()
	c := &config.Config{}
	c.JWT.Secret = "offline fixture"
	now := time.Now().UTC().Truncate(time.Second)
	a := &Account{ID: 79, CreatedAt: now, UpdatedAt: now, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "synthetic"}}
	r := &rebindTestRepo{}
	s := NewSettingService(r, c)

	st, err := s.ClaudeSupplyStatus(ctx, a)
	require.NoError(t, err)
	require.Equal(t, "absent", st.State)
	require.Zero(t, st.Revision)

	// Disabling absent record conflicts without writing.
	require.ErrorIs(t, s.SetClaudeSupplyEnabled(ctx, a, 0, false, "", 5), errClaudeSupplyStateConflict)
	require.Zero(t, r.writes)

	// Enabling absent record creates a long-term record without expires_at or purpose.
	require.NoError(t, s.SetClaudeSupplyEnabled(ctx, a, 0, true, st.ReviewVersion, 5))
	require.Equal(t, 1, r.writes)
	require.NotContains(t, r.raw, `"expires_at"`)
	require.NotContains(t, r.raw, `"purpose"`)
	st, err = s.ClaudeSupplyStatus(ctx, a)
	require.NoError(t, err)
	require.Equal(t, "enabled", st.State)
	require.EqualValues(t, 1, st.Revision)
	require.True(t, st.BindingCurrent)

	// Disable and re-enable preserve legacy expires_at when present.
	future := now.Add(24 * time.Hour)
	r.raw = fmt.Sprintf(`{"account_id":79,"revision":2,"state":"enabled","platform":"anthropic","auth_type":"apikey","order":0,"binding":%q,"approved_by":5,"authorization_ref":"legacy","changed_at":%q,"expires_at":%q}`,
		s.claudeSupplyBinding(a), now.Format(time.RFC3339Nano), future.Format(time.RFC3339Nano))
	require.NoError(t, s.SetClaudeSupplyEnabled(ctx, a, 2, false, "", 6))
	require.Contains(t, r.raw, `"state":"disabled"`)
	require.Contains(t, r.raw, `"expires_at"`)
	require.NoError(t, s.SetClaudeSupplyEnabled(ctx, a, 3, true, st.ReviewVersion, 6))
	require.Contains(t, r.raw, `"state":"enabled"`)
	require.Contains(t, r.raw, `"expires_at"`)
	// Stale revision fails cleanly.
	require.ErrorIs(t, s.SetClaudeSupplyEnabled(ctx, a, 3, false, "", 6), errClaudeSupplyStateConflict)
}
