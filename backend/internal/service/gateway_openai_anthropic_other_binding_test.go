//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV028OrdinaryAnthropicOpenAIOtherBindings(t *testing.T) {
	ctx := context.Background()
	const groupID int64 = 6296
	groups := &groupRepoStubForAdmin{getByIDByID: map[int64]*Group{groupID: {ID: groupID, Platform: PlatformAnthropic}}}
	t.Run("duplicate_cannot_create_disabled_binding", func(t *testing.T) {
		repo := newDuplicateAccountRepoStub()
		source := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, GroupIDs: []int64{groupID}}
		require.NoError(t, repo.Create(ctx, source))
		svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo, groupRepo: groups}
		_, err := svc.DuplicateAccount(ctx, source.ID, "admin:1", "")
		requireApplicationErrorReason(t, err, "OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED")
		require.Len(t, repo.accounts, 1)
	})
	t.Run("shadow_cannot_inherit_binding_without_own_opt_in", func(t *testing.T) {
		repo := newSparkShadowRepoStub()
		parent := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, GroupIDs: []int64{groupID}, Extra: map[string]any{"openai_anthropic_messages_enabled": true}}
		require.NoError(t, repo.Create(ctx, parent))
		svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
		_, err := svc.CreateShadow(ctx, parent.ID, ShadowOptions{GroupIDs: []int64{groupID}})
		requireApplicationErrorReason(t, err, "OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED")
		require.Len(t, repo.accounts, 1)
	})
}

func TestV028OrdinaryAnthropicShadowInheritsOnlyOpenAIGroups(t *testing.T) {
	ctx := context.Background()
	repo := newSparkShadowRepoStub()
	groups := &groupRepoStubForAdmin{getByIDByID: map[int64]*Group{
		1: {ID: 1, Platform: PlatformAnthropic},
		2: {ID: 2, Platform: PlatformOpenAI},
	}}
	parent := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, GroupIDs: []int64{1, 2}}
	require.NoError(t, repo.Create(ctx, parent))
	svc := &adminServiceImpl{accountRepo: repo, groupRepo: groups}
	shadow, err := svc.CreateShadow(ctx, parent.ID, ShadowOptions{})
	require.NoError(t, err)
	require.Equal(t, []int64{2}, shadow.GroupIDs)
	require.Equal(t, []int64{1, 2}, parent.GroupIDs)
}
