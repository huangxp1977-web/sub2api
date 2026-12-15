//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

const testOpenAIAnthropicMessagesFlag = "openai_anthropic_messages_enabled"

type openAIAnthropicBindingAccountRepo struct {
	longContextBillingRepoStub
	bound []int64
}

func (r *openAIAnthropicBindingAccountRepo) BindGroups(_ context.Context, _ int64, ids []int64) error {
	r.bound = append([]int64(nil), ids...)
	return nil
}

type openAIAnthropicBindingGroupRepo struct {
	GroupRepository
	groups map[int64]*Group
}

func (r *openAIAnthropicBindingGroupRepo) GetByID(_ context.Context, id int64) (*Group, error) {
	if g := r.groups[id]; g != nil {
		return g, nil
	}
	return nil, ErrGroupNotFound
}

func (r *openAIAnthropicBindingGroupRepo) GetByIDLite(ctx context.Context, id int64) (*Group, error) {
	return r.GetByID(ctx, id)
}

func TestOpenAIAnthropicMessagesBinding(t *testing.T) {
	ctx := context.Background()
	groups := &openAIAnthropicBindingGroupRepo{groups: map[int64]*Group{
		10: {ID: 10, Platform: PlatformAnthropic},
		11: {ID: 11, Platform: PlatformAnthropic},
		12: {ID: 12, Platform: PlatformAnthropic, RequireOAuthOnly: true},
		20: {ID: 20, Platform: PlatformOpenAI},
	}}

	for _, tt := range []struct {
		name, accountType string
		groupID           int64
		extra             map[string]any
		wantOK            bool
	}{
		{"OAuth enabled", AccountTypeOAuth, 10, map[string]any{testOpenAIAnthropicMessagesFlag: true}, true},
		{"API key enabled", AccountTypeAPIKey, 10, map[string]any{testOpenAIAnthropicMessagesFlag: true}, true},
		{"missing opt-in", AccountTypeAPIKey, 10, nil, false},
		{"explicit off", AccountTypeOAuth, 10, map[string]any{testOpenAIAnthropicMessagesFlag: false}, false},
		{"invalid boolean", AccountTypeAPIKey, 10, map[string]any{testOpenAIAnthropicMessagesFlag: "true"}, false},
		{"unsupported type", AccountTypeSetupToken, 10, map[string]any{testOpenAIAnthropicMessagesFlag: true}, false},
		{"OAuth-only group", AccountTypeAPIKey, 12, map[string]any{testOpenAIAnthropicMessagesFlag: true}, false},
		{"ordinary OpenAI group", AccountTypeAPIKey, 20, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &openAIAnthropicBindingAccountRepo{}
			svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
			_, err := svc.CreateAccount(ctx, &CreateAccountInput{
				Platform: PlatformOpenAI, Type: tt.accountType, Extra: tt.extra,
				GroupIDs: []int64{tt.groupID}, SkipDefaultGroupBind: true,
			})
			if tt.wantOK {
				require.NoError(t, err)
				require.Equal(t, []int64{tt.groupID}, repo.bound)
			} else {
				require.Error(t, err)
				require.Nil(t, repo.createdAccount)
				require.Empty(t, repo.bound)
			}
		})
	}

	t.Run("bulk cannot bypass opt-in with skip mixed channel check", func(t *testing.T) {
		repo := &openAIAnthropicBindingAccountRepo{}
		repo.account = &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
		ids := []int64{10}
		_, err := svc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{AccountIDs: []int64{1}, GroupIDs: &ids, SkipMixedChannelCheck: true})
		require.Error(t, err)
		require.Zero(t, repo.bulkUpdateCalls)
		require.Empty(t, repo.bound)
	})

	t.Run("direct create cannot leave an account on rejected binding", func(t *testing.T) {
		repo := &openAIAnthropicBindingAccountRepo{}
		svc := &AccountService{accountRepo: repo, groupRepo: groups}
		_, err := svc.Create(ctx, CreateAccountRequest{Platform: PlatformOpenAI, Type: AccountTypeOAuth, GroupIDs: []int64{10}})
		require.Error(t, err)
		require.Nil(t, repo.createdAccount)
		require.Empty(t, repo.bound)
	})

	t.Run("extra-only patch rejects non-booleans", func(t *testing.T) {
		repo := &openAIAnthropicBindingAccountRepo{}
		repo.account = &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
		require.Error(t, svc.UpdateAccountExtra(ctx, 1, map[string]any{testOpenAIAnthropicMessagesFlag: "true"}))
		require.Zero(t, repo.updateExtraCalls)
	})

	for _, tt := range []struct {
		name   string
		ids    []int64
		extra  map[string]any
		wantOK bool
		wantOn bool
	}{
		{"close with existing binding", []int64{10}, map[string]any{testOpenAIAnthropicMessagesFlag: false}, true, false},
		{"close and add another group", []int64{10, 11}, map[string]any{testOpenAIAnthropicMessagesFlag: false}, false, true},
		{"omitted retains opt-in", []int64{10, 11}, map[string]any{"other": true}, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &openAIAnthropicBindingAccountRepo{}
			repo.account = &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, GroupIDs: []int64{10}, Extra: map[string]any{testOpenAIAnthropicMessagesFlag: true}}
			svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
			result, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{GroupIDs: &tt.ids, Extra: tt.extra})
			if !tt.wantOK {
				require.Error(t, err)
				require.Empty(t, repo.bound)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantOn, result.Extra[testOpenAIAnthropicMessagesFlag])
			require.Equal(t, tt.ids, repo.bound)
		})
	}
}
