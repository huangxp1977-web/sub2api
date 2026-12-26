package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type portalKeyHiddenAdminServiceStub struct {
	service.AdminService
	lastCreateInput *service.CreateGroupInput
	lastUpdateID    int64
	lastUpdateInput *service.UpdateGroupInput
	returnGroup     *service.Group
}

func (s *portalKeyHiddenAdminServiceStub) CreateGroup(_ context.Context, input *service.CreateGroupInput) (*service.Group, error) {
	s.lastCreateInput = input
	if s.returnGroup != nil {
		return s.returnGroup, nil
	}
	return &service.Group{
		ID:              1,
		Name:            input.Name,
		Platform:        input.Platform,
		Status:          service.StatusActive,
		RateMultiplier:  input.RateMultiplier,
		PortalKeyHidden: input.PortalKeyHidden,
	}, nil
}

func (s *portalKeyHiddenAdminServiceStub) UpdateGroup(_ context.Context, id int64, input *service.UpdateGroupInput) (*service.Group, error) {
	s.lastUpdateID = id
	s.lastUpdateInput = input
	if s.returnGroup != nil {
		return s.returnGroup, nil
	}
	hidden := false
	if input.PortalKeyHidden != nil {
		hidden = *input.PortalKeyHidden
	}
	return &service.Group{
		ID:              id,
		Name:            input.Name,
		Platform:        service.PlatformAnthropic,
		Status:          service.StatusActive,
		RateMultiplier:  1.0,
		PortalKeyHidden: hidden,
	}, nil
}

type portalKeyHiddenAdminGroupRepoStub struct {
	service.AdminGroupRepository
	stored  *service.Group
	updated *service.Group
}

func (r *portalKeyHiddenAdminGroupRepoStub) GetByID(_ context.Context, id int64) (*service.Group, error) {
	cp := *r.stored
	cp.ID = id
	return &cp, nil
}

func (r *portalKeyHiddenAdminGroupRepoStub) Update(_ context.Context, g *service.Group) error {
	cp := *g
	r.updated = &cp
	r.stored = &cp
	return nil
}

func setupPortalKeyHiddenGroupRouter(svc service.AdminService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewGroupHandler(svc, nil, nil)
	r.POST("/admin/groups", h.Create)
	r.PUT("/admin/groups/:id", h.Update)
	return r
}

func TestGroupHandler_Create_PortalKeyHidden(t *testing.T) {
	t.Run("explicit true", func(t *testing.T) {
		svc := &portalKeyHiddenAdminServiceStub{}
		router := setupPortalKeyHiddenGroupRouter(svc)

		body := `{"name":"t3-g","platform":"anthropic","rate_multiplier":1,"portal_key_hidden":true}`
		req := httptest.NewRequest(http.MethodPost, "/admin/groups", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.NotNil(t, svc.lastCreateInput)
		require.True(t, svc.lastCreateInput.PortalKeyHidden)

		var resp struct {
			Code int `json:"code"`
			Data struct {
				PortalKeyHidden bool `json:"portal_key_hidden"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.True(t, resp.Data.PortalKeyHidden)
	})

	t.Run("omitted defaults to false", func(t *testing.T) {
		svc := &portalKeyHiddenAdminServiceStub{}
		router := setupPortalKeyHiddenGroupRouter(svc)

		body := `{"name":"std-g","platform":"anthropic","rate_multiplier":1}`
		req := httptest.NewRequest(http.MethodPost, "/admin/groups", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.NotNil(t, svc.lastCreateInput)
		require.False(t, svc.lastCreateInput.PortalKeyHidden)

		var resp struct {
			Code int `json:"code"`
			Data struct {
				PortalKeyHidden bool `json:"portal_key_hidden"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.False(t, resp.Data.PortalKeyHidden)
	})
}

func TestGroupHandler_Update_PortalKeyHiddenPreservedWhenOmitted(t *testing.T) {
	t.Run("omitted passes nil pointer", func(t *testing.T) {
		svc := &portalKeyHiddenAdminServiceStub{
			returnGroup: &service.Group{
				ID:              10,
				Name:            "renamed",
				Platform:        service.PlatformAnthropic,
				Status:          service.StatusActive,
				RateMultiplier:  1.0,
				PortalKeyHidden: true,
			},
		}
		router := setupPortalKeyHiddenGroupRouter(svc)

		body := `{"name":"renamed"}`
		req := httptest.NewRequest(http.MethodPut, "/admin/groups/10", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, int64(10), svc.lastUpdateID)
		require.NotNil(t, svc.lastUpdateInput)
		require.Nil(t, svc.lastUpdateInput.PortalKeyHidden)
	})

	t.Run("explicit true sets pointer and returns true", func(t *testing.T) {
		svc := &portalKeyHiddenAdminServiceStub{}
		router := setupPortalKeyHiddenGroupRouter(svc)

		body := `{"portal_key_hidden":true}`
		req := httptest.NewRequest(http.MethodPut, "/admin/groups/10", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, int64(10), svc.lastUpdateID)
		require.NotNil(t, svc.lastUpdateInput)
		require.NotNil(t, svc.lastUpdateInput.PortalKeyHidden)
		require.True(t, *svc.lastUpdateInput.PortalKeyHidden)

		var resp struct {
			Code int `json:"code"`
			Data struct {
				PortalKeyHidden bool `json:"portal_key_hidden"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.True(t, resp.Data.PortalKeyHidden)
	})
}

func TestGroupHandler_Update_ServicePreservesPortalKeyHidden(t *testing.T) {
	repo := &portalKeyHiddenAdminGroupRepoStub{
		stored: &service.Group{
			ID:               10,
			Name:             "t3-group",
			Platform:         service.PlatformAnthropic,
			Status:           service.StatusActive,
			SubscriptionType: service.SubscriptionTypeStandard,
			RateMultiplier:   1.0,
			PortalKeyHidden:  true,
		},
	}
	adminSvc := service.NewAdminService(
		nil, nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)

	// 1. Omitted PortalKeyHidden preserves stored true.
	updated, err := adminSvc.UpdateGroup(context.Background(), 10, &service.UpdateGroupInput{
		Name: "t3-group-renamed",
	})
	require.NoError(t, err)
	require.True(t, updated.PortalKeyHidden)
	require.NotNil(t, repo.updated)
	require.True(t, repo.updated.PortalKeyHidden)

	// 2. Explicit false pointer turns it off.
	falseVal := false
	updated, err = adminSvc.UpdateGroup(context.Background(), 10, &service.UpdateGroupInput{
		PortalKeyHidden: &falseVal,
	})
	require.NoError(t, err)
	require.False(t, updated.PortalKeyHidden)
	require.False(t, repo.updated.PortalKeyHidden)
}
