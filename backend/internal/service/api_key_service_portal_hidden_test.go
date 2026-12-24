package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type portalHiddenAPIKeyRepoStub struct {
	APIKeyRepository
	keysByID   map[int64]*APIKey
	created    []*APIKey
	updated    []*APIKey
	deletedIDs []int64
}

func (s *portalHiddenAPIKeyRepoStub) Create(_ context.Context, key *APIKey) error {
	clone := *key
	s.created = append(s.created, &clone)
	return nil
}

func (s *portalHiddenAPIKeyRepoStub) GetByID(_ context.Context, id int64) (*APIKey, error) {
	key, ok := s.keysByID[id]
	if !ok {
		return nil, ErrAPIKeyNotFound
	}
	clone := *key
	if key.Group != nil {
		groupClone := *key.Group
		clone.Group = &groupClone
	}
	return &clone, nil
}

func (s *portalHiddenAPIKeyRepoStub) Update(_ context.Context, key *APIKey, _ APIKeyUpdateFields) error {
	clone := *key
	s.updated = append(s.updated, &clone)
	return nil
}

func (s *portalHiddenAPIKeyRepoStub) DeleteWithAudit(_ context.Context, id int64) error {
	s.deletedIDs = append(s.deletedIDs, id)
	return nil
}

type portalHiddenUserRepoStub struct {
	UserRepository
	users map[int64]*User
}

func (s *portalHiddenUserRepoStub) GetByID(_ context.Context, id int64) (*User, error) {
	u, ok := s.users[id]
	if !ok {
		return nil, ErrUserNotFound
	}
	clone := *u
	return &clone, nil
}

type portalHiddenGroupRepoStub struct {
	GroupRepository
	groups       map[int64]*Group
	activeGroups []Group
}

func (s *portalHiddenGroupRepoStub) GetByID(_ context.Context, id int64) (*Group, error) {
	g, ok := s.groups[id]
	if !ok {
		return nil, ErrGroupNotFound
	}
	clone := *g
	return &clone, nil
}

func (s *portalHiddenGroupRepoStub) ListActive(_ context.Context) ([]Group, error) {
	return append([]Group(nil), s.activeGroups...), nil
}

type portalHiddenUserSubRepoStub struct {
	UserSubscriptionRepository
	activeSubs []UserSubscription
}

func (s *portalHiddenUserSubRepoStub) GetActiveByUserIDAndGroupID(_ context.Context, userID, groupID int64) (*UserSubscription, error) {
	for i := range s.activeSubs {
		if s.activeSubs[i].UserID == userID && s.activeSubs[i].GroupID == groupID {
			sub := s.activeSubs[i]
			return &sub, nil
		}
	}
	return nil, ErrSubscriptionNotFound
}

func (s *portalHiddenUserSubRepoStub) ListActiveByUserID(_ context.Context, userID int64) ([]UserSubscription, error) {
	out := make([]UserSubscription, 0, len(s.activeSubs))
	for _, sub := range s.activeSubs {
		if sub.UserID == userID {
			out = append(out, sub)
		}
	}
	return out, nil
}

type portalHiddenAPIKeyCacheStub struct {
	APIKeyCache
	deletedAuthKeys []string
}

func (s *portalHiddenAPIKeyCacheStub) DeleteAuthCache(_ context.Context, key string) error {
	s.deletedAuthKeys = append(s.deletedAuthKeys, key)
	return nil
}

func (s *portalHiddenAPIKeyCacheStub) PublishAuthCacheInvalidation(_ context.Context, _ string) error {
	return nil
}

func newPortalHiddenTestService(
	apiKeyRepo *portalHiddenAPIKeyRepoStub,
	userRepo *portalHiddenUserRepoStub,
	groupRepo *portalHiddenGroupRepoStub,
	userSubRepo *portalHiddenUserSubRepoStub,
	cache *portalHiddenAPIKeyCacheStub,
) *APIKeyService {
	cfg := &config.Config{}
	cfg.Default.APIKeyPrefix = "sk-"
	return &APIKeyService{
		apiKeyRepo:  apiKeyRepo,
		userRepo:    userRepo,
		groupRepo:   groupRepo,
		userSubRepo: userSubRepo,
		cache:       cache,
		cfg:         cfg,
	}
}

func TestAPIKeyService_Create_RejectsPortalKeyHiddenGroup(t *testing.T) {
	hiddenSubGroupID := int64(101)
	hiddenStdGroupID := int64(102)

	apiKeyRepo := &portalHiddenAPIKeyRepoStub{}
	userRepo := &portalHiddenUserRepoStub{
		users: map[int64]*User{
			7: {ID: 7, Status: StatusActive, AllowedGroups: []int64{hiddenStdGroupID}},
		},
	}
	groupRepo := &portalHiddenGroupRepoStub{
		groups: map[int64]*Group{
			hiddenSubGroupID: {
				ID:               hiddenSubGroupID,
				Name:             "t3-hosted",
				SubscriptionType: SubscriptionTypeSubscription,
				PortalKeyHidden:  true,
				Status:           StatusActive,
			},
			hiddenStdGroupID: {
				ID:               hiddenStdGroupID,
				Name:             "std-hidden",
				SubscriptionType: SubscriptionTypeStandard,
				PortalKeyHidden:  true,
				Status:           StatusActive,
			},
		},
	}
	userSubRepo := &portalHiddenUserSubRepoStub{
		activeSubs: []UserSubscription{
			{ID: 1, UserID: 7, GroupID: hiddenSubGroupID, Status: SubscriptionStatusActive},
		},
	}
	svc := newPortalHiddenTestService(apiKeyRepo, userRepo, groupRepo, userSubRepo, &portalHiddenAPIKeyCacheStub{})

	t.Run("subscription group with portal_key_hidden=true", func(t *testing.T) {
		key, err := svc.Create(context.Background(), 7, CreateAPIKeyRequest{
			Name:    "should-fail-sub",
			GroupID: &hiddenSubGroupID,
		})
		require.Nil(t, key)
		require.ErrorIs(t, err, ErrGroupPortalKeyHidden)
		require.Empty(t, apiKeyRepo.created)
	})

	t.Run("standard group with portal_key_hidden=true", func(t *testing.T) {
		key, err := svc.Create(context.Background(), 7, CreateAPIKeyRequest{
			Name:    "should-fail-std",
			GroupID: &hiddenStdGroupID,
		})
		require.Nil(t, key)
		require.ErrorIs(t, err, ErrGroupPortalKeyHidden)
		require.Empty(t, apiKeyRepo.created)
	})
}

func TestAPIKeyService_Update_RejectsKeyInPortalKeyHiddenGroup(t *testing.T) {
	hiddenGroupID := int64(101)
	normalGroupID := int64(201)
	hiddenGroup := &Group{
		ID:               hiddenGroupID,
		Name:             "t3-hosted",
		SubscriptionType: SubscriptionTypeSubscription,
		PortalKeyHidden:  true,
		Status:           StatusActive,
	}
	normalGroup := &Group{
		ID:               normalGroupID,
		Name:             "normal",
		SubscriptionType: SubscriptionTypeStandard,
		PortalKeyHidden:  false,
		Status:           StatusActive,
	}

	userRepo := &portalHiddenUserRepoStub{
		users: map[int64]*User{
			7: {ID: 7, Status: StatusActive, AllowedGroups: []int64{normalGroupID}},
		},
	}
	groupRepo := &portalHiddenGroupRepoStub{
		groups: map[int64]*Group{
			hiddenGroupID: hiddenGroup,
			normalGroupID: normalGroup,
		},
	}

	newName := "renamed"
	emptyWhitelist := []string{}
	newStatus := StatusDisabled

	cases := []struct {
		name string
		key  *APIKey
		req  UpdateAPIKeyRequest
	}{
		{
			name: "rename key with preloaded hidden group",
			key:  &APIKey{ID: 10, UserID: 7, Key: "sk-hidden-10", Name: "orig", Status: StatusActive, GroupID: &hiddenGroupID, Group: hiddenGroup},
			req:  UpdateAPIKeyRequest{Name: &newName},
		},
		{
			name: "clear ip_whitelist on hidden group key",
			key:  &APIKey{ID: 11, UserID: 7, Key: "sk-hidden-11", Name: "orig", Status: StatusActive, GroupID: &hiddenGroupID, Group: hiddenGroup, IPWhitelist: []string{"1.2.3.4/32"}},
			req:  UpdateAPIKeyRequest{IPWhitelist: &emptyWhitelist},
		},
		{
			name: "change status on hidden group key",
			key:  &APIKey{ID: 12, UserID: 7, Key: "sk-hidden-12", Name: "orig", Status: StatusActive, GroupID: &hiddenGroupID, Group: hiddenGroup},
			req:  UpdateAPIKeyRequest{Status: &newStatus},
		},
		{
			name: "rebind hidden group key to normal group",
			key:  &APIKey{ID: 13, UserID: 7, Key: "sk-hidden-13", Name: "orig", Status: StatusActive, GroupID: &hiddenGroupID, Group: hiddenGroup},
			req:  UpdateAPIKeyRequest{GroupID: &normalGroupID},
		},
		{
			name: "fallback lookup when apiKey.Group is nil",
			key:  &APIKey{ID: 14, UserID: 7, Key: "sk-hidden-14", Name: "orig", Status: StatusActive, GroupID: &hiddenGroupID, Group: nil},
			req:  UpdateAPIKeyRequest{Name: &newName},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apiKeyRepo := &portalHiddenAPIKeyRepoStub{
				keysByID: map[int64]*APIKey{tc.key.ID: tc.key},
			}
			svc := newPortalHiddenTestService(apiKeyRepo, userRepo, groupRepo, &portalHiddenUserSubRepoStub{}, &portalHiddenAPIKeyCacheStub{})

			updated, err := svc.Update(context.Background(), tc.key.ID, 7, tc.req)
			require.Nil(t, updated)
			require.ErrorIs(t, err, ErrGroupPortalKeyHidden)
			require.Empty(t, apiKeyRepo.updated)
		})
	}

	t.Run("other user updating hidden group key gets ErrInsufficientPerms", func(t *testing.T) {
		apiKeyRepo := &portalHiddenAPIKeyRepoStub{
			keysByID: map[int64]*APIKey{
				15: {ID: 15, UserID: 7, Key: "sk-hidden-15", Name: "orig", Status: StatusActive, GroupID: &hiddenGroupID, Group: hiddenGroup},
			},
		}
		svc := newPortalHiddenTestService(apiKeyRepo, userRepo, groupRepo, &portalHiddenUserSubRepoStub{}, &portalHiddenAPIKeyCacheStub{})

		updated, err := svc.Update(context.Background(), 15, 99, UpdateAPIKeyRequest{Name: &newName})
		require.Nil(t, updated)
		require.ErrorIs(t, err, ErrInsufficientPerms)
		require.Empty(t, apiKeyRepo.updated)
	})
}

func TestAPIKeyService_Update_RejectsRebindingIntoPortalKeyHiddenGroup(t *testing.T) {
	normalGroupID := int64(201)
	hiddenGroupID := int64(101)

	apiKeyRepo := &portalHiddenAPIKeyRepoStub{
		keysByID: map[int64]*APIKey{
			20: {
				ID:      20,
				UserID:  7,
				Key:     "sk-normal-20",
				Name:    "normal-key",
				Status:  StatusActive,
				GroupID: &normalGroupID,
				Group:   &Group{ID: normalGroupID, PortalKeyHidden: false},
			},
		},
	}
	userRepo := &portalHiddenUserRepoStub{
		users: map[int64]*User{
			7: {ID: 7, Status: StatusActive, AllowedGroups: []int64{normalGroupID, hiddenGroupID}},
		},
	}
	groupRepo := &portalHiddenGroupRepoStub{
		groups: map[int64]*Group{
			normalGroupID: {ID: normalGroupID, SubscriptionType: SubscriptionTypeStandard, PortalKeyHidden: false, Status: StatusActive},
			hiddenGroupID: {ID: hiddenGroupID, SubscriptionType: SubscriptionTypeSubscription, PortalKeyHidden: true, Status: StatusActive},
		},
	}
	userSubRepo := &portalHiddenUserSubRepoStub{
		activeSubs: []UserSubscription{
			{ID: 1, UserID: 7, GroupID: hiddenGroupID, Status: SubscriptionStatusActive},
		},
	}
	svc := newPortalHiddenTestService(apiKeyRepo, userRepo, groupRepo, userSubRepo, &portalHiddenAPIKeyCacheStub{})

	updated, err := svc.Update(context.Background(), 20, 7, UpdateAPIKeyRequest{GroupID: &hiddenGroupID})
	require.Nil(t, updated)
	require.ErrorIs(t, err, ErrGroupPortalKeyHidden)
	require.Empty(t, apiKeyRepo.updated)
}

func TestAPIKeyService_Delete_RejectsKeyInPortalKeyHiddenGroup(t *testing.T) {
	hiddenGroupID := int64(101)
	hiddenGroup := &Group{ID: hiddenGroupID, PortalKeyHidden: true, Status: StatusActive}

	groupRepo := &portalHiddenGroupRepoStub{
		groups: map[int64]*Group{
			hiddenGroupID: hiddenGroup,
		},
	}

	t.Run("preloaded hidden group", func(t *testing.T) {
		apiKeyRepo := &portalHiddenAPIKeyRepoStub{
			keysByID: map[int64]*APIKey{
				30: {ID: 30, UserID: 7, Key: "sk-hidden-30", GroupID: &hiddenGroupID, Group: hiddenGroup},
			},
		}
		cache := &portalHiddenAPIKeyCacheStub{}
		svc := newPortalHiddenTestService(apiKeyRepo, &portalHiddenUserRepoStub{}, groupRepo, &portalHiddenUserSubRepoStub{}, cache)

		err := svc.Delete(context.Background(), 30, 7)
		require.ErrorIs(t, err, ErrGroupPortalKeyHidden)
		require.Empty(t, apiKeyRepo.deletedIDs)
		require.Empty(t, cache.deletedAuthKeys)
	})

	t.Run("fallback group lookup when apiKey.Group is nil", func(t *testing.T) {
		apiKeyRepo := &portalHiddenAPIKeyRepoStub{
			keysByID: map[int64]*APIKey{
				31: {ID: 31, UserID: 7, Key: "sk-hidden-31", GroupID: &hiddenGroupID, Group: nil},
			},
		}
		cache := &portalHiddenAPIKeyCacheStub{}
		svc := newPortalHiddenTestService(apiKeyRepo, &portalHiddenUserRepoStub{}, groupRepo, &portalHiddenUserSubRepoStub{}, cache)

		err := svc.Delete(context.Background(), 31, 7)
		require.ErrorIs(t, err, ErrGroupPortalKeyHidden)
		require.Empty(t, apiKeyRepo.deletedIDs)
		require.Empty(t, cache.deletedAuthKeys)
	})
}

func TestAPIKeyService_Delete_OtherUsersHiddenKeyReturnsInsufficientPerms(t *testing.T) {
	hiddenGroupID := int64(101)
	apiKeyRepo := &portalHiddenAPIKeyRepoStub{
		keysByID: map[int64]*APIKey{
			40: {
				ID:      40,
				UserID:  7,
				Key:     "sk-hidden-40",
				GroupID: &hiddenGroupID,
				Group:   &Group{ID: hiddenGroupID, PortalKeyHidden: true},
			},
		},
	}
	cache := &portalHiddenAPIKeyCacheStub{}
	svc := newPortalHiddenTestService(apiKeyRepo, &portalHiddenUserRepoStub{}, &portalHiddenGroupRepoStub{}, &portalHiddenUserSubRepoStub{}, cache)

	err := svc.Delete(context.Background(), 40, 99)
	require.ErrorIs(t, err, ErrInsufficientPerms)
	require.Empty(t, apiKeyRepo.deletedIDs)
	require.Empty(t, cache.deletedAuthKeys)
}

func TestAPIKeyService_PortalKeyHiddenFalseAndUngroupedUnaffected(t *testing.T) {
	visibleSubGroupID := int64(201)
	visibleStdGroupID := int64(202)
	hiddenSubGroupID := int64(203)
	missingGroupID := int64(999)

	visibleSubGroup := Group{
		ID:               visibleSubGroupID,
		Name:             "visible-sub",
		SubscriptionType: SubscriptionTypeSubscription,
		PortalKeyHidden:  false,
		Status:           StatusActive,
	}
	visibleStdGroup := Group{
		ID:               visibleStdGroupID,
		Name:             "visible-std",
		SubscriptionType: SubscriptionTypeStandard,
		PortalKeyHidden:  false,
		Status:           StatusActive,
	}
	hiddenSubGroup := Group{
		ID:               hiddenSubGroupID,
		Name:             "hidden-sub",
		SubscriptionType: SubscriptionTypeSubscription,
		PortalKeyHidden:  true,
		Status:           StatusActive,
	}

	userRepo := &portalHiddenUserRepoStub{
		users: map[int64]*User{
			7: {ID: 7, Status: StatusActive, AllowedGroups: []int64{visibleStdGroupID}},
		},
	}
	groupRepo := &portalHiddenGroupRepoStub{
		groups: map[int64]*Group{
			visibleSubGroupID: &visibleSubGroup,
			visibleStdGroupID: &visibleStdGroup,
			hiddenSubGroupID:  &hiddenSubGroup,
		},
		activeGroups: []Group{visibleSubGroup, visibleStdGroup, hiddenSubGroup},
	}
	userSubRepo := &portalHiddenUserSubRepoStub{
		activeSubs: []UserSubscription{
			{ID: 1, UserID: 7, GroupID: visibleSubGroupID, Status: SubscriptionStatusActive},
			{ID: 2, UserID: 7, GroupID: hiddenSubGroupID, Status: SubscriptionStatusActive},
		},
	}

	t.Run("create update delete succeed for visible subscription, visible standard, and ungrouped keys", func(t *testing.T) {
		renamed := "renamed-ok"
		apiKeyRepo := &portalHiddenAPIKeyRepoStub{
			keysByID: map[int64]*APIKey{
				50: {ID: 50, UserID: 7, Key: "sk-sub-50", Name: "sub", Status: StatusActive, GroupID: &visibleSubGroupID, Group: &visibleSubGroup},
				51: {ID: 51, UserID: 7, Key: "sk-std-51", Name: "std", Status: StatusActive, GroupID: &visibleStdGroupID, Group: &visibleStdGroup},
				52: {ID: 52, UserID: 7, Key: "sk-ungrouped-52", Name: "none", Status: StatusActive, GroupID: nil, Group: nil},
				53: {ID: 53, UserID: 7, Key: "sk-orphan-53", Name: "orphan", Status: StatusActive, GroupID: &missingGroupID, Group: nil},
			},
		}
		cache := &portalHiddenAPIKeyCacheStub{}
		svc := newPortalHiddenTestService(apiKeyRepo, userRepo, groupRepo, userSubRepo, cache)

		// Create for visible subscription, visible standard, and ungrouped
		_, err := svc.Create(context.Background(), 7, CreateAPIKeyRequest{Name: "c-sub", GroupID: &visibleSubGroupID})
		require.NoError(t, err)
		_, err = svc.Create(context.Background(), 7, CreateAPIKeyRequest{Name: "c-std", GroupID: &visibleStdGroupID})
		require.NoError(t, err)
		_, err = svc.Create(context.Background(), 7, CreateAPIKeyRequest{Name: "c-none", GroupID: nil})
		require.NoError(t, err)
		require.Len(t, apiKeyRepo.created, 3)

		// Update for visible subscription, visible standard, and ungrouped
		_, err = svc.Update(context.Background(), 50, 7, UpdateAPIKeyRequest{Name: &renamed, GroupID: &visibleStdGroupID})
		require.NoError(t, err)
		_, err = svc.Update(context.Background(), 51, 7, UpdateAPIKeyRequest{Name: &renamed, GroupID: &visibleSubGroupID})
		require.NoError(t, err)
		_, err = svc.Update(context.Background(), 52, 7, UpdateAPIKeyRequest{Name: &renamed})
		require.NoError(t, err)
		require.Len(t, apiKeyRepo.updated, 3)

		// Delete for visible subscription, visible standard, ungrouped, and orphan key whose group was deleted
		require.NoError(t, svc.Delete(context.Background(), 50, 7))
		require.NoError(t, svc.Delete(context.Background(), 51, 7))
		require.NoError(t, svc.Delete(context.Background(), 52, 7))
		require.NoError(t, svc.Delete(context.Background(), 53, 7))
		require.Equal(t, []int64{50, 51, 52, 53}, apiKeyRepo.deletedIDs)
	})

	t.Run("GetAvailableGroups still returns authorized portal_key_hidden=true groups", func(t *testing.T) {
		svc := newPortalHiddenTestService(&portalHiddenAPIKeyRepoStub{}, userRepo, groupRepo, userSubRepo, &portalHiddenAPIKeyCacheStub{})
		groups, err := svc.GetAvailableGroups(context.Background(), 7)
		require.NoError(t, err)
		require.Len(t, groups, 3)

		ids := make([]int64, 0, len(groups))
		for _, g := range groups {
			ids = append(ids, g.ID)
		}
		require.ElementsMatch(t, []int64{visibleSubGroupID, visibleStdGroupID, hiddenSubGroupID}, ids)
	})
}
