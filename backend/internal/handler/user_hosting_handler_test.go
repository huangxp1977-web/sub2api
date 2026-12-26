package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubUserHostingPortalReader struct {
	gotUserID int64
	cards     []hosting.PortalCard
	err       error
}

func (s *stubUserHostingPortalReader) ReadUserPortalCards(_ context.Context, userID int64, _ time.Time) ([]hosting.PortalCard, error) {
	s.gotUserID = userID
	if s.err != nil {
		return nil, s.err
	}
	return s.cards, nil
}

func invokeUserHostingCards(h *UserHostingHandler, subject *middleware2.AuthSubject, target string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, target, nil)
	if subject != nil {
		c.Set(string(middleware2.ContextKeyUser), *subject)
	}
	h.GetMyCards(c)
	return rec
}

func TestUserHostingHandler_IgnoresForeignQueryParamsAndUsesJWTSubject(t *testing.T) {
	reader := &stubUserHostingPortalReader{cards: nil}
	h := NewUserHostingHandler(service.NewUserHostingService(reader))

	rec := invokeUserHostingCards(h, &middleware2.AuthSubject{UserID: 10}, "/api/v1/user/hosting/cards?user_id=999&group_id=88")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int64(10), reader.gotUserID)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	var resp struct {
		Code int `json:"code"`
		Data struct {
			Cards []hosting.PortalCard `json:"cards"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, 0, resp.Code)
	require.NotNil(t, resp.Data.Cards)
	require.Empty(t, resp.Data.Cards)
	require.Contains(t, rec.Body.String(), `"cards":[]`)
}

func TestUserHostingHandler_UnauthenticatedReturns401(t *testing.T) {
	reader := &stubUserHostingPortalReader{}
	h := NewUserHostingHandler(service.NewUserHostingService(reader))

	rec := invokeUserHostingCards(h, nil, "/api/v1/user/hosting/cards")
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	require.Zero(t, reader.gotUserID)
}

func TestUserHostingHandler_FailsClosedWithoutLeakingDBErrors(t *testing.T) {
	t.Run("runtime_unavailable_503", func(t *testing.T) {
		h := NewUserHostingHandler(service.NewUserHostingService(nil))
		rec := invokeUserHostingCards(h, &middleware2.AuthSubject{UserID: 10}, "/api/v1/user/hosting/cards")
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	})

	t.Run("db_error_500_no_leak", func(t *testing.T) {
		reader := &stubUserHostingPortalReader{err: errors.New("pq: connection refused to 10.0.0.5 on hosting.card")}
		h := NewUserHostingHandler(service.NewUserHostingService(reader))
		rec := invokeUserHostingCards(h, &middleware2.AuthSubject{UserID: 10}, "/api/v1/user/hosting/cards")
		require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		lower := strings.ToLower(rec.Body.String())
		require.NotContains(t, lower, "pq:")
		require.NotContains(t, lower, "10.0.0.5")
		require.NotContains(t, lower, "hosting.card")
	})
}

func TestUserHostingHandler_ResponseContainsOnlyWhitelistFields(t *testing.T) {
	masked := "al***@example.com"
	plan := "pro"
	exp := "2027-01-01T00:00:00Z"
	reqs := int64(12)
	cost := 15.5
	used := 15.0
	cap5 := 30.0
	pct := 50.0
	resets := "2026-12-26T09:00:00Z"

	reader := &stubUserHostingPortalReader{
		cards: []hosting.PortalCard{{
			ID:                      hosting.T3OpaqueCardID(98765),
			Ordinal:                 1,
			Label:                   "Claude 卡 1",
			MaskedClaudeID:          &masked,
			PlanCode:                &plan,
			EffectiveAt:             "2026-12-01T00:00:00Z",
			ExpiresAt:               &exp,
			Active:                  true,
			IsCurrent:               true,
			CumulativeRequests:      &reqs,
			CumulativeActualCostUSD: &cost,
			FiveHour: hosting.PortalWindow{
				Status:      hosting.PortalWindowVerified,
				UsedUSD:     &used,
				CapacityUSD: &cap5,
				UsedPercent: &pct,
				ResetsAt:    &resets,
			},
			SevenDay: hosting.PortalWindow{Status: hosting.PortalWindowUnknown},
		}},
	}
	h := NewUserHostingHandler(service.NewUserHostingService(reader))
	rec := invokeUserHostingCards(h, &middleware2.AuthSubject{UserID: 10}, "/api/v1/user/hosting/cards")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	lower := strings.ToLower(rec.Body.String())
	for _, forbidden := range []string{"98765", "card_id", "account_id", "group_id", "fallback", "backup", "gpt", "antigravity", "gemini"} {
		require.NotContains(t, lower, forbidden)
	}
}
