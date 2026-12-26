//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV028OrdinaryAnthropicOpenAIGroupCopy(t *testing.T) {
	const sourceID, targetID int64 = 6310, 6311
	const flag = "openai_anthropic_messages_enabled"
	for _, tt := range []struct {
		name, platform               string
		update, oauthOnly, readError bool
		want                         []int64
	}{
		{"create_filters_disabled_and_invalid_types", PlatformAnthropic, false, false, false, []int64{1, 2, 3}},
		{"update_keeps_existing_paused_binding", PlatformAnthropic, true, false, false, []int64{1, 2, 3, 4}},
		{"oauth_only_still_filters_api_key", PlatformAnthropic, true, true, false, []int64{1, 2, 4}},
		{"openai_group_unchanged", PlatformOpenAI, true, false, false, []int64{1, 2, 3, 4, 5, 6}},
		{"read_failure_does_not_clear_bindings", PlatformAnthropic, true, false, true, nil},
		{"read_failure_does_not_create_group", PlatformAnthropic, false, false, true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			accounts := &accountRepoStubForBulkUpdate{getByIDsAccounts: []*Account{
				{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth},
				{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{flag: true}},
				{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{flag: true}},
				{ID: 4, Platform: PlatformOpenAI, Type: AccountTypeOAuth, GroupIDs: []int64{targetID}, Extra: map[string]any{flag: false}},
				{ID: 5, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
				{ID: 6, Platform: PlatformOpenAI, Type: AccountTypeSetupToken, Extra: map[string]any{flag: true}},
			}}
			if tt.readError {
				accounts.getByIDsErr = errors.New("test account read failure")
			}
			var assigned []int64
			cleared := false
			groups := &groupRepoStubForAdmin{createID: targetID, getByIDByID: map[int64]*Group{
				sourceID: {ID: sourceID, Platform: tt.platform},
				targetID: {ID: targetID, Platform: tt.platform, RequireOAuthOnly: tt.oauthOnly},
			}}
			groups.getAccountIDsByGroupIDsFn = func(ids []int64) ([]int64, error) {
				require.Equal(t, []int64{sourceID}, ids)
				return []int64{1, 2, 3, 4, 5, 6}, nil
			}
			groups.bindAccountsToGroupFn = func(id int64, ids []int64) error {
				require.Equal(t, targetID, id)
				assigned = append([]int64(nil), ids...)
				return nil
			}
			groups.deleteAccountGroupsByGroupIDFn = func(id int64) (int64, error) {
				require.Equal(t, targetID, id)
				cleared = true
				return 1, nil
			}
			svc := &adminServiceImpl{accountRepo: accounts, groupRepo: groups}
			var err error
			if tt.update {
				_, err = svc.UpdateGroup(ctx, targetID, &UpdateGroupInput{CopyAccountsFromGroupIDs: []int64{sourceID}})
			} else {
				_, err = svc.CreateGroup(ctx, &CreateGroupInput{Name: "bridge fixture", Platform: tt.platform, RateMultiplier: 1, RequireOAuthOnly: tt.oauthOnly, CopyAccountsFromGroupIDs: []int64{sourceID}})
			}
			if tt.readError {
				require.ErrorContains(t, err, "test account read failure")
				require.False(t, cleared)
				require.Nil(t, groups.updated)
				require.Nil(t, groups.created)
				require.Empty(t, assigned)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, assigned)
		})
	}
}
