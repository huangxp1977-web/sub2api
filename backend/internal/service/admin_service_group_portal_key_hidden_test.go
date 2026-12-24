package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type portalKeyHiddenGroupRepoStub struct {
	GroupRepository
	created *Group
	stored  *Group
	updated *Group
}

func (r *portalKeyHiddenGroupRepoStub) Create(_ context.Context, g *Group) error {
	cp := *g
	r.created = &cp
	return nil
}

func (r *portalKeyHiddenGroupRepoStub) GetByID(_ context.Context, id int64) (*Group, error) {
	cp := *r.stored
	cp.ID = id
	return &cp, nil
}

func (r *portalKeyHiddenGroupRepoStub) Update(_ context.Context, g *Group) error {
	cp := *g
	r.updated = &cp
	r.stored = &cp
	return nil
}

func TestAdminService_Group_PortalKeyHidden(t *testing.T) {
	t.Run("CreateGroup propagates PortalKeyHidden", func(t *testing.T) {
		repo := &portalKeyHiddenGroupRepoStub{}
		svc := &adminServiceImpl{groupRepo: repo}

		created, err := svc.CreateGroup(context.Background(), &CreateGroupInput{
			Name:            "t3-g",
			Platform:        PlatformAnthropic,
			RateMultiplier:  1.0,
			PortalKeyHidden: true,
		})
		require.NoError(t, err)
		require.True(t, created.PortalKeyHidden)
		require.NotNil(t, repo.created)
		require.True(t, repo.created.PortalKeyHidden)
	})

	t.Run("UpdateGroup preserves PortalKeyHidden when nil and updates when set", func(t *testing.T) {
		repo := &portalKeyHiddenGroupRepoStub{
			stored: &Group{
				ID:               10,
				Name:             "t3-g",
				Platform:         PlatformAnthropic,
				Status:           StatusActive,
				SubscriptionType: SubscriptionTypeStandard,
				RateMultiplier:   1.0,
				PortalKeyHidden:  true,
			},
		}
		svc := &adminServiceImpl{groupRepo: repo}

		got, err := svc.UpdateGroup(context.Background(), 10, &UpdateGroupInput{Name: "renamed"})
		require.NoError(t, err)
		require.True(t, got.PortalKeyHidden)
		require.True(t, repo.updated.PortalKeyHidden)

		falseVal := false
		got, err = svc.UpdateGroup(context.Background(), 10, &UpdateGroupInput{PortalKeyHidden: &falseVal})
		require.NoError(t, err)
		require.False(t, got.PortalKeyHidden)
		require.False(t, repo.updated.PortalKeyHidden)

		trueVal := true
		got, err = svc.UpdateGroup(context.Background(), 10, &UpdateGroupInput{PortalKeyHidden: &trueVal})
		require.NoError(t, err)
		require.True(t, got.PortalKeyHidden)
		require.True(t, repo.updated.PortalKeyHidden)
	})
}
