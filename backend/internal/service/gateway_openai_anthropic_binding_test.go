//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type ordinaryBridgeExtraRepo struct {
	accountRepoStubForBulkUpdate
	writes int
}

func (r *ordinaryBridgeExtraRepo) UpdateExtra(context.Context, int64, map[string]any) error {
	r.writes++
	return nil
}

func TestV028OrdinaryAnthropicGroupOpenAIAdminBinding(t *testing.T) {
	ctx := context.Background()
	const flag = "openai_anthropic_messages_enabled"
	const accountID, groupID, otherGroupID int64 = 6290, 6291, 6292
	groups := &groupRepoStubForAdmin{getByIDByID: map[int64]*Group{
		groupID:      {ID: groupID, Platform: PlatformAnthropic},
		otherGroupID: {ID: otherGroupID, Platform: PlatformAnthropic},
	}}
	for _, tt := range []struct {
		name, typ, reason string
		extra             map[string]any
	}{
		{"oauth_enabled", AccountTypeOAuth, "", map[string]any{flag: true}},
		{"api_key_enabled", AccountTypeAPIKey, "", map[string]any{flag: true}},
		{"missing_opt_in", AccountTypeOAuth, "OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED", nil},
		{"explicit_off", AccountTypeAPIKey, "OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED", map[string]any{flag: false}},
		{"invalid_boolean", AccountTypeOAuth, "INVALID_OPENAI_ANTHROPIC_MESSAGES_ENABLED", map[string]any{flag: "true"}},
		{"unsupported_type", AccountTypeSetupToken, "OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED", map[string]any{flag: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &accountRepoStubForBulkUpdate{createID: accountID}
			svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
			_, err := svc.CreateAccount(ctx, &CreateAccountInput{Platform: PlatformOpenAI, Type: tt.typ, Extra: tt.extra, GroupIDs: []int64{groupID}, SkipMixedChannelCheck: true, SkipDefaultGroupBind: true})
			if tt.reason == "" {
				require.NoError(t, err)
				require.Equal(t, []int64{groupID}, repo.bindGroupsByAccount[accountID])
				return
			}
			requireApplicationErrorReason(t, err, tt.reason)
			require.Nil(t, repo.createAccount)
			require.Empty(t, repo.bindGroupsByAccount)
		})
	}
	for _, tt := range []struct {
		name, reason string
		extra        map[string]any
		ids          []int64
		wantOn       bool
	}{
		{"omitted_preserves_existing_switch", "", map[string]any{"other": true}, []int64{groupID, otherGroupID}, true},
		{"closing_keeps_existing_binding", "", map[string]any{flag: false}, []int64{groupID}, false},
		{"closing_cannot_add_binding", "OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED", map[string]any{flag: false}, []int64{groupID, otherGroupID}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &accountRepoStubForBulkUpdate{getByIDAccounts: map[int64]*Account{
				accountID: {ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, GroupIDs: []int64{groupID}, Extra: map[string]any{flag: true}},
			}}
			svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
			updated, err := svc.UpdateAccount(ctx, accountID, &UpdateAccountInput{Extra: tt.extra, GroupIDs: &tt.ids, SkipMixedChannelCheck: true})
			if tt.reason != "" {
				requireApplicationErrorReason(t, err, tt.reason)
				require.Empty(t, repo.updatedAccounts)
				require.Empty(t, repo.bindGroupsByAccount)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantOn, updated.Extra[flag])
			require.Equal(t, tt.ids, repo.bindGroupsByAccount[accountID])
		})
	}
	t.Run("bulk_cannot_bypass_opt_in", func(t *testing.T) {
		repo := &accountRepoStubForBulkUpdate{getByIDsAccounts: []*Account{{ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeOAuth}}}
		svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
		ids := []int64{groupID}
		_, err := svc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{AccountIDs: []int64{accountID}, GroupIDs: &ids, SkipMixedChannelCheck: true})
		requireApplicationErrorReason(t, err, "OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED")
		require.Zero(t, repo.bulkUpdateCalls)
		require.Empty(t, repo.bindGroupsByAccount)
	})
	t.Run("direct_create_and_update_cannot_bypass_opt_in", func(t *testing.T) {
		repo := &accountRepoStubForBulkUpdate{createID: accountID, getByIDAccounts: map[int64]*Account{accountID: {ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeOAuth}}}
		svc := &AccountService{accountRepo: repo, groupRepo: groups}
		_, err := svc.Create(ctx, CreateAccountRequest{Platform: PlatformOpenAI, Type: AccountTypeOAuth, GroupIDs: []int64{groupID}})
		requireApplicationErrorReason(t, err, "OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED")
		require.Nil(t, repo.createAccount)
		ids := []int64{groupID}
		_, err = svc.Update(ctx, accountID, UpdateAccountRequest{GroupIDs: &ids})
		requireApplicationErrorReason(t, err, "OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED")
		require.Empty(t, repo.updatedAccounts)
		require.Empty(t, repo.bindGroupsByAccount)
	})
	t.Run("extra_only_rejects_invalid_type", func(t *testing.T) {
		repo := &ordinaryBridgeExtraRepo{accountRepoStubForBulkUpdate: accountRepoStubForBulkUpdate{getByIDAccounts: map[int64]*Account{accountID: {ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeOAuth}}}}
		svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
		requireApplicationErrorReason(t, svc.UpdateAccountExtra(ctx, accountID, map[string]any{flag: "true"}), "INVALID_OPENAI_ANTHROPIC_MESSAGES_ENABLED")
		require.Zero(t, repo.writes)
	})
	t.Run("api_key_rejected_for_oauth_only_group", func(t *testing.T) {
		const groupID int64 = 6281
		repo := &accountRepoStubForBulkUpdate{createID: 6282}
		groups := &groupRepoStubForAdmin{getByIDByID: map[int64]*Group{
			groupID: {ID: groupID, Platform: PlatformAnthropic, Status: StatusActive, RequireOAuthOnly: true},
		}}
		svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
		_, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
			Name: "isolated fixture", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Concurrency: 1, GroupIDs: []int64{groupID}, SkipDefaultGroupBind: true,
			// Confirmation of a mixed-channel warning does not grant OAuth-only eligibility.
			SkipMixedChannelCheck: true, Extra: map[string]any{"openai_anthropic_messages_enabled": true},
		})
		require.ErrorContains(t, err, "OAuth")
		require.Nil(t, repo.createAccount)
		require.Empty(t, repo.bindGroupsByAccount)
	})
	t.Run("enable_without_changing_groups_still_checks_effective_binding", func(t *testing.T) {
		const groupID, accountID int64 = 6281, 6282
		repo := &accountRepoStubForBulkUpdate{getByIDAccounts: map[int64]*Account{
			accountID: {ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, GroupIDs: []int64{groupID}},
		}}
		groups := &groupRepoStubForAdmin{getByIDByID: map[int64]*Group{
			groupID: {ID: groupID, Platform: PlatformAnthropic, Status: StatusActive, RequireOAuthOnly: true},
		}}
		svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
		_, err := svc.UpdateAccount(context.Background(), accountID, &UpdateAccountInput{Extra: map[string]any{"openai_anthropic_messages_enabled": true}})
		require.ErrorContains(t, err, "OAuth")
		require.Empty(t, repo.updatedAccounts)
		require.Empty(t, repo.bindGroupsByAccount)
	})
	t.Run("bulk_binding_checks_before_any_write", func(t *testing.T) {
		const groupID, accountID int64 = 6281, 6282
		repo := &accountRepoStubForBulkUpdate{getByIDsAccounts: []*Account{{
			ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
			Extra: map[string]any{"openai_anthropic_messages_enabled": true},
		}}}
		groups := &groupRepoStubForAdmin{getByIDByID: map[int64]*Group{
			groupID: {ID: groupID, Platform: PlatformAnthropic, Status: StatusActive, RequireOAuthOnly: true},
		}}
		svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
		ids := []int64{groupID}
		_, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{AccountIDs: []int64{accountID}, GroupIDs: &ids, SkipMixedChannelCheck: true})
		require.ErrorContains(t, err, "OAuth")
		require.Zero(t, repo.bulkUpdateCalls)
		require.Empty(t, repo.bindGroupsByAccount)
	})
}

type ordinaryBridgeCountingGroups struct {
	groupRepoStubForAdmin
	reads int
}

func (g *ordinaryBridgeCountingGroups) GetByIDLite(ctx context.Context, id int64) (*Group, error) {
	g.reads++
	return g.groupRepoStubForAdmin.GetByIDLite(ctx, id)
}

func TestV028OrdinaryAnthropicBulkReadsEachTargetOnce(t *testing.T) {
	const groupID = int64(6297)
	groups := &ordinaryBridgeCountingGroups{groupRepoStubForAdmin: groupRepoStubForAdmin{getByIDByID: map[int64]*Group{groupID: {ID: groupID, Platform: PlatformAnthropic}}}}
	repo := &accountRepoStubForBulkUpdate{getByIDsAccounts: []*Account{
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{"openai_anthropic_messages_enabled": true}},
		{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{"openai_anthropic_messages_enabled": true}},
	}}
	svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
	ids := []int64{groupID}
	_, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{AccountIDs: []int64{1, 2}, GroupIDs: &ids, SkipMixedChannelCheck: true})
	require.NoError(t, err)
	require.Equal(t, 1, groups.reads)
	require.Equal(t, ids, repo.bindGroupsByAccount[1])
	require.Equal(t, ids, repo.bindGroupsByAccount[2])
}
