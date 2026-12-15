//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type openAIAnthropicHealthRepo struct {
	openAIAnthropicScheduleRepo
	parent *Account
}

func (r *openAIAnthropicHealthRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if r.parent != nil && id == r.parent.ID {
		return r.parent, nil
	}
	return r.openAIAnthropicScheduleRepo.GetByID(ctx, id)
}

func TestOpenAIAnthropicMessagesAccountHealth(t *testing.T) {
	groupID := int64(10)
	parentID := int64(50)
	group := &Group{ID: groupID, Platform: PlatformAnthropic}
	ctx := WithOpenAIAnthropicMessagesScheduling(context.Background(), groupID)
	account := Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, AccountGroups: []AccountGroup{{GroupID: groupID}}, Extra: map[string]any{testOpenAIAnthropicMessagesFlag: true}}
	now := time.Now().UTC()
	for _, tc := range []struct {
		name  string
		setup func(*Account)
	}{
		{"quota auto-pause", func(a *Account) {
			a.Extra = map[string]any{testOpenAIAnthropicMessagesFlag: true, "auto_pause_7d_threshold": 0.8,
				"codex_7d_used_percent": 95.0, "codex_usage_updated_at": now.Format(time.RFC3339),
				"codex_7d_reset_at": now.Add(time.Hour).Format(time.RFC3339)}
		}},
		{"unhealthy shadow parent", func(a *Account) { a.ParentAccountID = &parentID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh := account
			tc.setup(&fresh)
			repo := &openAIAnthropicHealthRepo{
				openAIAnthropicScheduleRepo: openAIAnthropicScheduleRepo{current: &fresh, accounts: []Account{fresh}},
				parent:                      &Account{ID: parentID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusError},
			}
			s := &GatewayService{accountRepo: repo, groupRepo: &openAIAnthropicBindingGroupRepo{groups: map[int64]*Group{groupID: group}}}
			_, err := s.RecheckOpenAIAnthropicMessagesAccount(ctx, groupID, fresh.ID)
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			accounts, _, err := s.listSchedulableAccounts(ctx, &groupID, PlatformAnthropic, false)
			require.NoError(t, err)
			require.Empty(t, accounts)
		})
	}
}
