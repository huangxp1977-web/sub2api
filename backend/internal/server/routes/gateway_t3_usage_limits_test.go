package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/web"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type t3LimitsRouteAPIKeyRepo struct {
	service.APIKeyRepository
	keys       map[string]*service.APIKey
	touchCalls atomic.Int32
}

func (r *t3LimitsRouteAPIKeyRepo) GetByKeyForAuth(_ context.Context, key string) (*service.APIKey, error) {
	found, ok := r.keys[key]
	if !ok || found == nil {
		return nil, service.ErrAPIKeyNotFound
	}
	cp := *found
	if found.User != nil {
		u := *found.User
		cp.User = &u
	}
	if found.Group != nil {
		g := *found.Group
		cp.Group = &g
	}
	return &cp, nil
}

func (r *t3LimitsRouteAPIKeyRepo) UpdateLastUsed(context.Context, int64, time.Time) error {
	r.touchCalls.Add(1)
	return nil
}

type t3LimitsRouteSubRepo struct {
	service.UserSubscriptionRepository
	calls atomic.Int32
}

func (r *t3LimitsRouteSubRepo) GetActiveByUserIDAndGroupID(context.Context, int64, int64) (*service.UserSubscription, error) {
	r.calls.Add(1)
	return nil, service.ErrSubscriptionNotFound
}

type t3LimitsRouteReader struct {
	calls atomic.Int32
	fn    func(ctx context.Context, userID int64, now time.Time) ([]hosting.T3UsageLimitAccount, error)
}

func (r *t3LimitsRouteReader) ReadUserT3UsageLimits(ctx context.Context, userID int64, now time.Time) ([]hosting.T3UsageLimitAccount, error) {
	r.calls.Add(1)
	if r.fn == nil {
		return []hosting.T3UsageLimitAccount{}, nil
	}
	return r.fn(ctx, userID, now)
}

func newT3LimitsRouteTestRouter(
	keys map[string]*service.APIKey,
	reader service.HostingUsageLimitsReader,
) (*gin.Engine, *t3LimitsRouteAPIKeyRepo, *t3LimitsRouteSubRepo) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		RunMode: config.RunModeStandard,
		Gateway: config.GatewayConfig{
			MaxBodySize:     1024 * 1024,
			TextMaxBodySize: 1024 * 1024,
		},
	}
	keyRepo := &t3LimitsRouteAPIKeyRepo{keys: keys}
	subRepo := &t3LimitsRouteSubRepo{}
	apiKeySvc := service.NewAPIKeyService(keyRepo, nil, nil, nil, nil, nil, cfg)
	subSvc := service.NewSubscriptionService(nil, subRepo, nil, nil, nil)
	gwSvc := service.NewGatewayService(
		nil, nil, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	if reader != nil {
		gwSvc.SetHostingUsageLimitsReader(reader)
	}
	gwHandler := handler.NewGatewayHandler(
		gwSvc, nil, nil, nil, nil, nil, nil, nil,
		apiKeySvc, nil, nil, nil, nil, cfg, nil,
	)

	router := gin.New()
	if web.HasEmbeddedFrontend() {
		router.Use(web.ServeEmbeddedFrontend())
	}
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{Gateway: gwHandler, OpenAIGateway: &handler.OpenAIGatewayHandler{}},
		servermiddleware.NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg),
		apiKeySvc,
		subSvc,
		nil,
		nil,
		nil,
		cfg,
	)
	return router, keyRepo, subRepo
}

func TestGatewayRoutesT3UsageLimitsPathIsRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouter()
	for _, route := range router.Routes() {
		if route.Method == http.MethodGet && route.Path == "/v1/t3/usage-limits" {
			return
		}
	}
	t.Fatal("GET /v1/t3/usage-limits should be registered")
}

func TestGatewayRoutesT3UsageLimits_UnassignedKeyReturnsEmptyAccounts(t *testing.T) {
	unassignedKey := &service.APIKey{
		ID:     1,
		UserID: 10,
		Key:    "sk-unassigned",
		Status: service.StatusActive,
		User:   &service.User{ID: 10, Role: service.RoleUser, Status: service.StatusActive, Balance: 0},
	}
	reader := &t3LimitsRouteReader{}
	router, keyRepo, subRepo := newT3LimitsRouteTestRouter(map[string]*service.APIKey{unassignedKey.Key: unassignedKey}, reader)

	req := httptest.NewRequest(http.MethodGet, "/v1/t3/usage-limits", nil)
	req.Header.Set("Authorization", "Bearer "+unassignedKey.Key)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Empty(t, rec.Header().Get("Location"))
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	require.NotContains(t, strings.ToLower(rec.Body.String()), "<!doctype html>")
	require.JSONEq(t, `{"version":1,"accounts":[]}`, rec.Body.String())
	require.Zero(t, reader.calls.Load())
	require.Zero(t, keyRepo.touchCalls.Load())
	require.Zero(t, subRepo.calls.Load())
}

func TestGatewayRoutesT3UsageLimits_FullAuthAndHostingDispatch(t *testing.T) {
	hostingGID := int64(80)
	subGID := int64(81)
	past := time.Now().Add(-time.Hour)
	resets := "2026-12-25T17:30:00Z"

	keys := map[string]*service.APIKey{
		"sk-hosting-exhausted": {
			ID:      10,
			UserID:  100,
			Key:     "sk-hosting-exhausted",
			Status:  service.StatusAPIKeyQuotaExhausted,
			GroupID: &hostingGID,
			User:    &service.User{ID: 100, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{hostingGID}},
			Group: &service.Group{
				ID: hostingGID, Name: "internal-hosting-name", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true, IsExclusive: true,
				PortalKeyHidden: true, SubscriptionType: service.SubscriptionTypeHosting,
			},
		},
		"sk-hosting-expired": {
			ID:        11,
			UserID:    100,
			Key:       "sk-hosting-expired",
			Status:    service.StatusActive,
			ExpiresAt: &past,
			GroupID:   &hostingGID,
			User:      &service.User{ID: 100, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{hostingGID}},
			Group: &service.Group{
				ID: hostingGID, Name: "internal-hosting-name", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true, IsExclusive: true,
				SubscriptionType: service.SubscriptionTypeHosting,
			},
		},
		"sk-sub": {
			ID:      12,
			UserID:  100,
			Key:     "sk-sub",
			Status:  service.StatusActive,
			GroupID: &subGID,
			User:    &service.User{ID: 100, Role: service.RoleUser, Status: service.StatusActive},
			Group: &service.Group{
				ID: subGID, Name: "sub-group", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true,
				SubscriptionType: service.SubscriptionTypeSubscription,
			},
		},
	}

	reader := &t3LimitsRouteReader{
		fn: func(_ context.Context, userID int64, _ time.Time) ([]hosting.T3UsageLimitAccount, error) {
			require.Equal(t, int64(100), userID)
			return []hosting.T3UsageLimitAccount{{
				ID:    hosting.T3OpaqueCardID(700),
				Label: "Claude 卡 1",
				Windows: []hosting.T3UsageLimitWindow{
					{ID: "five_hour", Kind: "session", Label: "5 小时", UsedPercent: 100, ResetsAt: &resets},
				},
			}}, nil
		},
	}
	router, keyRepo, subRepo := newT3LimitsRouteTestRouter(keys, reader)

	t.Run("missing_key_returns_401", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/t3/usage-limits", nil))
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	t.Run("expired_key_returns_403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/v1/t3/usage-limits", nil)
		req.Header.Set("Authorization", "Bearer sk-hosting-expired")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Contains(t, rec.Body.String(), "API_KEY_EXPIRED")
	})

	t.Run("hosting_exhausted_hidden_key_returns_200", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/v1/t3/usage-limits", nil)
		req.Header.Set("Authorization", "Bearer sk-hosting-exhausted")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		require.Contains(t, rec.Body.String(), `"usedPercent":100`)
		require.NotContains(t, rec.Body.String(), "internal-hosting-name")
	})

	t.Run("subscription_key_returns_empty_accounts", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/v1/t3/usage-limits", nil)
		req.Header.Set("Authorization", "Bearer sk-sub")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		require.JSONEq(t, `{"version":1,"accounts":[]}`, rec.Body.String())
	})

	t.Run("post_method_is_not_routed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/t3/usage-limits", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer sk-hosting-exhausted")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusNotFound, rec.Code)
	})

	require.Zero(t, keyRepo.touchCalls.Load(), "must never call TouchLastUsed")
	require.Zero(t, subRepo.calls.Load(), "must never query user_subscriptions")
}
