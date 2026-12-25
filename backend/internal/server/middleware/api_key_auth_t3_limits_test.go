package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newT3LimitsAuthTestServices(
	apiKey *service.APIKey,
	runMode string,
	touchCalls *atomic.Int32,
	subCalls *atomic.Int32,
) (*service.APIKeyService, *service.SubscriptionService, *config.Config) {
	cfg := &config.Config{RunMode: runMode}
	apiKeyRepo := fakeAPIKeyRepo{
		getByKey: func(_ context.Context, key string) (*service.APIKey, error) {
			if apiKey == nil || key != apiKey.Key {
				return nil, service.ErrAPIKeyNotFound
			}
			cp := *apiKey
			if apiKey.User != nil {
				u := *apiKey.User
				cp.User = &u
			}
			if apiKey.Group != nil {
				g := *apiKey.Group
				cp.Group = &g
			}
			return &cp, nil
		},
		updateLastUsed: func(context.Context, int64, time.Time) error {
			if touchCalls != nil {
				touchCalls.Add(1)
			}
			return nil
		},
	}
	subRepo := fakeGoogleSubscriptionRepo{
		getActive: func(_ context.Context, _, _ int64) (*service.UserSubscription, error) {
			if subCalls != nil {
				subCalls.Add(1)
			}
			return &service.UserSubscription{ID: 99, UserID: 1, GroupID: 1, Status: service.SubscriptionStatusActive}, nil
		},
	}
	return service.NewAPIKeyService(apiKeyRepo, nil, nil, nil, nil, nil, cfg),
		service.NewSubscriptionService(nil, subRepo, nil, nil, nil),
		cfg
}

func runT3LimitsAuthRequest(mw gin.HandlerFunc, method, path, bearerKey, remoteAddr string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(mw)
	r.Handle(method, path, func(c *gin.Context) {
		if _, hasSub := GetSubscriptionFromContext(c); hasSub {
			c.Header("X-Has-Subscription", "true")
		}
		c.Status(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	if bearerKey != "" {
		req.Header.Set("Authorization", "Bearer "+bearerKey)
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	r.ServeHTTP(rec, req)
	return rec
}

func TestAPIKeyAuth_T3UsageLimits_ZeroTouchLastUsedAndZeroSubscriptionQuery(t *testing.T) {
	gid := int64(50)
	cases := []struct {
		name  string
		group *service.Group
		gid   *int64
	}{
		{
			name: "hosting",
			gid:  &gid,
			group: &service.Group{
				ID: gid, Name: "hosting-g", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true, IsExclusive: true,
				SubscriptionType: service.SubscriptionTypeHosting,
			},
		},
		{
			name: "subscription",
			gid:  &gid,
			group: &service.Group{
				ID: gid, Name: "sub-g", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true,
				SubscriptionType: service.SubscriptionTypeSubscription,
			},
		},
		{
			name: "standard",
			gid:  &gid,
			group: &service.Group{
				ID: gid, Name: "std-g", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true,
				SubscriptionType: service.SubscriptionTypeStandard,
			},
		},
		{
			name:  "unassigned",
			gid:   nil,
			group: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apiKey := &service.APIKey{
				ID:      101,
				UserID:  10,
				Key:     "sk-t3-readonly-" + tc.name,
				Status:  service.StatusActive,
				GroupID: tc.gid,
				User: &service.User{
					ID: 10, Role: service.RoleUser, Status: service.StatusActive,
					Balance: 10, AllowedGroups: []int64{gid},
				},
				Group: tc.group,
			}
			var touchCalls, subCalls atomic.Int32
			apiKeySvc, subSvc, cfg := newT3LimitsAuthTestServices(apiKey, config.RunModeStandard, &touchCalls, &subCalls)

			rec := runT3LimitsAuthRequest(
				gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)),
				http.MethodGet, "/v1/t3/usage-limits", apiKey.Key, "",
			)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Empty(t, rec.Header().Get("X-Has-Subscription"))
			require.Zero(t, touchCalls.Load(), "GET /v1/t3/usage-limits must not call TouchLastUsed")
			require.Zero(t, subCalls.Load(), "GET /v1/t3/usage-limits must not query user_subscriptions")
		})
	}
}

func TestAPIKeyAuth_T3UsageLimits_AllowsExhaustedAndPortalKeyHidden(t *testing.T) {
	gid := int64(51)
	cases := []struct {
		name   string
		apiKey *service.APIKey
	}{
		{
			name: "hosting_quota_exhausted_status",
			apiKey: &service.APIKey{
				ID: 201, UserID: 20, Key: "sk-t3-exhausted-status",
				Status: service.StatusAPIKeyQuotaExhausted, GroupID: &gid,
				User: &service.User{ID: 20, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{gid}},
				Group: &service.Group{
					ID: gid, Name: "h1", Platform: service.PlatformAnthropic, Status: service.StatusActive,
					Hydrated: true, IsExclusive: true, SubscriptionType: service.SubscriptionTypeHosting,
				},
			},
		},
		{
			name: "hosting_quota_exhausted_usage",
			apiKey: &service.APIKey{
				ID: 202, UserID: 20, Key: "sk-t3-exhausted-usage",
				Status: service.StatusActive, Quota: 10, QuotaUsed: 10, GroupID: &gid,
				User: &service.User{ID: 20, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{gid}},
				Group: &service.Group{
					ID: gid, Name: "h2", Platform: service.PlatformAnthropic, Status: service.StatusActive,
					Hydrated: true, IsExclusive: true, SubscriptionType: service.SubscriptionTypeHosting,
				},
			},
		},
		{
			name: "hosting_portal_key_hidden",
			apiKey: &service.APIKey{
				ID: 203, UserID: 20, Key: "sk-t3-hidden",
				Status: service.StatusActive, GroupID: &gid,
				User: &service.User{ID: 20, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{gid}},
				Group: &service.Group{
					ID: gid, Name: "h3", Platform: service.PlatformAnthropic, Status: service.StatusActive,
					Hydrated: true, IsExclusive: true, PortalKeyHidden: true, SubscriptionType: service.SubscriptionTypeHosting,
				},
			},
		},
		{
			name: "standard_zero_balance",
			apiKey: &service.APIKey{
				ID: 204, UserID: 20, Key: "sk-t3-std-zero",
				Status: service.StatusActive, GroupID: &gid,
				User: &service.User{ID: 20, Role: service.RoleUser, Status: service.StatusActive, Balance: 0},
				Group: &service.Group{
					ID: gid, Name: "s1", Platform: service.PlatformAnthropic, Status: service.StatusActive,
					Hydrated: true, SubscriptionType: service.SubscriptionTypeStandard,
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var touchCalls, subCalls atomic.Int32
			apiKeySvc, subSvc, cfg := newT3LimitsAuthTestServices(tc.apiKey, config.RunModeStandard, &touchCalls, &subCalls)

			rec := runT3LimitsAuthRequest(
				gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)),
				http.MethodGet, "/v1/t3/usage-limits", tc.apiKey.Key, "",
			)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Zero(t, touchCalls.Load())
			require.Zero(t, subCalls.Load())
		})
	}
}

func TestAPIKeyAuth_T3UsageLimits_RejectsExpiredInStandardAndSimpleMode(t *testing.T) {
	gid := int64(52)
	past := time.Now().Add(-time.Minute)

	for _, runMode := range []string{config.RunModeStandard, config.RunModeSimple} {
		for _, tc := range []struct {
			name    string
			status  string
			expires *time.Time
		}{
			{name: "expired_status", status: service.StatusAPIKeyExpired},
			{name: "expired_timestamp", status: service.StatusActive, expires: &past},
		} {
			t.Run(runMode+"/"+tc.name, func(t *testing.T) {
				apiKey := &service.APIKey{
					ID:        301,
					UserID:    30,
					Key:       "sk-t3-expired",
					Status:    tc.status,
					ExpiresAt: tc.expires,
					GroupID:   &gid,
					User:      &service.User{ID: 30, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{gid}},
					Group: &service.Group{
						ID: gid, Name: "h-exp", Platform: service.PlatformAnthropic, Status: service.StatusActive,
						Hydrated: true, IsExclusive: true, SubscriptionType: service.SubscriptionTypeHosting,
					},
				}
				var touchCalls, subCalls atomic.Int32
				apiKeySvc, subSvc, cfg := newT3LimitsAuthTestServices(apiKey, runMode, &touchCalls, &subCalls)

				rec := runT3LimitsAuthRequest(
					gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)),
					http.MethodGet, "/v1/t3/usage-limits", apiKey.Key, "",
				)
				require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				require.Contains(t, rec.Body.String(), "API_KEY_EXPIRED")
				require.Zero(t, touchCalls.Load())
				require.Zero(t, subCalls.Load())
			})
		}
	}
}

func TestAPIKeyAuth_T3UsageLimits_RejectsDisabledInactiveIPAndDisallowedGroup(t *testing.T) {
	gid := int64(53)
	baseKey := func() *service.APIKey {
		return &service.APIKey{
			ID:      401,
			UserID:  40,
			Key:     "sk-t3-strict",
			Status:  service.StatusActive,
			GroupID: &gid,
			User:    &service.User{ID: 40, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{gid}},
			Group: &service.Group{
				ID: gid, Name: "h-strict", Platform: service.PlatformAnthropic, Status: service.StatusActive,
				Hydrated: true, IsExclusive: true, SubscriptionType: service.SubscriptionTypeHosting,
			},
		}
	}

	cases := []struct {
		name       string
		mutate     func(*service.APIKey)
		bearer     string
		remoteAddr string
		wantCode   int
		wantBody   string
	}{
		{
			name:     "missing_key",
			bearer:   "",
			wantCode: http.StatusUnauthorized,
			wantBody: "API_KEY_REQUIRED",
		},
		{
			name:     "unknown_key",
			bearer:   "sk-unknown",
			wantCode: http.StatusUnauthorized,
			wantBody: "INVALID_API_KEY",
		},
		{
			name:     "disabled_key",
			mutate:   func(k *service.APIKey) { k.Status = service.StatusDisabled },
			bearer:   "sk-t3-strict",
			wantCode: http.StatusUnauthorized,
			wantBody: "API_KEY_DISABLED",
		},
		{
			name:     "inactive_user",
			mutate:   func(k *service.APIKey) { k.User.Status = service.StatusDisabled },
			bearer:   "sk-t3-strict",
			wantCode: http.StatusUnauthorized,
			wantBody: "USER_INACTIVE",
		},
		{
			name:     "disabled_group",
			mutate:   func(k *service.APIKey) { k.Group.Status = service.StatusDisabled },
			bearer:   "sk-t3-strict",
			wantCode: http.StatusForbidden,
			wantBody: "GROUP_DISABLED",
		},
		{
			name:     "group_not_allowed",
			mutate:   func(k *service.APIKey) { k.User.AllowedGroups = nil },
			bearer:   "sk-t3-strict",
			wantCode: http.StatusForbidden,
			wantBody: "GROUP_NOT_ALLOWED",
		},
		{
			name:       "ip_whitelist_denied",
			mutate:     func(k *service.APIKey) { k.IPWhitelist = []string{"96.44.135.89"} },
			bearer:     "sk-t3-strict",
			remoteAddr: "203.0.113.5:54321",
			wantCode:   http.StatusForbidden,
			wantBody:   "ACCESS_DENIED",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k := baseKey()
			if tc.mutate != nil {
				tc.mutate(k)
			}
			var touchCalls, subCalls atomic.Int32
			apiKeySvc, subSvc, cfg := newT3LimitsAuthTestServices(k, config.RunModeStandard, &touchCalls, &subCalls)

			rec := runT3LimitsAuthRequest(
				gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)),
				http.MethodGet, "/v1/t3/usage-limits", tc.bearer, tc.remoteAddr,
			)
			require.Equal(t, tc.wantCode, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.wantBody)
			require.Zero(t, touchCalls.Load())
			require.Zero(t, subCalls.Load())
		})
	}
}

func TestAPIKeyAuth_T3UsageLimits_NonGETDoesNotSkipBilling(t *testing.T) {
	gid := int64(54)
	apiKey := &service.APIKey{
		ID:      501,
		UserID:  50,
		Key:     "sk-t3-post-exhausted",
		Status:  service.StatusAPIKeyQuotaExhausted,
		GroupID: &gid,
		User:    &service.User{ID: 50, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{gid}},
		Group: &service.Group{
			ID: gid, Name: "h-post", Platform: service.PlatformAnthropic, Status: service.StatusActive,
			Hydrated: true, IsExclusive: true, SubscriptionType: service.SubscriptionTypeHosting,
		},
	}
	var touchCalls, subCalls atomic.Int32
	apiKeySvc, subSvc, cfg := newT3LimitsAuthTestServices(apiKey, config.RunModeStandard, &touchCalls, &subCalls)

	rec := runT3LimitsAuthRequest(
		gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)),
		http.MethodPost, "/v1/t3/usage-limits", apiKey.Key, "",
	)
	require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "API_KEY_QUOTA_EXHAUSTED")
	require.Zero(t, touchCalls.Load())
}

func TestAPIKeyAuth_UsagePathExpiredBehaviorUnchanged(t *testing.T) {
	gid := int64(55)
	past := time.Now().Add(-time.Hour)
	apiKey := &service.APIKey{
		ID:        601,
		UserID:    60,
		Key:       "sk-usage-expired",
		Status:    service.StatusAPIKeyExpired,
		ExpiresAt: &past,
		GroupID:   &gid,
		User:      &service.User{ID: 60, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{gid}},
		Group: &service.Group{
			ID: gid, Name: "h-usage", Platform: service.PlatformAnthropic, Status: service.StatusActive,
			Hydrated: true, IsExclusive: true, SubscriptionType: service.SubscriptionTypeHosting,
		},
	}
	var touchCalls, subCalls atomic.Int32
	apiKeySvc, subSvc, cfg := newT3LimitsAuthTestServices(apiKey, config.RunModeStandard, &touchCalls, &subCalls)

	rec := runT3LimitsAuthRequest(
		gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)),
		http.MethodGet, "/v1/usage", apiKey.Key, "",
	)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}
