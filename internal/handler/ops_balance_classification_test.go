package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type balanceOpsAPIKeyRepo struct {
	service.APIKeyRepository
	fixture service.APIKey
}

func (r *balanceOpsAPIKeyRepo) GetByKeyForAuth(_ context.Context, key string) (*service.APIKey, error) {
	if key != r.fixture.Key {
		return nil, service.ErrAPIKeyNotFound
	}
	copyKey, copyUser, copyGroup := r.fixture, *r.fixture.User, *r.fixture.Group
	copyKey.User, copyKey.Group = &copyUser, &copyGroup
	copyKey.GroupID = &copyGroup.ID
	return &copyKey, nil
}

func TestOpsErrorLoggerMiddleware_Balance403UsesLocalType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const route = "/v1/chat/completions"
	const response = `{"code":"INSUFFICIENT_BALANCE","message":"Insufficient account balance"}`
	newRouter := func(t *testing.T) *gin.Engine {
		t.Helper()
		setupOpsErrorLogTestQueue(t, 2)
		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		return router
	}

	for _, tc := range []struct {
		name    string
		balance float64
	}{{"local_zero", 0}, {"local_negative", -0.01}} {
		t.Run(tc.name, func(t *testing.T) {
			router := newRouter(t)
			user := &service.User{ID: 10, Status: service.StatusActive, Role: service.RoleUser, Balance: tc.balance}
			group := &service.Group{ID: 20, Status: service.StatusActive, Platform: service.PlatformComposite, SubscriptionType: service.SubscriptionTypeStandard, Hydrated: true}
			repo := &balanceOpsAPIKeyRepo{fixture: service.APIKey{
				ID: 30, UserID: user.ID, Key: "test-balance-ops-key", Status: service.StatusActive,
				User: user, Group: group, GroupID: &group.ID,
			}}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			keys := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)
			router.Use(gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, cfg)))
			routeCalled := false
			router.POST(route, func(c *gin.Context) {
				routeCalled = true
				c.Status(http.StatusOK)
			})

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, route, nil)
			req.Header.Set("Authorization", "Bearer "+repo.fixture.Key)
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code)
			require.JSONEq(t, response, w.Body.String())
			require.False(t, routeCalled)
			require.Equal(t, int64(1), OpsErrorLogQueueLength())
			entry := (<-opsErrorLogQueue).entry
			require.Equal(t, "request", entry.ErrorPhase)
			require.Equal(t, "client_request", entry.ErrorSource)
			require.True(t, entry.IsBusinessLimited)
			require.Nil(t, entry.AccountID)
			require.Nil(t, entry.UpstreamStatusCode)
			require.Equal(t, "billing_error", entry.ErrorType)
			require.Equal(t, "P3", entry.Severity)
			require.Equal(t, "quota", service.MapUserErrorCategory(entry.ErrorPhase, entry.ErrorType))
		})
	}

	t.Run("upstream", func(t *testing.T) {
		router := newRouter(t)
		router.POST(route, func(c *gin.Context) {
			service.SetOpsUpstreamError(c, http.StatusForbidden, "upstream rejected request", "")
			c.Data(http.StatusForbidden, "application/json", []byte(response))
		})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, route, nil))
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Equal(t, int64(1), OpsErrorLogQueueLength())
		entry := (<-opsErrorLogQueue).entry
		require.Equal(t, "api_error", entry.ErrorType)
		require.Equal(t, "upstream", entry.ErrorPhase)
		require.Equal(t, "upstream_http", entry.ErrorSource)
		require.False(t, entry.IsBusinessLimited)
		require.Equal(t, "upstream", service.MapUserErrorCategory(entry.ErrorPhase, entry.ErrorType))
	})
}
