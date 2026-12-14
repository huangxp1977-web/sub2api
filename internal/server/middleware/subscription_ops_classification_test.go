package middleware

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type subscriptionOpsKeyRepo struct {
	service.APIKeyRepository
	key *service.APIKey
}

func (r *subscriptionOpsKeyRepo) GetByKeyForAuth(context.Context, string) (*service.APIKey, error) {
	return r.key, nil
}

type subscriptionOpsRepo struct {
	service.UserSubscriptionRepository
	getActive func(context.Context, int64, int64) (*service.UserSubscription, error)
}

func (r *subscriptionOpsRepo) GetActiveByUserIDAndGroupID(ctx context.Context, userID, groupID int64) (*service.UserSubscription, error) {
	return r.getActive(ctx, userID, groupID)
}

func TestAPIKeyAuthSubscription403SetsOpsType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, code, message  string
		noService, suspended bool
	}{
		{"missing", "SUBSCRIPTION_NOT_FOUND", "No active subscription found for this group", false, false},
		{"missing-service", "SUBSCRIPTION_NOT_FOUND", "No active subscription found for this group", true, false},
		{"invalid", "SUBSCRIPTION_INVALID", `error: code=403 reason="SUBSCRIPTION_SUSPENDED" message="subscription is suspended" metadata=map[]`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &service.Group{ID: 42, Name: "subscription", Status: service.StatusActive, Platform: service.PlatformAnthropic, Hydrated: true, SubscriptionType: service.SubscriptionTypeSubscription}
			user := &service.User{ID: 7, Status: service.StatusActive, Concurrency: 3}
			key := &service.APIKey{ID: 100, UserID: user.ID, Key: "classification-test-key", Status: service.StatusActive, User: user, GroupID: &group.ID, Group: group}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			keyService := service.NewAPIKeyService(&subscriptionOpsKeyRepo{key: key}, nil, nil, nil, nil, nil, cfg)
			var subscriptionService *service.SubscriptionService
			if !tc.noService {
				subscriptionService = service.NewSubscriptionService(nil, &subscriptionOpsRepo{getActive: func(context.Context, int64, int64) (*service.UserSubscription, error) {
					if !tc.suspended {
						return nil, service.ErrSubscriptionNotFound
					}
					return &service.UserSubscription{ID: 55, UserID: user.ID, GroupID: group.ID, Status: service.SubscriptionStatusSuspended, ExpiresAt: time.Now().Add(time.Hour)}, nil
				}}, nil, nil, cfg)
				t.Cleanup(subscriptionService.Stop)
			}
			var markerType, markerCode string
			routeReached := false
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Next()
				markerType, markerCode = service.OpsLocalErrorType(c)
			})
			router.GET("/v1/models", gin.HandlerFunc(NewAPIKeyAuthMiddleware(keyService, subscriptionService, cfg)), func(c *gin.Context) {
				routeReached = true
				c.Status(http.StatusOK)
			})
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			req.Header.Set("x-api-key", key.Key)
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code)
			require.JSONEq(t, fmt.Sprintf(`{"code":%q,"message":%q}`, tc.code, tc.message), w.Body.String())
			require.False(t, routeReached)
			require.Equal(t, "subscription_error", markerType)
			require.Equal(t, tc.code, markerCode)
		})
	}
}
