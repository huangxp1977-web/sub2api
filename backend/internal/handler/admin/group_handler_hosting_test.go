package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type hostingAdminGroupRepoStub struct {
	service.AdminGroupRepository
	groups  map[int64]*service.Group
	created *service.Group
	updated *service.Group
	nextID  int64
}

func newHostingAdminGroupRepoStub(initial ...*service.Group) *hostingAdminGroupRepoStub {
	repo := &hostingAdminGroupRepoStub{
		groups: make(map[int64]*service.Group, len(initial)),
		nextID: 100,
	}
	for _, g := range initial {
		cp := *g
		repo.groups[g.ID] = &cp
	}
	return repo
}

func (r *hostingAdminGroupRepoStub) Create(_ context.Context, g *service.Group) error {
	r.nextID++
	g.ID = r.nextID
	cp := *g
	r.created = &cp
	r.groups[g.ID] = &cp
	return nil
}

func (r *hostingAdminGroupRepoStub) GetByID(_ context.Context, id int64) (*service.Group, error) {
	g, ok := r.groups[id]
	if !ok {
		return nil, service.ErrGroupNotFound
	}
	cp := *g
	return &cp, nil
}

func (r *hostingAdminGroupRepoStub) GetByIDLite(ctx context.Context, id int64) (*service.Group, error) {
	return r.GetByID(ctx, id)
}

func (r *hostingAdminGroupRepoStub) Update(_ context.Context, g *service.Group) error {
	cp := *g
	r.updated = &cp
	r.groups[g.ID] = &cp
	return nil
}

func setupHostingGroupRouter(repo service.AdminGroupRepository) *gin.Engine {
	gin.SetMode(gin.TestMode)
	svc := service.NewAdminService(
		nil, nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	r := gin.New()
	h := NewGroupHandler(svc, nil, nil)
	r.POST("/admin/groups", h.Create)
	r.PUT("/admin/groups/:id", h.Update)
	return r
}

func TestGroupHandler_Create_HostingGroup_ValidAnthropic(t *testing.T) {
	t.Run("forces exclusive and clears limits while preserving portal_key_hidden", func(t *testing.T) {
		repo := newHostingAdminGroupRepoStub()
		router := setupHostingGroupRouter(repo)

		body := `{"name":"h1","platform":"anthropic","rate_multiplier":1,"subscription_type":"hosting","portal_key_hidden":true,"is_exclusive":false,"daily_limit_usd":10,"weekly_limit_usd":20,"monthly_limit_usd":30}`
		req := httptest.NewRequest(http.MethodPost, "/admin/groups", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotNil(t, repo.created)
		require.Equal(t, service.SubscriptionTypeHosting, repo.created.SubscriptionType)
		require.Equal(t, service.PlatformAnthropic, repo.created.Platform)
		require.True(t, repo.created.IsExclusive)
		require.True(t, repo.created.PortalKeyHidden)
		require.Nil(t, repo.created.DailyLimitUSD)
		require.Nil(t, repo.created.WeeklyLimitUSD)
		require.Nil(t, repo.created.MonthlyLimitUSD)

		var resp struct {
			Code int `json:"code"`
			Data struct {
				SubscriptionType string   `json:"subscription_type"`
				IsExclusive      bool     `json:"is_exclusive"`
				PortalKeyHidden  bool     `json:"portal_key_hidden"`
				DailyLimitUSD    *float64 `json:"daily_limit_usd"`
				WeeklyLimitUSD   *float64 `json:"weekly_limit_usd"`
				MonthlyLimitUSD  *float64 `json:"monthly_limit_usd"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.Equal(t, service.SubscriptionTypeHosting, resp.Data.SubscriptionType)
		require.True(t, resp.Data.IsExclusive)
		require.True(t, resp.Data.PortalKeyHidden)
		require.Nil(t, resp.Data.DailyLimitUSD)
		require.Nil(t, resp.Data.WeeklyLimitUSD)
		require.Nil(t, resp.Data.MonthlyLimitUSD)
	})

	t.Run("omitted platform defaults to anthropic and forces exclusive", func(t *testing.T) {
		repo := newHostingAdminGroupRepoStub()
		router := setupHostingGroupRouter(repo)

		body := `{"name":"h-default","rate_multiplier":1,"subscription_type":"hosting","portal_key_hidden":true}`
		req := httptest.NewRequest(http.MethodPost, "/admin/groups", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotNil(t, repo.created)
		require.Equal(t, service.PlatformAnthropic, repo.created.Platform)
		require.Equal(t, service.SubscriptionTypeHosting, repo.created.SubscriptionType)
		require.True(t, repo.created.IsExclusive)
		require.True(t, repo.created.PortalKeyHidden)
		require.Nil(t, repo.created.DailyLimitUSD)
		require.Nil(t, repo.created.WeeklyLimitUSD)
		require.Nil(t, repo.created.MonthlyLimitUSD)
	})
}

func TestGroupHandler_Create_HostingGroup_RejectsNonAnthropicPlatform(t *testing.T) {
	repo := newHostingAdminGroupRepoStub()
	router := setupHostingGroupRouter(repo)

	body := `{"name":"h-openai","platform":"openai","rate_multiplier":1,"subscription_type":"hosting"}`
	req := httptest.NewRequest(http.MethodPost, "/admin/groups", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Nil(t, repo.created)
}

func TestGroupHandler_Update_HostingGroup_ClearsSubscriptionLimits(t *testing.T) {
	daily := 50.0
	weekly := 100.0
	monthly := 300.0
	repo := newHostingAdminGroupRepoStub(&service.Group{
		ID:               10,
		Name:             "h1",
		Platform:         service.PlatformAnthropic,
		Status:           service.StatusActive,
		RateMultiplier:   1.0,
		IsExclusive:      false,
		SubscriptionType: service.SubscriptionTypeHosting,
		DailyLimitUSD:    &daily,
		WeeklyLimitUSD:   &weekly,
		MonthlyLimitUSD:  &monthly,
	})
	router := setupHostingGroupRouter(repo)

	t.Run("clears limits and forces exclusive", func(t *testing.T) {
		body := `{"weekly_limit_usd":200,"is_exclusive":false}`
		req := httptest.NewRequest(http.MethodPut, "/admin/groups/10", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotNil(t, repo.updated)
		require.True(t, repo.updated.IsExclusive)
		require.Nil(t, repo.updated.DailyLimitUSD)
		require.Nil(t, repo.updated.WeeklyLimitUSD)
		require.Nil(t, repo.updated.MonthlyLimitUSD)
	})

	t.Run("rejects changing platform away from anthropic", func(t *testing.T) {
		repo.updated = nil
		body := `{"platform":"openai"}`
		req := httptest.NewRequest(http.MethodPut, "/admin/groups/10", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Nil(t, repo.updated)
	})
}

func TestGroupHandler_HostingGroup_RejectsFallbackUsage(t *testing.T) {
	hostingGroup := &service.Group{
		ID:               20,
		Name:             "h-target",
		Platform:         service.PlatformAnthropic,
		Status:           service.StatusActive,
		RateMultiplier:   1.0,
		IsExclusive:      true,
		SubscriptionType: service.SubscriptionTypeHosting,
	}
	standardGroup := &service.Group{
		ID:               21,
		Name:             "std-src",
		Platform:         service.PlatformAnthropic,
		Status:           service.StatusActive,
		RateMultiplier:   1.0,
		SubscriptionType: service.SubscriptionTypeStandard,
	}

	t.Run("create rejects hosting group as fallback_group_id", func(t *testing.T) {
		repo := newHostingAdminGroupRepoStub(hostingGroup)
		router := setupHostingGroupRouter(repo)

		body := `{"name":"std-1","platform":"anthropic","rate_multiplier":1,"fallback_group_id":20}`
		req := httptest.NewRequest(http.MethodPost, "/admin/groups", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Nil(t, repo.created)
	})

	t.Run("update rejects hosting group as fallback_group_id", func(t *testing.T) {
		repo := newHostingAdminGroupRepoStub(hostingGroup, standardGroup)
		router := setupHostingGroupRouter(repo)

		body := `{"fallback_group_id":20}`
		req := httptest.NewRequest(http.MethodPut, "/admin/groups/21", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Nil(t, repo.updated)
	})

	t.Run("create rejects hosting group as invalid request fallback target", func(t *testing.T) {
		repo := newHostingAdminGroupRepoStub(hostingGroup)
		router := setupHostingGroupRouter(repo)

		body := `{"name":"std-2","platform":"anthropic","rate_multiplier":1,"fallback_group_id_on_invalid_request":20}`
		req := httptest.NewRequest(http.MethodPost, "/admin/groups", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Nil(t, repo.created)
	})

	t.Run("create rejects invalid request fallback on hosting group", func(t *testing.T) {
		repo := newHostingAdminGroupRepoStub(standardGroup)
		router := setupHostingGroupRouter(repo)

		body := `{"name":"h-2","platform":"anthropic","rate_multiplier":1,"subscription_type":"hosting","fallback_group_id_on_invalid_request":21}`
		req := httptest.NewRequest(http.MethodPost, "/admin/groups", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Nil(t, repo.created)
	})
}

func TestGroup_IsHostingType_And_BillingTypeHosting(t *testing.T) {
	require.Equal(t, "hosting", domain.SubscriptionTypeHosting)
	require.Equal(t, domain.SubscriptionTypeHosting, service.SubscriptionTypeHosting)
	require.Equal(t, int8(2), service.BillingTypeHosting)

	hostingGroup := &service.Group{SubscriptionType: service.SubscriptionTypeHosting}
	require.True(t, hostingGroup.IsHostingType())
	require.False(t, hostingGroup.IsSubscriptionType())

	require.False(t, (&service.Group{SubscriptionType: service.SubscriptionTypeSubscription}).IsHostingType())
	require.False(t, (&service.Group{SubscriptionType: service.SubscriptionTypeStandard}).IsHostingType())
	require.False(t, (*service.Group)(nil).IsHostingType())
}
