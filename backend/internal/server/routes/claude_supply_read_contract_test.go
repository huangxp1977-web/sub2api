//go:build unit

package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type supplyReadAccounts struct{ service.AdminService }

func (*supplyReadAccounts) GetAccount(_ context.Context, id int64) (*service.Account, error) {
	return &service.Account{ID: id, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
		CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(2, 0), Credentials: map[string]any{"api_key": "synthetic-not-for-response"}}, nil
}

type supplyReadSettings struct {
	service.SettingRepository
	admissionReads int
}

func (r *supplyReadSettings) GetValue(_ context.Context, key string) (string, error) {
	if key == "admin_compliance_acknowledgement:3" {
		return `{"version":"` + service.AdminComplianceVersion + `"}`, nil
	}
	if key != "claude_supply_account:4242" {
		return "", service.ErrSettingNotFound
	}
	r.admissionReads++
	return `{"account_id":4242,"revision":3,"state":"enabled","platform":"anthropic","auth_type":"apikey","order":1,"binding":"fixture-binding-must-not-leak","approved_by":2,"authorization_ref":"fixture","changed_at":"2026-12-12T12:00:00Z"}`, nil
}

func TestClaudeSupplyPublishedReadContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, method, suffix, role, auth string
		status                           int
	}{
		{"authorized", http.MethodGet, "/4242/claude-supply", "admin", "jwt", 200},
		{"ordinary_user", http.MethodGet, "/4242/claude-supply", "user", "jwt", 403},
		{"admin_key", http.MethodGet, "/4242/claude-supply", "admin", "admin_api_key", 403},
		{"invalid_id", http.MethodGet, "/0/claude-supply", "admin", "jwt", 400},
		{"toggle_requires_body", http.MethodPatch, "/4242/claude-supply", "admin", "jwt", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.JWT.Secret = "synthetic status fixture"
			repo := &supplyReadSettings{}
			s := service.NewSettingService(repo, cfg)
			account := adminhandler.NewAccountHandler(&supplyReadAccounts{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			router := gin.New()
			RegisterAdminRoutes(router.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Account: account}},
				func(c *gin.Context) {
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 3})
					c.Set(string(middleware.ContextKeyUserRole), tc.role)
					c.Set("auth_method", tc.auth)
					c.Next()
				}, func(c *gin.Context) { c.Next() }, func(c *gin.Context) { c.Next() }, s, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(tc.method, "/api/v1/admin/accounts"+tc.suffix, nil))
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.status != 200 {
				require.Zero(t, repo.admissionReads)
				return
			}
			require.Equal(t, 1, repo.admissionReads)
			body := w.Body.String()
			require.EqualValues(t, 4242, gjson.Get(body, "data.account_id").Int())
			require.EqualValues(t, 3, gjson.Get(body, "data.revision").Int())
			require.Equal(t, "enabled", gjson.Get(body, "data.state").Str)
			require.Equal(t, gjson.False, gjson.Get(body, "data.binding_current").Type)
			require.Len(t, gjson.Get(body, "data.review_version").Str, 64)
			require.NotContains(t, body, "fixture-binding-must-not-leak")
			require.NotContains(t, body, "synthetic-not-for-response")
		})
	}
}
