//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubSubscriptionRepoForOpsError struct {
	service.UserSubscriptionRepository
	sub *service.UserSubscription
	err error
}

func (r *stubSubscriptionRepoForOpsError) GetActiveByUserIDAndGroupID(context.Context, int64, int64) (*service.UserSubscription, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.sub, nil
}

func TestAPIKeyAuthOpsLocalErrorTypeClassification(t *testing.T) {
	gin.SetMode(gin.TestMode)

	runCase := func(t *testing.T, key *service.APIKey, subSvc *service.SubscriptionService) (int, string, string) {
		t.Helper()
		repo := &stubApiKeyRepo{getByKey: func(context.Context, string) (*service.APIKey, error) {
			return key, nil
		}}
		cfg := &config.Config{RunMode: config.RunModeStandard}
		apiKeySvc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)

		var gotErrType, gotErrCode string
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Next()
			gotErrType, gotErrCode = service.OpsLocalErrorType(c)
		})
		r.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg)))
		r.POST("/v1/messages", func(c *gin.Context) { c.Status(http.StatusOK) })

		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set("x-api-key", "sk-test-ops-error-type")
		r.ServeHTTP(w, req)
		return w.Code, gotErrType, gotErrCode
	}

	t.Run("zero balance marks billing_error", func(t *testing.T) {
		groupID := int64(10)
		key := &service.APIKey{
			ID:      1,
			UserID:  100,
			GroupID: &groupID,
			Status:  service.StatusActive,
			User:    &service.User{ID: 100, Status: service.StatusActive, Balance: 0},
			Group:   &service.Group{ID: groupID, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard},
		}
		status, errType, errCode := runCase(t, key, nil)
		require.Equal(t, http.StatusForbidden, status)
		require.Equal(t, "billing_error", errType)
		require.Equal(t, "INSUFFICIENT_BALANCE", errCode)
	})

	t.Run("negative balance marks billing_error", func(t *testing.T) {
		groupID := int64(10)
		key := &service.APIKey{
			ID:      2,
			UserID:  101,
			GroupID: &groupID,
			Status:  service.StatusActive,
			User:    &service.User{ID: 101, Status: service.StatusActive, Balance: -1.5},
			Group:   &service.Group{ID: groupID, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard},
		}
		status, errType, errCode := runCase(t, key, nil)
		require.Equal(t, http.StatusForbidden, status)
		require.Equal(t, "billing_error", errType)
		require.Equal(t, "INSUFFICIENT_BALANCE", errCode)
	})

	t.Run("missing subscription marks subscription_error", func(t *testing.T) {
		groupID := int64(20)
		key := &service.APIKey{
			ID:      3,
			UserID:  102,
			GroupID: &groupID,
			Status:  service.StatusActive,
			User:    &service.User{ID: 102, Status: service.StatusActive, Balance: 50},
			Group:   &service.Group{ID: groupID, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeSubscription},
		}
		subSvc := service.NewSubscriptionService(nil, &stubSubscriptionRepoForOpsError{err: service.ErrSubscriptionNotFound}, nil, nil, nil)
		status, errType, errCode := runCase(t, key, subSvc)
		require.Equal(t, http.StatusForbidden, status)
		require.Equal(t, "subscription_error", errType)
		require.Equal(t, "SUBSCRIPTION_NOT_FOUND", errCode)
	})

	t.Run("expired subscription marks subscription_error", func(t *testing.T) {
		groupID := int64(21)
		key := &service.APIKey{
			ID:      4,
			UserID:  103,
			GroupID: &groupID,
			Status:  service.StatusActive,
			User:    &service.User{ID: 103, Status: service.StatusActive, Balance: 50},
			Group:   &service.Group{ID: groupID, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeSubscription},
		}
		expiredSub := &service.UserSubscription{
			ID:        99,
			UserID:    103,
			GroupID:   groupID,
			Status:    service.SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(-time.Hour),
		}
		subSvc := service.NewSubscriptionService(nil, &stubSubscriptionRepoForOpsError{sub: expiredSub}, nil, nil, nil)
		status, errType, errCode := runCase(t, key, subSvc)
		require.Equal(t, http.StatusForbidden, status)
		require.Equal(t, "subscription_error", errType)
		require.Equal(t, "SUBSCRIPTION_INVALID", errCode)
	})

	t.Run("subscription usage limit exceeded keeps 429 without subscription_error override", func(t *testing.T) {
		groupID := int64(22)
		dailyLimit := 10.0
		key := &service.APIKey{
			ID:      5,
			UserID:  104,
			GroupID: &groupID,
			Status:  service.StatusActive,
			User:    &service.User{ID: 104, Status: service.StatusActive, Balance: 50},
			Group:   &service.Group{ID: groupID, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeSubscription, DailyLimitUSD: &dailyLimit},
		}
		now := time.Now()
		limitedSub := &service.UserSubscription{
			ID:               100,
			UserID:           104,
			GroupID:          groupID,
			Status:           service.SubscriptionStatusActive,
			ExpiresAt:        now.Add(24 * time.Hour),
			DailyWindowStart: &now,
			DailyUsageUSD:    12.0,
		}
		subSvc := service.NewSubscriptionService(nil, &stubSubscriptionRepoForOpsError{sub: limitedSub}, nil, nil, nil)
		status, errType, errCode := runCase(t, key, subSvc)
		require.Equal(t, http.StatusTooManyRequests, status)
		require.Empty(t, errType)
		require.Empty(t, errCode)
	})
}
