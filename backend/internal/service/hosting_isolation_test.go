package service

import (
	"context"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type hostingIsolationGroupRepo struct {
	AdminGroupRepository
	groups  map[int64]*Group
	created *Group
	updated *Group
	nextID  int64
}

func newHostingIsolationGroupRepo(groups ...*Group) *hostingIsolationGroupRepo {
	m := make(map[int64]*Group, len(groups))
	for _, g := range groups {
		cp := *g
		m[g.ID] = &cp
	}
	return &hostingIsolationGroupRepo{groups: m, nextID: 200}
}

func (r *hostingIsolationGroupRepo) Create(_ context.Context, g *Group) error {
	r.nextID++
	g.ID = r.nextID
	cp := *g
	r.created = &cp
	r.groups[g.ID] = &cp
	return nil
}

func (r *hostingIsolationGroupRepo) GetByID(_ context.Context, id int64) (*Group, error) {
	g, ok := r.groups[id]
	if !ok {
		return nil, ErrGroupNotFound
	}
	cp := *g
	return &cp, nil
}

func (r *hostingIsolationGroupRepo) GetByIDLite(ctx context.Context, id int64) (*Group, error) {
	return r.GetByID(ctx, id)
}

func (r *hostingIsolationGroupRepo) Update(_ context.Context, g *Group) error {
	cp := *g
	r.updated = &cp
	r.groups[g.ID] = &cp
	return nil
}

type hostingIsolationUserRepo struct {
	UserRepository
	user           *User
	addGroupCalled bool
	addedGroupID   int64
}

func (r *hostingIsolationUserRepo) GetByID(_ context.Context, _ int64) (*User, error) {
	cp := *r.user
	cp.AllowedGroups = append([]int64(nil), r.user.AllowedGroups...)
	return &cp, nil
}

func (r *hostingIsolationUserRepo) AddGroupToAllowedGroups(_ context.Context, _ int64, groupID int64) error {
	r.addGroupCalled = true
	r.addedGroupID = groupID
	return nil
}

type hostingIsolationAPIKeyRepo struct {
	APIKeyRepository
	key     *APIKey
	created *APIKey
	updated *APIKey
}

func (r *hostingIsolationAPIKeyRepo) Create(_ context.Context, key *APIKey) error {
	cp := *key
	r.created = &cp
	return nil
}

func (r *hostingIsolationAPIKeyRepo) GetByID(_ context.Context, _ int64) (*APIKey, error) {
	cp := *r.key
	return &cp, nil
}

func (r *hostingIsolationAPIKeyRepo) Update(_ context.Context, key *APIKey, _ APIKeyUpdateFields) error {
	cp := *key
	r.updated = &cp
	return nil
}

type hostingIsolationSubRepo struct {
	UserSubscriptionRepository
	called bool
	active bool
}

func (r *hostingIsolationSubRepo) GetActiveByUserIDAndGroupID(_ context.Context, _, _ int64) (*UserSubscription, error) {
	r.called = true
	if r.active {
		return &UserSubscription{ID: 1}, nil
	}
	return nil, ErrSubscriptionNotFound
}

func TestAdminGroup_HostingFallbackGroupForbidden(t *testing.T) {
	stdID := int64(21)
	stdGroup := &Group{
		ID:               stdID,
		Name:             "std-target",
		Platform:         PlatformAnthropic,
		Status:           StatusActive,
		RateMultiplier:   1,
		SubscriptionType: SubscriptionTypeStandard,
	}
	hostingWithFallback := &Group{
		ID:               30,
		Name:             "std-converting",
		Platform:         PlatformAnthropic,
		Status:           StatusActive,
		RateMultiplier:   1,
		SubscriptionType: SubscriptionTypeStandard,
		FallbackGroupID:  &stdID,
	}
	existingHosting := &Group{
		ID:               31,
		Name:             "hosting-existing",
		Platform:         PlatformAnthropic,
		Status:           StatusActive,
		RateMultiplier:   1,
		IsExclusive:      true,
		SubscriptionType: SubscriptionTypeHosting,
	}

	t.Run("create rejects fallback_group_id on hosting group", func(t *testing.T) {
		repo := newHostingIsolationGroupRepo(stdGroup)
		svc := &adminServiceImpl{groupRepo: repo}
		_, err := svc.CreateGroup(context.Background(), &CreateGroupInput{
			Name:             "h-new",
			Platform:         PlatformAnthropic,
			RateMultiplier:   1,
			SubscriptionType: SubscriptionTypeHosting,
			FallbackGroupID:  &stdID,
		})
		require.Error(t, err)
		require.Equal(t, "FALLBACK_GROUP_UNSUPPORTED", infraerrors.Reason(err))
		require.Nil(t, repo.created)
	})

	t.Run("update rejects fallback_group_id on hosting group", func(t *testing.T) {
		repo := newHostingIsolationGroupRepo(stdGroup, existingHosting)
		svc := &adminServiceImpl{groupRepo: repo}
		_, err := svc.UpdateGroup(context.Background(), existingHosting.ID, &UpdateGroupInput{
			FallbackGroupID: &stdID,
		})
		require.Error(t, err)
		require.Equal(t, "FALLBACK_GROUP_UNSUPPORTED", infraerrors.Reason(err))
		require.Nil(t, repo.updated)
	})

	t.Run("update clears pre-existing fallback_group_id when converting to hosting", func(t *testing.T) {
		repo := newHostingIsolationGroupRepo(stdGroup, hostingWithFallback)
		svc := &adminServiceImpl{groupRepo: repo}
		updated, err := svc.UpdateGroup(context.Background(), hostingWithFallback.ID, &UpdateGroupInput{
			SubscriptionType: SubscriptionTypeHosting,
		})
		require.NoError(t, err)
		require.True(t, updated.IsHostingType())
		require.Nil(t, updated.FallbackGroupID)
		require.Nil(t, repo.updated.FallbackGroupID)
	})
}

func TestAdminGroup_SingleActiveHostingGroupPerUser(t *testing.T) {
	hosting1 := &Group{ID: 101, Name: "h1", Platform: PlatformAnthropic, Status: StatusActive, IsExclusive: true, SubscriptionType: SubscriptionTypeHosting}
	hosting2 := &Group{ID: 102, Name: "h2", Platform: PlatformAnthropic, Status: StatusActive, IsExclusive: true, SubscriptionType: SubscriptionTypeHosting}
	inactiveHosting := &Group{ID: 103, Name: "h3-inactive", Platform: PlatformAnthropic, Status: StatusDisabled, IsExclusive: true, SubscriptionType: SubscriptionTypeHosting}

	t.Run("create api key grants first active hosting group without touching subscriptions", func(t *testing.T) {
		groupRepo := newHostingIsolationGroupRepo(hosting1)
		userRepo := &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive, AllowedGroups: []int64{}}}
		keyRepo := &hostingIsolationAPIKeyRepo{}
		subRepo := &hostingIsolationSubRepo{}
		svc := &adminServiceImpl{groupRepo: groupRepo, userRepo: userRepo, apiKeyRepo: keyRepo, userSubRepo: subRepo}

		gid := hosting1.ID
		created, err := svc.AdminCreateUserAPIKey(context.Background(), 7, AdminCreateUserAPIKeyInput{Name: "k1", GroupID: &gid})
		require.NoError(t, err)
		require.NotNil(t, created)
		require.True(t, userRepo.addGroupCalled)
		require.Equal(t, hosting1.ID, userRepo.addedGroupID)
		require.False(t, subRepo.called)
	})

	t.Run("create api key rejects second active hosting group", func(t *testing.T) {
		groupRepo := newHostingIsolationGroupRepo(hosting1, hosting2)
		userRepo := &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive, AllowedGroups: []int64{hosting1.ID}}}
		keyRepo := &hostingIsolationAPIKeyRepo{}
		subRepo := &hostingIsolationSubRepo{}
		svc := &adminServiceImpl{groupRepo: groupRepo, userRepo: userRepo, apiKeyRepo: keyRepo, userSubRepo: subRepo}

		gid := hosting2.ID
		_, err := svc.AdminCreateUserAPIKey(context.Background(), 7, AdminCreateUserAPIKeyInput{Name: "k2", GroupID: &gid})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "USER_HOSTING_GROUP_LIMIT_EXCEEDED", infraerrors.Reason(err))
		require.False(t, userRepo.addGroupCalled)
		require.Nil(t, keyRepo.created)
		require.False(t, subRepo.called)
	})

	t.Run("create api key allows same active hosting group and ignores inactive hosting group", func(t *testing.T) {
		groupRepo := newHostingIsolationGroupRepo(hosting1, inactiveHosting)
		userRepo := &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive, AllowedGroups: []int64{hosting1.ID, inactiveHosting.ID}}}
		keyRepo := &hostingIsolationAPIKeyRepo{}
		svc := &adminServiceImpl{groupRepo: groupRepo, userRepo: userRepo, apiKeyRepo: keyRepo}

		gid := hosting1.ID
		_, err := svc.AdminCreateUserAPIKey(context.Background(), 7, AdminCreateUserAPIKeyInput{Name: "k3", GroupID: &gid})
		require.NoError(t, err)
		require.True(t, userRepo.addGroupCalled)
	})

	t.Run("update api key group rejects second active hosting group", func(t *testing.T) {
		groupRepo := newHostingIsolationGroupRepo(hosting1, hosting2)
		userRepo := &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive, AllowedGroups: []int64{hosting1.ID}}}
		keyRepo := &hostingIsolationAPIKeyRepo{key: &APIKey{ID: 55, UserID: 7, Key: "sk-55"}}
		svc := &adminServiceImpl{groupRepo: groupRepo, userRepo: userRepo, apiKeyRepo: keyRepo}

		gid := hosting2.ID
		_, err := svc.AdminUpdateAPIKeyGroupID(context.Background(), 55, &gid)
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "USER_HOSTING_GROUP_LIMIT_EXCEEDED", infraerrors.Reason(err))
		require.False(t, userRepo.addGroupCalled)
		require.Nil(t, keyRepo.updated)
	})

	t.Run("update api key group grants first active hosting group without touching subscriptions", func(t *testing.T) {
		groupRepo := newHostingIsolationGroupRepo(hosting1)
		userRepo := &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive, AllowedGroups: []int64{}}}
		keyRepo := &hostingIsolationAPIKeyRepo{key: &APIKey{ID: 56, UserID: 7, Key: "sk-56"}}
		subRepo := &hostingIsolationSubRepo{}
		svc := &adminServiceImpl{groupRepo: groupRepo, userRepo: userRepo, apiKeyRepo: keyRepo, userSubRepo: subRepo}

		gid := hosting1.ID
		res, err := svc.AdminUpdateAPIKeyGroupID(context.Background(), 56, &gid)
		require.NoError(t, err)
		require.True(t, res.AutoGrantedGroupAccess)
		require.True(t, userRepo.addGroupCalled)
		require.False(t, subRepo.called)
	})

	t.Run("replace user group rejects hosting target", func(t *testing.T) {
		groupRepo := newHostingIsolationGroupRepo(hosting2)
		svc := &adminServiceImpl{groupRepo: groupRepo}
		_, err := svc.ReplaceUserGroup(context.Background(), 7, 1, hosting2.ID)
		require.Error(t, err)
		require.Equal(t, "GROUP_IS_HOSTING", infraerrors.Reason(err))
	})
}

func TestAPIKeyService_CanUserBindGroup_ThreeState(t *testing.T) {
	subRepo := &hostingIsolationSubRepo{active: true}
	svc := &APIKeyService{userSubRepo: subRepo}

	hostingGroup := &Group{ID: 10, SubscriptionType: SubscriptionTypeHosting, IsExclusive: false}
	userAllowed := &User{ID: 1, AllowedGroups: []int64{10}}
	userDenied := &User{ID: 2, AllowedGroups: []int64{}}

	require.True(t, svc.canUserBindGroup(context.Background(), userAllowed, hostingGroup))
	require.False(t, subRepo.called, "hosting group bind check must not query subscriptions")
	require.False(t, svc.canUserBindGroup(context.Background(), userDenied, hostingGroup))
	require.False(t, subRepo.called)

	require.True(t, svc.canUserBindGroupInternal(userAllowed, hostingGroup, map[int64]bool{}))
	require.False(t, svc.canUserBindGroupInternal(userDenied, hostingGroup, map[int64]bool{10: true}))

	unknownGroup := &Group{ID: 11, SubscriptionType: "mystery_mode", IsExclusive: false}
	require.False(t, svc.canUserBindGroup(context.Background(), userAllowed, unknownGroup))
	require.False(t, svc.canUserBindGroupInternal(userAllowed, unknownGroup, map[int64]bool{11: true}))

	stdPublic := &Group{ID: 12, SubscriptionType: SubscriptionTypeStandard, IsExclusive: false}
	require.True(t, svc.canUserBindGroup(context.Background(), userDenied, stdPublic))

	subGroup := &Group{ID: 13, SubscriptionType: SubscriptionTypeSubscription, IsExclusive: true}
	require.True(t, svc.canUserBindGroup(context.Background(), userDenied, subGroup))
	require.True(t, subRepo.called)
}
