package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type hostingHandlerAdminStub struct {
	*stubAdminService

	lastIssueInput             *service.IssueHostingCardInput
	issueCardResp              *hosting.Card
	issueCardErr               error
	listCardsUserID            int64
	listCardsResp              []hosting.CardState
	listCardsErr               error
	lastPolicyInput            *service.PublishHostingPolicyInput
	policyResp                 *hosting.PolicyVersion
	policyErr                  error
	listPoliciesResp           []hosting.PolicyVersion
	listPoliciesErr            error
	lastResolveInput           *service.ResolveHostingAttributionInput
	resolveResp                *service.ResolveHostingAttributionResult
	resolveErr                 error
	lastConvertGID             int64
	lastConvertInput           *service.ConvertGroupToHostingInput
	convertResp                *service.ConvertGroupToHostingResult
	convertErr                 error
	lastOverviewPage           int
	lastOverviewSize           int
	lastOverviewSearch         string
	lastOverviewIncludeExpired bool
	overviewResp               *service.HostingOverviewPage
	overviewErr                error
	lastDetailUserID           int64
	detailResp                 *service.HostingUserDetail
	detailErr                  error
	lastCalibInput             *hosting.CalibrationInput
	calibResp                  []hosting.CalibrationRecommendation
	calibErr                   error
}

func (s *hostingHandlerAdminStub) IssueHostingCard(_ context.Context, input service.IssueHostingCardInput) (*hosting.Card, error) {
	cp := input
	s.lastIssueInput = &cp
	return s.issueCardResp, s.issueCardErr
}

func (s *hostingHandlerAdminStub) ListHostingCards(_ context.Context, userID int64) ([]hosting.CardState, error) {
	s.listCardsUserID = userID
	return s.listCardsResp, s.listCardsErr
}

func (s *hostingHandlerAdminStub) PublishHostingPolicy(_ context.Context, input service.PublishHostingPolicyInput) (*hosting.PolicyVersion, error) {
	cp := input
	s.lastPolicyInput = &cp
	return s.policyResp, s.policyErr
}

func (s *hostingHandlerAdminStub) ListHostingPolicies(_ context.Context) ([]hosting.PolicyVersion, error) {
	return s.listPoliciesResp, s.listPoliciesErr
}

func (s *hostingHandlerAdminStub) ResolveHostingPendingAttribution(_ context.Context, input service.ResolveHostingAttributionInput) (*service.ResolveHostingAttributionResult, error) {
	cp := input
	s.lastResolveInput = &cp
	return s.resolveResp, s.resolveErr
}

func (s *hostingHandlerAdminStub) ConvertGroupToHosting(_ context.Context, groupID int64, input service.ConvertGroupToHostingInput) (*service.ConvertGroupToHostingResult, error) {
	s.lastConvertGID = groupID
	cp := input
	s.lastConvertInput = &cp
	return s.convertResp, s.convertErr
}

func (s *hostingHandlerAdminStub) ListHostingOverview(_ context.Context, page, pageSize int, search string, includeExpired bool) (*service.HostingOverviewPage, error) {
	s.lastOverviewPage = page
	s.lastOverviewSize = pageSize
	s.lastOverviewSearch = search
	s.lastOverviewIncludeExpired = includeExpired
	return s.overviewResp, s.overviewErr
}

func (s *hostingHandlerAdminStub) GetHostingUserDetail(_ context.Context, userID int64) (*service.HostingUserDetail, error) {
	s.lastDetailUserID = userID
	return s.detailResp, s.detailErr
}

func (s *hostingHandlerAdminStub) PreviewHostingCalibration(_ context.Context, input hosting.CalibrationInput) ([]hosting.CalibrationRecommendation, error) {
	cp := input
	s.lastCalibInput = &cp
	return s.calibResp, s.calibErr
}

func setupHostingHandlerRouter(svc service.AdminService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
		c.Set(middleware.ContextKeyAuthEmail, "ops@example.com")
		c.Next()
	})
	h := NewHostingHandler(svc)
	admin := r.Group("/api/v1/admin")
	admin.POST("/hosting/cards", h.IssueCard)
	admin.GET("/hosting/cards", h.ListCards)
	admin.POST("/hosting/policies", h.PublishPolicy)
	admin.GET("/hosting/policies", h.ListPolicies)
	admin.POST("/hosting/attributions/:usage_log_id/resolve", h.ResolvePendingAttribution)
	admin.GET("/hosting/overview", h.Overview)
	admin.GET("/hosting/users/:user_id/detail", h.GetUserDetail)
	admin.GET("/hosting/calibration/preview", h.PreviewCalibration)
	admin.POST("/groups/:id/convert-to-hosting", h.ConvertGroupToHosting)
	return r
}

func TestHostingHandler_IssueCard(t *testing.T) {
	eff := time.Date(2026, 1, 31, 2, 0, 0, 0, hosting.BeijingLocation)
	exp := time.Date(2026, 2, 28, 2, 0, 0, 0, hosting.BeijingLocation).UTC()
	plan := "default"
	stub := &hostingHandlerAdminStub{
		stubAdminService: newStubAdminService(),
		issueCardResp: &hosting.Card{
			CardID:      12,
			UserID:      7,
			Ordinal:     1,
			PlanCode:    &plan,
			EffectiveAt: eff.UTC(),
			ExpiresAt:   &exp,
			EvidenceRef: "order:1",
			IsCurrent:   true,
		},
	}
	r := setupHostingHandlerRouter(stub)

	body := `{"user_id":7,"effective_at":"2026-01-31T02:00:00+08:00","evidence_ref":"order:1","set_current":true}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/hosting/cards", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, stub.lastIssueInput)
	require.Equal(t, int64(7), stub.lastIssueInput.UserID)
	require.Equal(t, "order:1", stub.lastIssueInput.EvidenceRef)
	require.True(t, stub.lastIssueInput.SetCurrent)
	require.Equal(t, int64(42), stub.lastIssueInput.ActorAdminID)

	var resp struct {
		Code int          `json:"code"`
		Data hosting.Card `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, 0, resp.Code)
	require.Equal(t, int64(12), resp.Data.CardID)
	require.True(t, resp.Data.IsCurrent)

	// Omitting evidence_ref is allowed; service auto-generates an audit reference.
	stub.lastIssueInput = nil
	noEvReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/hosting/cards", bytes.NewBufferString(`{"user_id":7,"effective_at":"2026-01-31T02:00:00+08:00","plan_code":"pro","set_current":true}`))
	noEvReq.Header.Set("Content-Type", "application/json")
	noEvRec := httptest.NewRecorder()
	r.ServeHTTP(noEvRec, noEvReq)
	require.Equal(t, http.StatusOK, noEvRec.Code, noEvRec.Body.String())
	require.NotNil(t, stub.lastIssueInput)
	require.Equal(t, "", stub.lastIssueInput.EvidenceRef)
	require.Equal(t, "pro", stub.lastIssueInput.PlanCode)

	// Invalid request body returns 400.
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/hosting/cards", bytes.NewBufferString(`{"user_id":7}`))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, badReq)
	require.Equal(t, http.StatusBadRequest, badRec.Code)
}

func TestHostingHandler_IssueCard_ForwardsModeAndPlaceholderName(t *testing.T) {
	eff := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	plan := "pro"
	boundID := int64(808)
	stub := &hostingHandlerAdminStub{
		stubAdminService: newStubAdminService(),
		issueCardResp: &hosting.Card{
			CardID:         20,
			UserID:         7,
			Ordinal:        2,
			PlanCode:       &plan,
			EffectiveAt:    eff,
			ExpiresAt:      &exp,
			EvidenceRef:    "manual:admin:42:test",
			BoundAccountID: &boundID,
		},
	}
	r := setupHostingHandlerRouter(stub)

	addReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/hosting/cards", bytes.NewBufferString(
		`{"user_id":7,"mode":"add_seat","placeholder_name":"alex.smith123@gmail.com","effective_at":"2026-02-01T00:00:00Z","plan_code":"pro"}`,
	))
	addReq.Header.Set("Content-Type", "application/json")
	addRec := httptest.NewRecorder()
	r.ServeHTTP(addRec, addReq)
	require.Equal(t, http.StatusOK, addRec.Code, addRec.Body.String())
	require.NotNil(t, stub.lastIssueInput)
	require.Equal(t, service.IssueHostingCardModeAddSeat, stub.lastIssueInput.Mode)
	require.Equal(t, "alex.smith123@gmail.com", stub.lastIssueInput.PlaceholderName)
	require.Nil(t, stub.lastIssueInput.BoundAccountID)

	stub.lastIssueInput = nil
	renewReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/hosting/cards", bytes.NewBufferString(
		`{"user_id":7,"mode":"renew","bound_account_id":808,"effective_at":"2026-02-01T00:00:00Z","plan_code":"pro","set_current":false}`,
	))
	renewReq.Header.Set("Content-Type", "application/json")
	renewRec := httptest.NewRecorder()
	r.ServeHTTP(renewRec, renewReq)
	require.Equal(t, http.StatusOK, renewRec.Code, renewRec.Body.String())
	require.NotNil(t, stub.lastIssueInput)
	require.Equal(t, service.IssueHostingCardModeRenew, stub.lastIssueInput.Mode)
	require.NotNil(t, stub.lastIssueInput.BoundAccountID)
	require.Equal(t, int64(808), *stub.lastIssueInput.BoundAccountID)
	require.Empty(t, stub.lastIssueInput.PlaceholderName)
}

func TestHostingHandler_ListCards(t *testing.T) {
	cap5 := 30.0
	stub := &hostingHandlerAdminStub{
		stubAdminService: newStubAdminService(),
		listCardsResp: []hosting.CardState{
			{
				Card:     hosting.Card{CardID: 12, UserID: 7, Ordinal: 1, IsCurrent: true},
				Active:   true,
				FiveHour: &hosting.WindowState{Kind: hosting.Window5h, CapacityUSD: &cap5, UsedUSD: 5, RemainingUSD: 25, Coverage: hosting.CoverageVerified},
			},
		},
	}
	r := setupHostingHandlerRouter(stub)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/hosting/cards?user_id=7", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int64(7), stub.listCardsUserID)

	var resp struct {
		Code int `json:"code"`
		Data struct {
			UserID        int64               `json:"user_id"`
			CurrentCardID *int64              `json:"current_card_id"`
			Cards         []hosting.CardState `json:"cards"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, int64(7), resp.Data.UserID)
	require.NotNil(t, resp.Data.CurrentCardID)
	require.Equal(t, int64(12), *resp.Data.CurrentCardID)
	require.Len(t, resp.Data.Cards, 1)
	require.Equal(t, 25.0, resp.Data.Cards[0].FiveHour.RemainingUSD)

	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/hosting/cards?user_id=abc", nil)
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, badReq)
	require.Equal(t, http.StatusBadRequest, badRec.Code)
}

func TestHostingHandler_Policies(t *testing.T) {
	now := time.Now().UTC()
	stub := &hostingHandlerAdminStub{
		stubAdminService: newStubAdminService(),
		policyResp: &hosting.PolicyVersion{
			PolicyID:      1,
			PlanCode:      "default",
			Capacity5hUSD: 30,
			Capacity7dUSD: 200,
			EffectiveAt:   now,
			PublishedAt:   now,
			PublishedBy:   "ops@example.com",
			EvidenceRef:   "policy:v1",
		},
		listPoliciesResp: []hosting.PolicyVersion{
			{PolicyID: 1, PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200, EvidenceRef: "policy:v1"},
		},
	}
	r := setupHostingHandlerRouter(stub)

	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/hosting/policies",
		bytes.NewBufferString(`{"plan_code":"default","capacity_5h_usd":30,"capacity_7d_usd":200,"evidence_ref":"policy:v1"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postRec := httptest.NewRecorder()
	r.ServeHTTP(postRec, postReq)
	require.Equal(t, http.StatusOK, postRec.Code, postRec.Body.String())
	require.NotNil(t, stub.lastPolicyInput)
	require.Equal(t, "ops@example.com", stub.lastPolicyInput.PublishedBy)
	require.Equal(t, int64(42), stub.lastPolicyInput.ActorAdminID)

	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/hosting/policies", nil)
	getRec := httptest.NewRecorder()
	r.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code, getRec.Body.String())

	var listResp struct {
		Code int                     `json:"code"`
		Data []hosting.PolicyVersion `json:"data"`
	}
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &listResp))
	require.Len(t, listResp.Data, 1)
	require.Equal(t, 30.0, listResp.Data[0].Capacity5hUSD)
}

func TestHostingHandler_ResolvePendingAttribution(t *testing.T) {
	now := time.Now().UTC()
	stub := &hostingHandlerAdminStub{
		stubAdminService: newStubAdminService(),
		resolveResp: &service.ResolveHostingAttributionResult{
			UsageLogID:  500,
			CardID:      12,
			Status:      string(hosting.AttrAssigned),
			UsageAt:     now,
			AssignedAt:  now,
			EvidenceRef: "audit:resolve:500",
		},
	}
	r := setupHostingHandlerRouter(stub)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/hosting/attributions/500/resolve",
		bytes.NewBufferString(`{"card_id":12,"evidence_ref":"audit:resolve:500"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, stub.lastResolveInput)
	require.Equal(t, int64(500), stub.lastResolveInput.UsageLogID)
	require.Equal(t, int64(12), stub.lastResolveInput.CardID)
	require.Equal(t, "audit:resolve:500", stub.lastResolveInput.EvidenceRef)
	require.Equal(t, int64(42), stub.lastResolveInput.ActorAdminID)

	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/hosting/attributions/bad/resolve",
		bytes.NewBufferString(`{"card_id":12,"evidence_ref":"audit:resolve"}`))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, badReq)
	require.Equal(t, http.StatusBadRequest, badRec.Code)
}

func TestHostingHandler_ConvertGroupToHosting(t *testing.T) {
	stub := &hostingHandlerAdminStub{
		stubAdminService: newStubAdminService(),
		convertResp: &service.ConvertGroupToHostingResult{
			Group: &service.Group{
				ID:               200,
				Name:             "sub-to-hosting",
				Platform:         service.PlatformAnthropic,
				Status:           service.StatusActive,
				IsExclusive:      true,
				PortalKeyHidden:  true,
				SubscriptionType: service.SubscriptionTypeHosting,
			},
			UserID:                7,
			SubscriptionPreserved: true,
		},
	}
	r := setupHostingHandlerRouter(stub)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups/200/convert-to-hosting",
		bytes.NewBufferString(`{"user_id":7}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int64(200), stub.lastConvertGID)
	require.NotNil(t, stub.lastConvertInput)
	require.Equal(t, int64(7), stub.lastConvertInput.UserID)
	require.Equal(t, int64(42), stub.lastConvertInput.ActorAdminID)

	var resp struct {
		Code int `json:"code"`
		Data struct {
			Group struct {
				ID               int64  `json:"id"`
				SubscriptionType string `json:"subscription_type"`
				IsExclusive      bool   `json:"is_exclusive"`
				PortalKeyHidden  bool   `json:"portal_key_hidden"`
			} `json:"group"`
			UserID                int64 `json:"user_id"`
			SubscriptionPreserved bool  `json:"subscription_preserved"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, 0, resp.Code)
	require.Equal(t, int64(200), resp.Data.Group.ID)
	require.Equal(t, service.SubscriptionTypeHosting, resp.Data.Group.SubscriptionType)
	require.True(t, resp.Data.Group.IsExclusive)
	require.True(t, resp.Data.Group.PortalKeyHidden)
	require.Equal(t, int64(7), resp.Data.UserID)
	require.True(t, resp.Data.SubscriptionPreserved)

	// Guard error propagates 409.
	stub.convertResp = nil
	stub.convertErr = service.ErrUserHostingGroupLimitExceeded
	conflictReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups/200/convert-to-hosting",
		bytes.NewBufferString(`{"user_id":7}`))
	conflictReq.Header.Set("Content-Type", "application/json")
	conflictRec := httptest.NewRecorder()
	r.ServeHTTP(conflictRec, conflictReq)
	require.Equal(t, http.StatusConflict, conflictRec.Code)
}

func TestHostingHandler_OverviewAndUserDetail(t *testing.T) {
	t.Run("overview_parses_pagination_and_search", func(t *testing.T) {
		stub := &hostingHandlerAdminStub{
			stubAdminService: newStubAdminService(),
			overviewResp: &service.HostingOverviewPage{
				Items:    []service.HostingOverviewItem{{UserID: 19, UserEmail: "alice@example.com"}},
				Total:    1,
				Page:     2,
				PageSize: 15,
			},
		}
		r := setupHostingHandlerRouter(stub)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/hosting/overview?page=2&page_size=15&search=alice&include_expired=true", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, 2, stub.lastOverviewPage)
		require.Equal(t, 15, stub.lastOverviewSize)
		require.Equal(t, "alice", stub.lastOverviewSearch)
		require.True(t, stub.lastOverviewIncludeExpired)
	})

	t.Run("detail_invalid_user_id_400", func(t *testing.T) {
		stub := &hostingHandlerAdminStub{stubAdminService: newStubAdminService()}
		r := setupHostingHandlerRouter(stub)

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/hosting/users/0/detail", nil))
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("detail_valid_user_id_200", func(t *testing.T) {
		stub := &hostingHandlerAdminStub{
			stubAdminService: newStubAdminService(),
			detailResp: &service.HostingUserDetail{
				UserID:    19,
				UserEmail: "alice@example.com",
			},
		}
		r := setupHostingHandlerRouter(stub)

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/hosting/users/19/detail", nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, int64(19), stub.lastDetailUserID)
	})
}

func TestHostingHandler_PreviewCalibration(t *testing.T) {
	recUSD := 32.0
	stub := &hostingHandlerAdminStub{
		stubAdminService: newStubAdminService(),
		calibResp: []hosting.CalibrationRecommendation{{
			PlanCode:          "pro",
			WindowKind:        hosting.Window5h,
			SampleCount:       4,
			SufficientSamples: true,
			RecommendedUSD:    &recUSD,
		}},
	}
	r := setupHostingHandlerRouter(stub)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/hosting/calibration/preview?lookback_days=21&min_samples=4", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, stub.lastCalibInput)
	require.Equal(t, 21, stub.lastCalibInput.LookbackDays)
	require.Equal(t, 4, stub.lastCalibInput.MinSamples)
	require.Nil(t, stub.lastPolicyInput, "preview must never publish policies")
}
