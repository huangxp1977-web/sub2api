//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/stretchr/testify/require"
)

type hostingIdentityAPIKeyRepoStub struct {
	APIKeyRepository
	key *APIKey
}

func (r *hostingIdentityAPIKeyRepoStub) GetByKeyForAuth(context.Context, string) (*APIKey, error) {
	return r.key, nil
}

func (r *hostingIdentityAPIKeyRepoStub) GetByIDForAuth(context.Context, int64) (*APIKey, error) {
	return r.key, nil
}

type hostingIdentityGroupRepoStub struct {
	GroupRepository
	group *Group
}

func (r *hostingIdentityGroupRepoStub) GetByIDLite(context.Context, int64) (*Group, error) {
	return r.group, nil
}

type hostingIdentityAccountRepoStub struct {
	AccountRepository
	account *Account
}

func (r *hostingIdentityAccountRepoStub) ListByPlatform(_ context.Context, platform string) ([]Account, error) {
	if r.account == nil || r.account.Platform != platform {
		return nil, nil
	}
	return []Account{*r.account}, nil
}

func (r *hostingIdentityAccountRepoStub) GetByID(_ context.Context, id int64) (*Account, error) {
	if r.account == nil || r.account.ID != id {
		return nil, ErrAccountNotFound
	}
	return r.account, nil
}

type hostingIdentitySettingRepoStub struct {
	SettingRepository
	raw string
}

func (r *hostingIdentitySettingRepoStub) GetValue(context.Context, string) (string, error) {
	if r.raw == "" {
		return "", ErrSettingNotFound
	}
	return r.raw, nil
}

type hostingIdentitySlotCacheStub struct {
	ConcurrencyCache
}

func (s *hostingIdentitySlotCacheStub) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	return true, nil
}

func (s *hostingIdentitySlotCacheStub) ReleaseAccountSlot(context.Context, int64, string) error {
	return nil
}

type hostingIdentityFailIfReadUserRepo struct {
	UserRepository
	calls atomic.Int64
}

func (r *hostingIdentityFailIfReadUserRepo) GetByID(context.Context, int64) (*User, error) {
	r.calls.Add(1)
	return &User{ID: 10, Balance: 100.0, Status: StatusActive}, nil
}

type hostingIdentityFailIfReadPlatformQuotaRepo struct {
	UserPlatformQuotaRepository
	calls atomic.Int64
}

func (r *hostingIdentityFailIfReadPlatformQuotaRepo) GetByUserPlatform(context.Context, int64, string) (*UserPlatformQuotaRecord, error) {
	r.calls.Add(1)
	return nil, nil
}

type hostingIdentityFailIfReadBillingRepo struct {
	UsageBillingRepository
	readCardCalls atomic.Int64
}

func (r *hostingIdentityFailIfReadBillingRepo) ReadHostingRecordCard(context.Context, hosting.RequestWindowScope, int64, int64) (hosting.RequestAdmission, hosting.RecordIdentityStatus, error) {
	r.readCardCalls.Add(1)
	return hosting.RequestAdmission{}, hosting.RecordNoCard, nil
}

type hostingIdentityRateLimitLoaderStub struct {
	data *APIKeyRateLimitData
}

func (l *hostingIdentityRateLimitLoaderStub) GetRateLimitData(context.Context, int64) (*APIKeyRateLimitData, error) {
	return l.data, nil
}

type hostingIdentityHTTPUpstreamStub struct {
	HTTPUpstream
}

func (u *hostingIdentityHTTPUpstreamStub) Do(*http.Request, string, int64, int) (*http.Response, error) {
	return nil, ErrClaudeSupplyUnavailable
}

func newTestHostingAdmission(t *testing.T, userID, cardID int64) hosting.RequestAdmission {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now().UTC()
	eff := now.Add(-time.Hour)
	exp := now.Add(24 * time.Hour)
	winStart := now.Add(-time.Minute)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id FROM public\.users`).WithArgs(userID).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(userID))
	mock.ExpectQuery(`FROM hosting\.card`).WithArgs(userID).WillReturnRows(
		sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}).
			AddRow(cardID, userID, 1, "pro", eff, exp, "ev-card", true, int64(501)))
	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(userID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(501), "c@example.com"))
	mock.ExpectQuery(`FROM hosting\.card_window`).WithArgs(cardID, "5h", sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(1), cardID, "5h", winStart, winStart.Add(5*time.Hour), 10.0, "verified", "ev-5h"))
	mock.ExpectQuery(`SELECT COALESCE\(SUM`).WithArgs(cardID, userID, winStart, winStart.Add(5*time.Hour)).WillReturnRows(
		sqlmock.NewRows([]string{"used", "complete"}).AddRow(0.0, true))
	mock.ExpectQuery(`FROM hosting\.card_window`).WithArgs(cardID, "7d", sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(2), cardID, "7d", winStart, winStart.Add(168*time.Hour), 100.0, "verified", "ev-7d"))
	mock.ExpectQuery(`SELECT COALESCE\(SUM`).WithArgs(cardID, userID, winStart, winStart.Add(168*time.Hour)).WillReturnRows(
		sqlmock.NewRows([]string{"used", "complete"}).AddRow(0.0, true))
	mock.ExpectCommit()

	rt := hosting.NewRuntime(db)
	adm, decision, err := rt.SelectRequestAdmission(context.Background(), userID, now)
	require.NoError(t, err)
	require.True(t, decision.Allowed)
	require.NoError(t, mock.ExpectationsWereMet())
	return adm
}

func TestCheckFreshIdentityQuota_HostingGroup_AllowsWithValidFrozenAdmission(t *testing.T) {
	const (
		userID  int64 = 10
		groupID int64 = 20
		keyID   int64 = 30
		cardID  int64 = 5
	)
	gid := groupID
	key := &APIKey{
		ID:      keyID,
		UserID:  userID,
		GroupID: &gid,
		Group: &Group{
			ID:               groupID,
			Platform:         PlatformAnthropic,
			SubscriptionType: SubscriptionTypeHosting,
			IsExclusive:      true,
			Status:           StatusActive,
		},
	}
	adm := newTestHostingAdmission(t, userID, cardID)
	ctx := WithHostingRequestContext(context.Background(), HostingRequestContext{
		Scope:     hosting.RequestWindowScope{UserID: userID, SubscriptionID: nil, GroupID: groupID},
		Admission: adm,
		KeyID:     keyID,
	})

	// Leave userRepo and userPlatformQuotaRepo nil to prove hosting never reads balance/platform quota.
	billing := &BillingCacheService{}
	require.NoError(t, billing.checkFreshIdentityQuota(ctx, key, nil))

	// Also verify API key rate limits still apply to hosting keys when configured.
	now := time.Now()
	key.RateLimit5h = 5.0
	billing.apiKeyRateLimitLoader = &hostingIdentityRateLimitLoaderStub{
		data: &APIKeyRateLimitData{Window5hStart: &now, Usage5h: 5.0},
	}
	require.ErrorIs(t, billing.checkFreshIdentityQuota(ctx, key, nil), ErrClaudeSupplyCustomerDenied)

	billing.apiKeyRateLimitLoader = &hostingIdentityRateLimitLoaderStub{
		data: &APIKeyRateLimitData{Window5hStart: &now, Usage5h: 1.0},
	}
	require.NoError(t, billing.checkFreshIdentityQuota(ctx, key, nil))
}

func TestCheckFreshIdentityQuota_HostingGroup_DeniesWithoutFrozenAdmissionOrMismatch(t *testing.T) {
	const (
		userID  int64 = 10
		groupID int64 = 20
		keyID   int64 = 30
		cardID  int64 = 5
	)
	gid := groupID
	otherGID := groupID + 1
	newKey := func(groupIDPtr *int64) *APIKey {
		return &APIKey{
			ID:      keyID,
			UserID:  userID,
			GroupID: groupIDPtr,
			Group: &Group{
				ID:               groupID,
				Platform:         PlatformAnthropic,
				SubscriptionType: SubscriptionTypeHosting,
				IsExclusive:      true,
				Status:           StatusActive,
			},
		}
	}
	admUser10 := newTestHostingAdmission(t, userID, cardID)
	admUser99 := newTestHostingAdmission(t, 99, cardID)

	billing := &BillingCacheService{}

	cases := []struct {
		name string
		ctx  context.Context
		key  *APIKey
		sub  *UserSubscription
	}{
		{
			name: "missing frozen admission",
			ctx:  context.Background(),
			key:  newKey(&gid),
		},
		{
			name: "user mismatch",
			ctx: WithHostingRequestContext(context.Background(), HostingRequestContext{
				Scope:     hosting.RequestWindowScope{UserID: 99, GroupID: groupID},
				Admission: admUser99,
				KeyID:     keyID,
			}),
			key: newKey(&gid),
		},
		{
			name: "group mismatch",
			ctx: WithHostingRequestContext(context.Background(), HostingRequestContext{
				Scope:     hosting.RequestWindowScope{UserID: userID, GroupID: groupID + 1},
				Admission: admUser10,
				KeyID:     keyID,
			}),
			key: newKey(&gid),
		},
		{
			name: "key mismatch",
			ctx: WithHostingRequestContext(context.Background(), HostingRequestContext{
				Scope:     hosting.RequestWindowScope{UserID: userID, GroupID: groupID},
				Admission: admUser10,
				KeyID:     keyID + 1,
			}),
			key: newKey(&gid),
		},
		{
			name: "non-nil subscription rejected",
			ctx: WithHostingRequestContext(context.Background(), HostingRequestContext{
				Scope:     hosting.RequestWindowScope{UserID: userID, GroupID: groupID},
				Admission: admUser10,
				KeyID:     keyID,
			}),
			key: newKey(&gid),
			sub: &UserSubscription{ID: 1, UserID: userID, GroupID: groupID},
		},
		{
			name: "key groupID nil",
			ctx: WithHostingRequestContext(context.Background(), HostingRequestContext{
				Scope:     hosting.RequestWindowScope{UserID: userID, GroupID: groupID},
				Admission: admUser10,
				KeyID:     keyID,
			}),
			key: newKey(nil),
		},
		{
			name: "key groupID disagrees with group.ID",
			ctx: WithHostingRequestContext(context.Background(), HostingRequestContext{
				Scope:     hosting.RequestWindowScope{UserID: userID, GroupID: groupID},
				Admission: admUser10,
				KeyID:     keyID,
			}),
			key: newKey(&otherGID),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := billing.checkFreshIdentityQuota(tc.ctx, tc.key, tc.sub)
			require.ErrorIs(t, err, ErrClaudeSupplyCustomerDenied)
		})
	}
}

func TestNewAutomaticClaudeSupply_HostingGroup_PreservesFrozenCardInRelease(t *testing.T) {
	const (
		userID  int64 = 10
		groupID int64 = 20
		keyID   int64 = 30
		cardID  int64 = 5
		model         = "claude-sonnet-4-5"
	)
	now := time.Now().UTC().Truncate(time.Second)
	cfg := &config.Config{}
	cfg.JWT.Secret = "hosting-identity-test-secret"

	gid := groupID
	group := &Group{
		ID:               groupID,
		Status:           StatusActive,
		Platform:         PlatformAnthropic,
		SubscriptionType: SubscriptionTypeHosting,
		IsExclusive:      true,
	}
	user := &User{
		ID:            userID,
		Status:        StatusActive,
		AllowedGroups: []int64{groupID},
	}
	key := &APIKey{
		ID:      keyID,
		UserID:  userID,
		Key:     "sk-hosting-test",
		GroupID: &gid,
		Status:  StatusAPIKeyActive,
		User:    user,
		Group:   group,
	}
	account := &Account{
		ID:          77,
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 2,
		CreatedAt:   now.Add(-time.Hour),
		UpdatedAt:   now.Add(-time.Minute),
		Credentials: map[string]any{
			"api_key":  "sk-upstream-synthetic",
			"base_url": "https://api.anthropic.com",
		},
	}

	settingRepo := &hostingIdentitySettingRepoStub{}
	settingSvc := NewSettingService(settingRepo, cfg)
	order := 1
	binding := settingSvc.claudeSupplyBinding(account)
	require.NotEmpty(t, binding)
	rawRecord, err := json.Marshal(claudeSupplyRecord{
		ClaudeSupplyAdmission: ClaudeSupplyAdmission{
			AccountID:        account.ID,
			Platform:         account.Platform,
			AuthType:         account.Type,
			State:            "enabled",
			Revision:         1,
			ApprovedBy:       1,
			ChangedAt:        &now,
			Order:            &order,
			AuthorizationRef: "test-auth-ref",
		},
		Binding: binding,
	})
	require.NoError(t, err)
	settingRepo.raw = string(rawRecord)

	adm := newTestHostingAdmission(t, userID, cardID)
	frozenCtx := WithHostingRequestContext(context.Background(), HostingRequestContext{
		Scope:     hosting.RequestWindowScope{UserID: userID, SubscriptionID: nil, GroupID: groupID},
		Admission: adm,
		KeyID:     keyID,
	})

	body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"What model are you?"}]}`)

	entries := []struct {
		name    string
		purpose string
		build   func(gw *GatewayService, keys *APIKeyService, billing *BillingCacheService, ingressKey *APIKey, original *UserSubscription) (*ClaudeSupplySelector, func([]byte) ClaudeSupplyTransports)
	}{
		{
			name:    "identity",
			purpose: ClaudeSupplyIdentityPurpose,
			build: func(gw *GatewayService, keys *APIKeyService, billing *BillingCacheService, ingressKey *APIKey, original *UserSubscription) (*ClaudeSupplySelector, func([]byte) ClaudeSupplyTransports) {
				return gw.NewAutomaticIdentitySupply(keys, nil, billing, ingressKey, "127.0.0.1", original, body, model)
			},
		},
		{
			name:    "svg",
			purpose: ClaudeSupplySVGPurpose,
			build: func(gw *GatewayService, keys *APIKeyService, billing *BillingCacheService, ingressKey *APIKey, original *UserSubscription) (*ClaudeSupplySelector, func([]byte) ClaudeSupplyTransports) {
				return gw.NewSVGSupply(keys, nil, billing, ingressKey, "127.0.0.1", original, body, model)
			},
		},
		{
			name:    "reasoning",
			purpose: ClaudeSupplyIdentityPurpose,
			build: func(gw *GatewayService, keys *APIKeyService, billing *BillingCacheService, ingressKey *APIKey, original *UserSubscription) (*ClaudeSupplySelector, func([]byte) ClaudeSupplyTransports) {
				return gw.NewReasoningSupply(keys, nil, billing, ingressKey, "127.0.0.1", original, body, model)
			},
		},
	}

	for _, entry := range entries {
		t.Run(entry.name, func(t *testing.T) {
			keyRepo := &hostingIdentityAPIKeyRepoStub{key: key}
			groupRepo := &hostingIdentityGroupRepoStub{group: group}
			billingRepo := &hostingIdentityFailIfReadBillingRepo{}
			gw := &GatewayService{
				cfg:                cfg,
				accountRepo:        &hostingIdentityAccountRepoStub{account: account},
				groupRepo:          groupRepo,
				concurrencyService: NewConcurrencyService(&hostingIdentitySlotCacheStub{}),
				settingService:     settingSvc,
				httpUpstream:       &hostingIdentityHTTPUpstreamStub{},
				usageBillingRepo:   billingRepo,
			}
			keys := &APIKeyService{apiKeyRepo: keyRepo}
			billing := &BillingCacheService{cfg: cfg}
			req := ClaudeSupplyRequest{
				APIKeyID:    keyID,
				UserID:      userID,
				GroupID:     groupID,
				TargetModel: model,
				Purpose:     entry.purpose,
			}

			selector, _ := entry.build(gw, keys, billing, key, nil)
			require.NotNil(t, selector)

			// Allowed with valid frozen HostingRequestContext, AllowedGroups, and matching hosting group;
			// must preserve the exact frozen HostingRequestContext and never call ReadHostingRecordCard.
			var seenHC HostingRequestContext
			var seenOK bool
			res, err := selector.Dispatch(frozenCtx, req, func(ctx context.Context, acc *Account, target string) (ClaudeSupplyAttempt, error) {
				return ClaudeSupplyAttempt{
					Platform:    acc.Platform,
					AccountID:   acc.ID,
					ActualModel: target,
					Send: func(sendCtx context.Context) error {
						seenHC, seenOK = HostingRequestContextFromContext(sendCtx)
						return nil
					},
				}, nil
			})
			require.NoError(t, err)
			require.True(t, res.Attempted)
			require.True(t, seenOK, "frozen HostingRequestContext must propagate to Send ctx")
			require.Equal(t, adm, seenHC.Admission)
			require.Equal(t, cardID, seenHC.Admission.CardID())
			require.Zero(t, billingRepo.readCardCalls.Load(), "legacy FreezeHostingUsageObservation / ReadHostingRecordCard must not be called")

			// Missing frozen admission must deny.
			require.ErrorIs(t, selector.customerPolicy(context.Background(), req, key, user, group), ErrClaudeSupplyCustomerDenied)

			// Non-nil subscription must deny.
			subSelector, _ := entry.build(gw, keys, billing, key, &UserSubscription{ID: 1, UserID: userID, GroupID: groupID})
			require.NotNil(t, subSelector)
			require.ErrorIs(t, subSelector.customerPolicy(frozenCtx, req, key, user, group), ErrClaudeSupplyCustomerDenied)

			// Group subscription_type drift (DB says standard or subscription while key says hosting) must deny.
			for _, driftType := range []string{SubscriptionTypeStandard, SubscriptionTypeSubscription} {
				drifted := *group
				drifted.SubscriptionType = driftType
				groupRepo.group = &drifted
				require.ErrorIs(t, selector.customerPolicy(frozenCtx, req, key, user, &drifted), ErrClaudeSupplyCustomerDenied)
			}
			groupRepo.group = group

			// Concurrent hosting -> standard migration between ingress and policy re-check:
			// both fresh DB reads (keyRepo.key.Group and groupRepo.group) return standard
			// while ingressKey.Group remains hosting. Must deny for identity, svg, and reasoning
			// without touching balance or user_platform_quota.
			driftUserRepo := &hostingIdentityFailIfReadUserRepo{}
			driftQuotaRepo := &hostingIdentityFailIfReadPlatformQuotaRepo{}
			driftBilling := &BillingCacheService{
				cfg:                   cfg,
				userRepo:              driftUserRepo,
				userPlatformQuotaRepo: driftQuotaRepo,
			}
			driftSelector, _ := entry.build(gw, keys, driftBilling, key, nil)
			require.NotNil(t, driftSelector)
			driftedGroup := *group
			driftedGroup.SubscriptionType = SubscriptionTypeStandard
			driftedKey := *key
			driftedKey.Group = &driftedGroup
			keyRepo.key = &driftedKey
			groupRepo.group = &driftedGroup
			require.ErrorIs(t, driftSelector.customerPolicy(frozenCtx, req, &driftedKey, user, &driftedGroup), ErrClaudeSupplyCustomerDenied)
			require.Zero(t, driftUserRepo.calls.Load(), "must not read user balance on hosting -> standard drift")
			require.Zero(t, driftQuotaRepo.calls.Load(), "must not read user_platform_quota on hosting -> standard drift")
			keyRepo.key = key
			groupRepo.group = group

			// Missing AllowedGroups membership must deny even if IsExclusive is false.
			nonExclusive := *group
			nonExclusive.IsExclusive = false
			groupRepo.group = &nonExclusive
			unauthUser := *user
			unauthUser.AllowedGroups = nil
			unauthKey := *key
			unauthKey.User = &unauthUser
			keyRepo.key = &unauthKey
			require.ErrorIs(t, selector.customerPolicy(frozenCtx, req, &unauthKey, &unauthUser, &nonExclusive), ErrClaudeSupplyCustomerDenied)

			// Verify BindHostingRequestContext copies the exact frozen card into the async worker context.
			var workerHC HostingRequestContext
			var workerOK bool
			task := BindHostingRequestContext(frozenCtx, func(workerCtx context.Context) {
				workerHC, workerOK = HostingRequestContextFromContext(workerCtx)
			})
			task(context.Background())
			require.True(t, workerOK)
			require.Equal(t, adm, workerHC.Admission)
			require.Equal(t, cardID, workerHC.Admission.CardID())
		})
	}
}
