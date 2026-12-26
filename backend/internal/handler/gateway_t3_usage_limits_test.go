package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubHostingUsageLimitsReader struct {
	calls atomic.Int32
	fn    func(ctx context.Context, userID int64, now time.Time) ([]hosting.T3UsageLimitAccount, error)
}

func (s *stubHostingUsageLimitsReader) ReadUserT3UsageLimits(ctx context.Context, userID int64, now time.Time) ([]hosting.T3UsageLimitAccount, error) {
	s.calls.Add(1)
	if s.fn == nil {
		return []hosting.T3UsageLimitAccount{}, nil
	}
	return s.fn(ctx, userID, now)
}

func newT3LimitsTestHandler(reader service.HostingUsageLimitsReader) *GatewayHandler {
	cfg := &config.Config{RunMode: config.RunModeStandard}
	gwSvc := service.NewGatewayService(
		nil, nil, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	if reader != nil {
		gwSvc.SetHostingUsageLimitsReader(reader)
	}
	return NewGatewayHandler(
		gwSvc, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, cfg, nil,
	)
}

func invokeT3LimitsHandler(h *GatewayHandler, apiKey *service.APIKey) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/t3/usage-limits", nil)
	if apiKey != nil {
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	}
	h.T3UsageLimits(c)
	return rec
}

func TestGatewayHandlerT3UsageLimits_NonHostingReturnsEmptyAccounts(t *testing.T) {
	gid := int64(70)
	cases := []struct {
		name    string
		groupID *int64
		group   *service.Group
	}{
		{
			name:    "subscription",
			groupID: &gid,
			group: &service.Group{
				ID: gid, Name: "sub-group", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeSubscription,
			},
		},
		{
			name:    "standard",
			groupID: &gid,
			group: &service.Group{
				ID: gid, Name: "std-group", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard,
			},
		},
		{
			name:    "unassigned",
			groupID: nil,
			group:   nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := &stubHostingUsageLimitsReader{}
			h := newT3LimitsTestHandler(reader)
			rec := invokeT3LimitsHandler(h, &service.APIKey{
				ID:      1,
				UserID:  10,
				GroupID: tc.groupID,
				Group:   tc.group,
			})
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
			require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
			require.JSONEq(t, `{"version":1,"accounts":[]}`, rec.Body.String())
			require.Zero(t, reader.calls.Load())
		})
	}
}

func TestGatewayHandlerT3UsageLimits_HostingReturnsRawT3Payload(t *testing.T) {
	gid := int64(71)
	resets5h := "2026-12-25T17:00:00Z"

	t.Run("cards_payload", func(t *testing.T) {
		var gotUserID int64
		reader := &stubHostingUsageLimitsReader{
			fn: func(_ context.Context, userID int64, _ time.Time) ([]hosting.T3UsageLimitAccount, error) {
				gotUserID = userID
				return []hosting.T3UsageLimitAccount{{
					ID:    hosting.T3OpaqueCardID(999),
					Label: "Claude 卡 1",
					Windows: []hosting.T3UsageLimitWindow{
						{ID: "five_hour", Kind: "session", Label: "5 小时", UsedPercent: 15, ResetsAt: &resets5h},
						{ID: "weekly", Kind: "weekly", Label: "7 天", UsedPercent: 32.5},
					},
				}}, nil
			},
		}
		h := newT3LimitsTestHandler(reader)
		rec := invokeT3LimitsHandler(h, &service.APIKey{
			ID:      2,
			UserID:  42,
			GroupID: &gid,
			Group: &service.Group{
				ID: gid, Name: "secret-group-name", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, IsExclusive: true, PortalKeyHidden: true,
				SubscriptionType: service.SubscriptionTypeHosting,
			},
		})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, int64(42), gotUserID)
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
		require.NotContains(t, rec.Body.String(), `"data"`)
		require.NotContains(t, rec.Body.String(), `"secret-group-name"`)
		require.NotContains(t, rec.Body.String(), "999")

		var raw map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
		require.Equal(t, float64(1), raw["version"])
		accounts, ok := raw["accounts"].([]any)
		require.True(t, ok)
		require.Len(t, accounts, 1)
	})

	t.Run("nil_slice_marshals_as_empty_array", func(t *testing.T) {
		reader := &stubHostingUsageLimitsReader{
			fn: func(context.Context, int64, time.Time) ([]hosting.T3UsageLimitAccount, error) {
				return nil, nil
			},
		}
		h := newT3LimitsTestHandler(reader)
		rec := invokeT3LimitsHandler(h, &service.APIKey{
			ID:      3,
			UserID:  43,
			GroupID: &gid,
			Group: &service.Group{
				ID: gid, Platform: service.PlatformAnthropic, Status: service.StatusActive,
				IsExclusive: true, SubscriptionType: service.SubscriptionTypeHosting,
			},
		})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.JSONEq(t, `{"version":1,"accounts":[]}`, rec.Body.String())
	})
}

func TestGatewayHandlerT3UsageLimits_FailsClosedOnMissingGroupMetadataOrRuntime(t *testing.T) {
	gid := int64(72)

	t.Run("missing_group_metadata_when_group_id_set", func(t *testing.T) {
		reader := &stubHostingUsageLimitsReader{}
		h := newT3LimitsTestHandler(reader)
		rec := invokeT3LimitsHandler(h, &service.APIKey{
			ID:      4,
			UserID:  44,
			GroupID: &gid,
			Group:   nil,
		})
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		require.Zero(t, reader.calls.Load())
	})

	t.Run("hosting_runtime_unavailable", func(t *testing.T) {
		h := newT3LimitsTestHandler(nil)
		rec := invokeT3LimitsHandler(h, &service.APIKey{
			ID:      5,
			UserID:  45,
			GroupID: &gid,
			Group: &service.Group{
				ID: gid, Platform: service.PlatformAnthropic, Status: service.StatusActive,
				IsExclusive: true, SubscriptionType: service.SubscriptionTypeHosting,
			},
		})
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	})

	t.Run("db_error_returns_500_without_leaking_details", func(t *testing.T) {
		reader := &stubHostingUsageLimitsReader{
			fn: func(context.Context, int64, time.Time) ([]hosting.T3UsageLimitAccount, error) {
				return nil, errors.New("pq: connection refused to host 10.0.0.5 on hosting.card")
			},
		}
		h := newT3LimitsTestHandler(reader)
		rec := invokeT3LimitsHandler(h, &service.APIKey{
			ID:      6,
			UserID:  46,
			GroupID: &gid,
			Group: &service.Group{
				ID: gid, Platform: service.PlatformAnthropic, Status: service.StatusActive,
				IsExclusive: true, SubscriptionType: service.SubscriptionTypeHosting,
			},
		})
		require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		lower := strings.ToLower(rec.Body.String())
		require.NotContains(t, lower, "pq:")
		require.NotContains(t, lower, "10.0.0.5")
		require.NotContains(t, lower, "hosting")
	})
}
