package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type spyCreateUserAPIKeyService struct {
	*stubAdminService
	called    bool
	gotUserID int64
	gotInput  service.AdminCreateUserAPIKeyInput
	result    *service.APIKey
	err       error
}

func (s *spyCreateUserAPIKeyService) AdminCreateUserAPIKey(_ context.Context, userID int64, input service.AdminCreateUserAPIKeyInput) (*service.APIKey, error) {
	s.called = true
	s.gotUserID = userID
	s.gotInput = input
	if s.err != nil {
		return nil, s.err
	}
	return s.result, nil
}

func setupCreateUserAPIKeyRouter(adminSvc service.AdminService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	h := NewUserHandler(adminSvc, nil, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/users/:id/api-keys", h.CreateUserAPIKey)
	return router
}

func TestUserHandler_CreateUserAPIKey_Success(t *testing.T) {
	gid := int64(7)
	svc := &spyCreateUserAPIKeyService{
		stubAdminService: newStubAdminService(),
		result: &service.APIKey{
			ID:          101,
			UserID:      42,
			Key:         "sk-0123456789abcdef0123456789abcdef",
			Name:        "t3-ccr-claude-20261224",
			GroupID:     &gid,
			Status:      service.StatusActive,
			IPWhitelist: []string{"108.174.192.208"},
			Group: &service.Group{
				ID:               7,
				Name:             "t3-claude",
				SubscriptionType: service.SubscriptionTypeSubscription,
				PortalKeyHidden:  true,
			},
		},
	}
	router := setupCreateUserAPIKeyRouter(svc)

	body := `{"name":"t3-ccr-claude-20261224","group_id":7,"ip_whitelist":["108.174.192.208"]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/42/api-keys", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.True(t, svc.called)
	require.Equal(t, int64(42), svc.gotUserID)
	require.Equal(t, "t3-ccr-claude-20261224", svc.gotInput.Name)
	require.NotNil(t, svc.gotInput.GroupID)
	require.Equal(t, int64(7), *svc.gotInput.GroupID)
	require.Equal(t, []string{"108.174.192.208"}, svc.gotInput.IPWhitelist)

	var resp struct {
		Code int `json:"code"`
		Data struct {
			ID          int64    `json:"id"`
			Key         string   `json:"key"`
			Name        string   `json:"name"`
			IPWhitelist []string `json:"ip_whitelist"`
			Group       *struct {
				ID              int64 `json:"id"`
				PortalKeyHidden bool  `json:"portal_key_hidden"`
			} `json:"group"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, 0, resp.Code)
	require.Equal(t, "sk-0123456789abcdef0123456789abcdef", resp.Data.Key)
	require.True(t, strings.HasPrefix(resp.Data.Key, "sk-"))
	require.Equal(t, []string{"108.174.192.208"}, resp.Data.IPWhitelist)
	require.NotNil(t, resp.Data.Group)
	require.True(t, resp.Data.Group.PortalKeyHidden)
}

func TestUserHandler_CreateUserAPIKey_InvalidUserIDOrBody(t *testing.T) {
	tests := []struct {
		name string
		path string
		body string
	}{
		{
			name: "non-numeric user id",
			path: "/api/v1/admin/users/abc/api-keys",
			body: `{"name":"k1"}`,
		},
		{
			name: "zero user id",
			path: "/api/v1/admin/users/0/api-keys",
			body: `{"name":"k1"}`,
		},
		{
			name: "missing name",
			path: "/api/v1/admin/users/42/api-keys",
			body: `{"group_id":7}`,
		},
		{
			name: "whitespace name",
			path: "/api/v1/admin/users/42/api-keys",
			body: `{"name":"   "}`,
		},
		{
			name: "invalid ip_whitelist",
			path: "/api/v1/admin/users/42/api-keys",
			body: `{"name":"k1","ip_whitelist":["bad-ip"]}`,
		},
		{
			name: "negative quota",
			path: "/api/v1/admin/users/42/api-keys",
			body: `{"name":"k1","quota":-10}`,
		},
		{
			name: "non-positive expires_in_days",
			path: "/api/v1/admin/users/42/api-keys",
			body: `{"name":"k1","expires_in_days":0}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := &spyCreateUserAPIKeyService{stubAdminService: newStubAdminService()}
			router := setupCreateUserAPIKeyRouter(svc)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.False(t, svc.called, "service must not be called for invalid request")
		})
	}
}
