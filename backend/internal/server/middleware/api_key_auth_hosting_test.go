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

func newHostingAuthTestService(apiKey *service.APIKey, subCalls *atomic.Int32) (*service.APIKeyService, *service.SubscriptionService, *config.Config) {
	cfg := &config.Config{RunMode: config.RunModeStandard}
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
		updateLastUsed: func(context.Context, int64, time.Time) error { return nil },
	}
	subRepo := fakeGoogleSubscriptionRepo{
		getActive: func(_ context.Context, _, _ int64) (*service.UserSubscription, error) {
			if subCalls != nil {
				subCalls.Add(1)
			}
			return nil, service.ErrSubscriptionNotFound
		},
	}
	return service.NewAPIKeyService(apiKeyRepo, nil, nil, nil, nil, nil, cfg),
		service.NewSubscriptionService(nil, subRepo, nil, nil, nil),
		cfg
}

func runAuthRequest(mw gin.HandlerFunc, path string, key string, useGoogleHeader bool) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(mw)
	r.POST(path, func(c *gin.Context) {
		_, hasSub := GetSubscriptionFromContext(c)
		if hasSub {
			c.Header("X-Has-Subscription", "true")
		}
		c.Status(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	if useGoogleHeader {
		req.Header.Set("x-goog-api-key", key)
	} else {
		req.Header.Set("x-api-key", key)
	}
	r.ServeHTTP(rec, req)
	return rec
}

func TestAPIKeyAuth_HostingGroup_AllowsZeroBalanceWithoutSubscriptionWhenAllowed(t *testing.T) {
	gid := int64(30)
	apiKey := &service.APIKey{
		ID:      1,
		UserID:  10,
		Key:     "sk-hosting-ok",
		Status:  service.StatusActive,
		GroupID: &gid,
		User: &service.User{
			ID:            10,
			Role:          service.RoleUser,
			Status:        service.StatusActive,
			Balance:       0,
			AllowedGroups: []int64{gid},
		},
		Group: &service.Group{
			ID:               gid,
			Name:             "hosting-a",
			Platform:         service.PlatformAnthropic,
			Status:           service.StatusActive,
			Hydrated:         true,
			IsExclusive:      true,
			SubscriptionType: service.SubscriptionTypeHosting,
		},
	}

	var subCalls atomic.Int32
	apiKeySvc, subSvc, cfg := newHostingAuthTestService(apiKey, &subCalls)

	rec := runAuthRequest(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)), "/v1/messages", apiKey.Key, false)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Empty(t, rec.Header().Get("X-Has-Subscription"))
	require.Zero(t, subCalls.Load(), "hosting auth must not query user_subscriptions")

	googleRec := runAuthRequest(APIKeyAuthWithSubscriptionGoogle(apiKeySvc, subSvc, cfg), "/v1beta/models", apiKey.Key, true)
	require.Equal(t, http.StatusOK, googleRec.Code, googleRec.Body.String())
	require.Empty(t, googleRec.Header().Get("X-Has-Subscription"))
	require.Zero(t, subCalls.Load(), "google hosting auth must not query user_subscriptions")
}

func TestAPIKeyAuth_HostingGroup_RejectsWhenNotInAllowedGroups(t *testing.T) {
	for _, isExclusive := range []bool{true, false} {
		name := "exclusive"
		if !isExclusive {
			name = "defense_in_depth_non_exclusive"
		}
		t.Run(name, func(t *testing.T) {
			gid := int64(31)
			apiKey := &service.APIKey{
				ID:      2,
				UserID:  11,
				Key:     "sk-hosting-denied",
				Status:  service.StatusActive,
				GroupID: &gid,
				User: &service.User{
					ID:            11,
					Role:          service.RoleUser,
					Status:        service.StatusActive,
					Balance:       100,
					AllowedGroups: []int64{},
				},
				Group: &service.Group{
					ID:               gid,
					Name:             "hosting-denied",
					Platform:         service.PlatformAnthropic,
					Status:           service.StatusActive,
					Hydrated:         true,
					IsExclusive:      isExclusive,
					SubscriptionType: service.SubscriptionTypeHosting,
				},
			}

			var subCalls atomic.Int32
			apiKeySvc, subSvc, cfg := newHostingAuthTestService(apiKey, &subCalls)

			rec := runAuthRequest(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)), "/v1/messages", apiKey.Key, false)
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "GROUP_NOT_ALLOWED")
			require.Zero(t, subCalls.Load())

			googleRec := runAuthRequest(APIKeyAuthWithSubscriptionGoogle(apiKeySvc, subSvc, cfg), "/v1beta/models", apiKey.Key, true)
			require.Equal(t, http.StatusForbidden, googleRec.Code, googleRec.Body.String())
			require.Zero(t, subCalls.Load())
		})
	}
}

func TestAPIKeyAuth_HostingGroup_StillEnforcesKeyExpiryAndQuota(t *testing.T) {
	gid := int64(32)
	past := time.Now().Add(-time.Hour)
	cases := []struct {
		name     string
		status   string
		expires  *time.Time
		quota    float64
		used     float64
		wantCode int
		wantBody string
	}{
		{name: "expired status", status: service.StatusAPIKeyExpired, wantCode: http.StatusForbidden, wantBody: "API_KEY_EXPIRED"},
		{name: "expired time", status: service.StatusActive, expires: &past, wantCode: http.StatusForbidden, wantBody: "API_KEY_EXPIRED"},
		{name: "quota exhausted status", status: service.StatusAPIKeyQuotaExhausted, wantCode: http.StatusTooManyRequests, wantBody: "API_KEY_QUOTA_EXHAUSTED"},
		{name: "quota exhausted usage", status: service.StatusActive, quota: 10, used: 10, wantCode: http.StatusTooManyRequests, wantBody: "API_KEY_QUOTA_EXHAUSTED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apiKey := &service.APIKey{
				ID:        3,
				UserID:    12,
				Key:       "sk-hosting-limit",
				Status:    tc.status,
				ExpiresAt: tc.expires,
				Quota:     tc.quota,
				QuotaUsed: tc.used,
				GroupID:   &gid,
				User: &service.User{
					ID:            12,
					Role:          service.RoleUser,
					Status:        service.StatusActive,
					Balance:       0,
					AllowedGroups: []int64{gid},
				},
				Group: &service.Group{
					ID:               gid,
					Name:             "hosting-limit",
					Platform:         service.PlatformAnthropic,
					Status:           service.StatusActive,
					Hydrated:         true,
					IsExclusive:      true,
					SubscriptionType: service.SubscriptionTypeHosting,
				},
			}
			var subCalls atomic.Int32
			apiKeySvc, subSvc, cfg := newHostingAuthTestService(apiKey, &subCalls)

			rec := runAuthRequest(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)), "/v1/messages", apiKey.Key, false)
			require.Equal(t, tc.wantCode, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.wantBody)
			require.Zero(t, subCalls.Load())
		})
	}
}

func TestAPIKeyAuth_SubscriptionAndStandardUnaffected(t *testing.T) {
	t.Run("standard zero balance returns INSUFFICIENT_BALANCE", func(t *testing.T) {
		gid := int64(40)
		apiKey := &service.APIKey{
			ID:      10,
			UserID:  20,
			Key:     "sk-standard-zero",
			Status:  service.StatusActive,
			GroupID: &gid,
			User:    &service.User{ID: 20, Role: service.RoleUser, Status: service.StatusActive, Balance: 0},
			Group:   &service.Group{ID: gid, Name: "std", Status: service.StatusActive, Hydrated: true, SubscriptionType: service.SubscriptionTypeStandard},
		}
		var subCalls atomic.Int32
		apiKeySvc, subSvc, cfg := newHostingAuthTestService(apiKey, &subCalls)

		rec := runAuthRequest(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)), "/v1/messages", apiKey.Key, false)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "INSUFFICIENT_BALANCE")
		require.Zero(t, subCalls.Load())

		googleRec := runAuthRequest(APIKeyAuthWithSubscriptionGoogle(apiKeySvc, subSvc, cfg), "/v1beta/models", apiKey.Key, true)
		require.Equal(t, http.StatusForbidden, googleRec.Code, googleRec.Body.String())
		require.Contains(t, googleRec.Body.String(), "Insufficient account balance")
	})

	t.Run("subscription without active subscription returns SUBSCRIPTION_NOT_FOUND", func(t *testing.T) {
		gid := int64(41)
		apiKey := &service.APIKey{
			ID:      11,
			UserID:  21,
			Key:     "sk-sub-missing",
			Status:  service.StatusActive,
			GroupID: &gid,
			User:    &service.User{ID: 21, Role: service.RoleUser, Status: service.StatusActive, Balance: 100},
			Group:   &service.Group{ID: gid, Name: "sub", Status: service.StatusActive, Hydrated: true, SubscriptionType: service.SubscriptionTypeSubscription},
		}
		var subCalls atomic.Int32
		apiKeySvc, subSvc, cfg := newHostingAuthTestService(apiKey, &subCalls)

		rec := runAuthRequest(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)), "/v1/messages", apiKey.Key, false)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "SUBSCRIPTION_NOT_FOUND")
		require.Equal(t, int32(1), subCalls.Load())

		googleRec := runAuthRequest(APIKeyAuthWithSubscriptionGoogle(apiKeySvc, subSvc, cfg), "/v1beta/models", apiKey.Key, true)
		require.Equal(t, http.StatusForbidden, googleRec.Code, googleRec.Body.String())
		require.Contains(t, googleRec.Body.String(), "No active subscription found for this group")
		require.Equal(t, int32(2), subCalls.Load())
	})

	t.Run("unknown subscription type still fails closed with 503", func(t *testing.T) {
		gid := int64(42)
		apiKey := &service.APIKey{
			ID:      12,
			UserID:  22,
			Key:     "sk-unknown-mode",
			Status:  service.StatusActive,
			GroupID: &gid,
			User:    &service.User{ID: 22, Role: service.RoleUser, Status: service.StatusActive, Balance: 100, AllowedGroups: []int64{gid}},
			Group:   &service.Group{ID: gid, Name: "unknown", Status: service.StatusActive, Hydrated: true, SubscriptionType: "mystery_mode"},
		}
		var subCalls atomic.Int32
		apiKeySvc, subSvc, cfg := newHostingAuthTestService(apiKey, &subCalls)

		rec := runAuthRequest(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)), "/v1/messages", apiKey.Key, false)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "BILLING_SERVICE_ERROR")

		googleRec := runAuthRequest(APIKeyAuthWithSubscriptionGoogle(apiKeySvc, subSvc, cfg), "/v1beta/models", apiKey.Key, true)
		require.Equal(t, http.StatusServiceUnavailable, googleRec.Code, googleRec.Body.String())
	})
}
