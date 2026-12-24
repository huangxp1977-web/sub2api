package repository

import (
	"context"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyRepo_GroupSelectIncludesPortalKeyHidden(t *testing.T) {
	t.Run("groupEntityToService maps PortalKeyHidden", func(t *testing.T) {
		got := groupEntityToService(&dbent.Group{
			ID:              1,
			Name:            "t3-hidden",
			Platform:        service.PlatformAnthropic,
			Status:          service.StatusActive,
			PortalKeyHidden: true,
		})
		require.NotNil(t, got)
		require.True(t, got.PortalKeyHidden)
	})

	t.Run("GetByKeyForAuth projection includes portal_key_hidden", func(t *testing.T) {
		repo, client := newAPIKeyRepoSQLite(t)
		ctx := context.Background()
		user := mustCreateAPIKeyRepoUser(t, ctx, client, "portal-key-hidden@test.com")

		grp, err := client.Group.Create().
			SetName("g-portal-key-hidden").
			SetPlatform(service.PlatformAnthropic).
			SetStatus(service.StatusActive).
			SetSubscriptionType(service.SubscriptionTypeStandard).
			SetRateMultiplier(1).
			SetPortalKeyHidden(true).
			Save(ctx)
		require.NoError(t, err)

		key := &service.APIKey{
			UserID:  user.ID,
			Key:     "sk-portal-key-hidden-test",
			Name:    "Hidden Group Key",
			GroupID: &grp.ID,
			Status:  service.StatusActive,
		}
		require.NoError(t, repo.Create(ctx, key))

		got, err := repo.GetByKeyForAuth(ctx, key.Key)
		require.NoError(t, err)
		require.NotNil(t, got.Group)
		require.True(t, got.Group.PortalKeyHidden)
	})

	t.Run("groupRepository Create and Update persist portal_key_hidden", func(t *testing.T) {
		_, client := newAPIKeyRepoSQLite(t)
		ctx := context.Background()
		groupRepo := newGroupRepositoryWithSQL(client, nil)

		g := &service.Group{
			Name:             "g-persist-hidden",
			Platform:         service.PlatformAnthropic,
			Status:           service.StatusActive,
			SubscriptionType: service.SubscriptionTypeStandard,
			RateMultiplier:   1.0,
			PortalKeyHidden:  true,
		}
		require.NoError(t, groupRepo.Create(ctx, g))

		loaded, err := groupRepo.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		require.True(t, loaded.PortalKeyHidden)

		loaded.PortalKeyHidden = false
		require.NoError(t, groupRepo.Update(ctx, loaded))

		reloaded, err := groupRepo.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		require.False(t, reloaded.PortalKeyHidden)
	})
}
