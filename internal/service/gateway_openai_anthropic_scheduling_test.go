//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

type openAIAnthropicScheduleRepo struct {
	AccountRepository
	accounts []Account
	current  *Account
	readErr  error
}

func (r *openAIAnthropicScheduleRepo) ListSchedulableByGroupIDAndPlatforms(_ context.Context, _ int64, platforms []string) ([]Account, error) {
	var out []Account
	for _, account := range r.accounts {
		for _, platform := range platforms {
			if account.Platform == platform {
				out = append(out, account)
			}
		}
	}
	return out, nil
}

func (r *openAIAnthropicScheduleRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]Account, error) {
	return r.ListSchedulableByGroupIDAndPlatforms(ctx, groupID, []string{platform})
}

func (r *openAIAnthropicScheduleRepo) GetByID(context.Context, int64) (*Account, error) {
	return r.current, r.readErr
}

func TestOpenAIAnthropicMessagesScheduling(t *testing.T) {
	groupID := int64(10)
	group := &Group{ID: groupID, Platform: PlatformAnthropic}
	binding := []AccountGroup{{GroupID: groupID}}
	openAI := Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, AccountGroups: binding, Extra: map[string]any{testOpenAIAnthropicMessagesFlag: true}}
	apiKey := openAI
	apiKey.ID = 3
	apiKey.Type = AccountTypeAPIKey
	disabled := openAI
	disabled.ID = 4
	disabled.Extra = nil
	repo := &openAIAnthropicScheduleRepo{accounts: []Account{
		{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, AccountGroups: binding},
		openAI, apiKey, disabled,
	}, current: &openAI}
	svc := &GatewayService{accountRepo: repo, groupRepo: &openAIAnthropicBindingGroupRepo{groups: map[int64]*Group{groupID: group}}}
	// Wire-compatible context key; used here so discovery can be tested before the new helper exists.
	ctx := context.WithValue(context.Background(), ctxkey.Key("ctx_openai_anthropic_messages_group"), groupID)
	ids := func(accounts []Account) []int64 {
		out := make([]int64, 0, len(accounts))
		for _, account := range accounts {
			out = append(out, account.ID)
		}
		return out
	}
	t.Run("only marked Messages adds enabled OpenAI accounts", func(t *testing.T) {
		accounts, mixed, err := svc.listSchedulableAccounts(ctx, &groupID, PlatformAnthropic, false)
		require.NoError(t, err)
		require.True(t, mixed)
		require.Equal(t, []int64{1, 2, 3}, ids(accounts))
	})
	t.Run("other requests and forced Anthropic do not add candidates", func(t *testing.T) {
		accounts, _, err := svc.listSchedulableAccounts(context.Background(), &groupID, PlatformAnthropic, false)
		require.NoError(t, err)
		require.Equal(t, []int64{1}, ids(accounts))
		accounts, _, err = svc.listSchedulableAccounts(ctx, &groupID, PlatformAnthropic, true)
		require.NoError(t, err)
		require.Equal(t, []int64{1}, ids(accounts))
	})
	t.Run("authoritative recheck rejects stale eligibility", func(t *testing.T) {
		rechecker, ok := any(svc).(interface {
			RecheckOpenAIAnthropicMessagesAccount(context.Context, int64, int64) (*Account, error)
		})
		require.True(t, ok, "the dispatcher needs an authoritative recheck")
		fresh, err := rechecker.RecheckOpenAIAnthropicMessagesAccount(ctx, groupID, openAI.ID)
		require.NoError(t, err)
		require.Equal(t, openAI.ID, fresh.ID)
		off := openAI
		off.Extra = nil
		repo.current = &off
		_, err = rechecker.RecheckOpenAIAnthropicMessagesAccount(ctx, groupID, openAI.ID)
		require.Error(t, err)
		unbound := openAI
		unbound.AccountGroups = nil
		repo.current = &unbound
		_, err = rechecker.RecheckOpenAIAnthropicMessagesAccount(ctx, groupID, openAI.ID)
		require.Error(t, err)
		repo.readErr = errors.New("account store unavailable")
		_, err = rechecker.RecheckOpenAIAnthropicMessagesAccount(ctx, groupID, openAI.ID)
		require.ErrorIs(t, err, repo.readErr)
	})
	t.Run("native OpenAI fallback does not need bridge opt-in", func(t *testing.T) {
		fallbackID := int64(20)
		original := &Group{ID: groupID, Platform: PlatformAnthropic, ClaudeCodeOnly: true, FallbackGroupID: &fallbackID, Hydrated: true}
		fallback := &Group{ID: fallbackID, Platform: PlatformOpenAI, Hydrated: true}
		account := Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, AccountGroups: []AccountGroup{{GroupID: fallbackID}}}
		s := &GatewayService{
			accountRepo: &openAIAnthropicScheduleRepo{accounts: []Account{account}},
			groupRepo:   &openAIAnthropicBindingGroupRepo{groups: map[int64]*Group{groupID: original, fallbackID: fallback}},
		}
		selected, err := s.SelectAccountWithLoadAwareness(ctx, &groupID, "", "gpt-5", nil, "", 0)
		require.NoError(t, err)
		require.Equal(t, account.ID, selected.Account.ID)
	})

}
