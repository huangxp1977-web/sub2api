//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type supplyStateAccounts struct{ account *Account }

func (a supplyStateAccounts) GetByID(context.Context, int64) (*Account, error) { return a.account, nil }
func (a supplyStateAccounts) ListByPlatform(_ context.Context, platform string) ([]Account, error) {
	if a.account.Platform == platform {
		return []Account{*a.account}, nil
	}
	return nil, nil
}

type supplyStateKeys struct{ key *APIKey }

func (r supplyStateKeys) GetByIDForAuth(context.Context, int64) (*APIKey, error) { return r.key, nil }

type supplyStateSlots struct{}

func (supplyStateSlots) AcquireAccountSlot(context.Context, int64, int) (*AcquireResult, error) {
	return &AcquireResult{Acquired: true, ReleaseFunc: func() {}}, nil
}

type supplyStateRepositoryError struct{ SettingRepository }

func (supplyStateRepositoryError) GetValue(context.Context, string) (string, error) {
	return "", errors.New("synthetic storage error")
}

func TestClaudeSupplyStateDispatchBoundary(t *testing.T) {
	const model = "claude-sonnet-4-5"
	now := time.Now().UTC()
	cfg := &config.Config{}
	cfg.JWT.Secret = "synthetic"
	a := &Account{ID: 79, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, CreatedAt: now, UpdatedAt: now,
		Status: StatusActive, Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": "synthetic"}}
	g := &Group{ID: 7, Status: StatusActive}
	u := &User{ID: 8, Status: StatusActive}
	key := &APIKey{ID: 9, UserID: u.ID, GroupID: &g.ID, User: u, Group: g, Status: StatusAPIKeyActive}
	req := ClaudeSupplyRequest{APIKeyID: key.ID, UserID: u.ID, GroupID: g.ID, TargetModel: model, Purpose: ClaudeSupplyIdentityPurpose}
	for _, name := range []string{"enabled", "disabled_during_prepare", "storage_unavailable", "malformed_record"} {
		t.Run(name, func(t *testing.T) {
			r := &rebindTestRepo{}
			s := NewSettingService(r, cfg)
			order := 0
			data, err := json.Marshal(claudeSupplyRecord{ClaudeSupplyAdmission: ClaudeSupplyAdmission{
				AccountID: a.ID, Revision: 1, State: "enabled", Platform: a.Platform, AuthType: a.Type,
				AuthorizationRef: "fixture", Order: &order, ApprovedBy: u.ID, ChangedAt: &now,
			}, Binding: s.claudeSupplyBinding(a)})
			require.NoError(t, err)
			r.raw = string(data)
			if name == "storage_unavailable" {
				s = NewSettingService(supplyStateRepositoryError{}, cfg)
			}
			if name == "malformed_record" {
				r.raw = `{"account_id":79,"state":"enabled"}`
			}
			selector := NewClaudeSupplySelector(supplyStateAccounts{a}, supplyStateKeys{key}, supplyStateSlots{}, s,
				func(context.Context, ClaudeSupplyRequest, *APIKey, *User, *Group) error { return nil }, nil)
			prepared, sent := 0, 0
			result, err := selector.Dispatch(context.Background(), req, func(ctx context.Context, account *Account, target string) (ClaudeSupplyAttempt, error) {
				prepared++
				if name == "disabled_during_prepare" {
					require.NoError(t, s.SetClaudeSupplyEnabled(ctx, a, 1, false, "", u.ID))
				}
				return ClaudeSupplyAttempt{Platform: account.Platform, AccountID: account.ID, ActualModel: target,
					Send: func(context.Context) error { sent++; return nil }}, nil
			})
			if name == "enabled" {
				require.NoError(t, err)
				require.True(t, result.Attempted)
				require.Equal(t, 1, sent)
				return
			}
			require.ErrorIs(t, err, ErrClaudeSupplyUnavailable)
			require.False(t, result.Attempted)
			require.Zero(t, sent)
			if name == "disabled_during_prepare" {
				require.Equal(t, 1, prepared)
				require.True(t, a.Schedulable)
			} else {
				require.Zero(t, prepared)
			}
		})
	}
}
