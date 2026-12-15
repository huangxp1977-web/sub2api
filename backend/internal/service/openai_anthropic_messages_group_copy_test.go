//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIAnthropicMessagesGroupCopy(t *testing.T) {
	ctx := context.Background()
	for _, creating := range []bool{true, false} {
		name := "update existing group"
		if creating {
			name = "create group"
		}
		t.Run(name, func(t *testing.T) {
			var bound []int64
			groups := &groupRepoStubForAdmin{
				createID: 5,
				getByIDByID: map[int64]*Group{
					5: {ID: 5, Platform: PlatformAnthropic, RateMultiplier: 1},
					6: {ID: 6, Platform: PlatformAnthropic, RateMultiplier: 1},
				},
				getAccountIDsByGroupIDsFn:      func([]int64) ([]int64, error) { return []int64{1, 2, 3, 4}, nil },
				deleteAccountGroupsByGroupIDFn: func(int64) (int64, error) { return 1, nil },
				bindAccountsToGroupFn:          func(_ int64, ids []int64) error { bound = ids; return nil },
			}
			accounts := &longContextBillingRepoStub{accounts: []*Account{
				{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey},
				{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
				{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{testOpenAIAnthropicMessagesFlag: true}},
				{ID: 4, Platform: PlatformOpenAI, Type: AccountTypeOAuth, GroupIDs: []int64{5}},
			}}
			svc := &adminServiceImpl{groupRepo: groups, accountRepo: accounts}
			if creating {
				_, err := svc.CreateGroup(ctx, &CreateGroupInput{Name: "test", Platform: PlatformAnthropic, RateMultiplier: 1, CopyAccountsFromGroupIDs: []int64{6}})
				require.NoError(t, err)
				require.Equal(t, []int64{1, 3}, bound)
			} else {
				_, err := svc.UpdateGroup(ctx, 5, &UpdateGroupInput{CopyAccountsFromGroupIDs: []int64{6}})
				require.NoError(t, err)
				require.Equal(t, []int64{1, 3, 4}, bound)
			}
		})
	}

	t.Run("a newly created shadow does not inherit Anthropic opt-in", func(t *testing.T) {
		repo := newSparkShadowRepoStub()
		groups := &openAIAnthropicBindingGroupRepo{groups: map[int64]*Group{
			5: {ID: 5, Platform: PlatformAnthropic}, 6: {ID: 6, Platform: PlatformOpenAI},
		}}
		svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
		parent := &Account{Name: "parent", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
			GroupIDs: []int64{5, 6}, Credentials: map[string]any{"chatgpt_account_id": "fixture"},
			Extra: map[string]any{testOpenAIAnthropicMessagesFlag: true}}
		require.NoError(t, repo.Create(ctx, parent))
		shadow, err := svc.CreateShadow(ctx, parent.ID, ShadowOptions{})
		require.NoError(t, err)
		require.Equal(t, []int64{6}, shadow.GroupIDs)
	})
}
