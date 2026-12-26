//go:build unit

package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type claudeAdminRepo struct {
	service.SettingRepository
	raw    string
	writes int
}

func (r *claudeAdminRepo) GetValue(_ context.Context, key string) (string, error) {
	if key == "admin_compliance_acknowledgement:2" {
		return `{"version":"` + service.AdminComplianceVersion + `"}`, nil
	}
	if key != "claude_supply_account:79" || r.raw == "" {
		return "", service.ErrSettingNotFound
	}
	return r.raw, nil
}
func (r *claudeAdminRepo) CreateClaudeSupply(_ context.Context, _ *service.Account, key, next string) (bool, error) {
	if key != "claude_supply_account:79" || r.raw != "" {
		return false, nil
	}
	r.raw = next
	r.writes++
	return true, nil
}
func (r *claudeAdminRepo) CompareAndSetClaudeSupply(_ context.Context, _ *service.Account, key, want, got string) (bool, error) {
	if key != "claude_supply_account:79" || want != r.raw {
		return false, nil
	}
	r.raw = got
	r.writes++
	return true, nil
}

type claudeAdminAudit struct {
	service.AuditLogRepository
	logs []*service.AuditLog
}

func (r *claudeAdminAudit) BatchInsert(_ context.Context, logs []*service.AuditLog) (int64, error) {
	r.logs = append(r.logs, logs...)
	return int64(len(logs)), nil
}

type claudeAdminAccounts struct{ service.AdminService }

func (*claudeAdminAccounts) GetAccount(_ context.Context, id int64) (*service.Account, error) {
	return &service.Account{ID: id, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(2, 0), Credentials: map[string]any{"api_key": "fixture-not-for-response"}}, nil
}

func TestClaudeSupplyRebindRegisteredRoute(t *testing.T) {
	now := time.Now().UTC()
	r := &claudeAdminRepo{raw: fmt.Sprintf(`{"account_id":79,"revision":3,"state":"enabled","platform":"anthropic","auth_type":"apikey","order":1,"binding":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","approved_by":2,"authorization_ref":"offline fixture","changed_at":%q}`, now.Format(time.RFC3339Nano))}
	cfg := &config.Config{}
	cfg.JWT.Secret = "fixture only"
	s := service.NewSettingService(r, cfg)
	ah := adminhandler.NewAccountHandler(&claudeAdminAccounts{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	auditRepo := &claudeAdminAudit{}
	audit := service.NewAuditLogService(auditRepo, nil)
	audit.Start()
	t.Cleanup(audit.Stop)
	router := gin.New()
	auth := middleware.AdminAuthMiddleware(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})
		c.Set(string(middleware.ContextKeyUserRole), c.GetHeader("Fixture-Role"))
		c.Set("auth_method", c.GetHeader("Fixture-Method"))
		c.Next()
	})
	step := middleware.StepUpAuthMiddleware(func(c *gin.Context) {
		if c.GetHeader("Fixture-Stepup") == "no" {
			c.AbortWithStatus(403)
			return
		}
		c.Next()
	})
	RegisterAdminRoutes(router.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Account: ah}}, auth, middleware.NewAuditLogMiddleware(audit), step, s, nil)
	req := func(method, suffix, role, auth, step, body string) *httptest.ResponseRecorder {
		q := httptest.NewRequest(method, "/api/v1/admin/accounts/79/claude-supply"+suffix, strings.NewReader(body))
		q.Header.Set("Fixture-Role", role)
		q.Header.Set("Fixture-Method", auth)
		q.Header.Set("Fixture-Stepup", step)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, q)
		return w
	}
	require.Equal(t, 403, req("POST", "/rebind", "user", "jwt", "yes", `{"revision":3}`).Code)
	require.Equal(t, 403, req("POST", "/rebind", "admin", "admin_api_key", "yes", `{"revision":3}`).Code)
	require.Equal(t, 403, req("POST", "/rebind", "admin", "jwt", "no", `{"revision":3}`).Code)
	a, _ := (&claudeAdminAccounts{}).GetAccount(context.Background(), 79)
	st, err := s.ClaudeSupplyStatus(context.Background(), a)
	require.NoError(t, err)
	valid := func(rev int) string {
		return fmt.Sprintf(`{"revision":%d,"review_version":%q,"confirm_shared_supply":true}`, rev, st.ReviewVersion)
	}
	require.Equal(t, 400, req("POST", "/rebind", "admin", "jwt", "yes", `{"revision":3,"binding":"malicious"}`).Code)
	require.Equal(t, 409, req("POST", "/rebind", "admin", "jwt", "yes", valid(2)).Code)
	require.Zero(t, r.writes)
	for i, w := range []*httptest.ResponseRecorder{req("GET", "", "admin", "jwt", "yes", ""), req("POST", "/rebind", "admin", "jwt", "yes", valid(3)), req("GET", "", "admin", "jwt", "yes", "")} {
		require.Equal(t, 200, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), "fixture-not-for-response")
		require.NotContains(t, w.Body.String(), "stale-binding")
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
		require.Len(t, envelope.Data, 5)
		require.Equal(t, i > 0, envelope.Data["binding_current"])
	}
	require.Equal(t, 1, r.writes)
	require.Equal(t, 409, req("POST", "/rebind", "admin", "jwt", "yes", valid(3)).Code)

	t.Run("state_is_admin_stepup_protected_and_revisioned", func(t *testing.T) {
		disable := `{"revision":4,"enabled":false}`
		require.Equal(t, 403, req("PATCH", "", "user", "jwt", "yes", disable).Code)
		require.Equal(t, 403, req("PATCH", "", "admin", "admin_api_key", "yes", disable).Code)
		require.Equal(t, 403, req("PATCH", "", "admin", "jwt", "no", disable).Code)
		require.Equal(t, 400, req("PATCH", "", "admin", "jwt", "yes", `{"revision":4}`).Code)
		require.Equal(t, 409, req("PATCH", "", "admin", "jwt", "yes", `{"revision":3,"enabled":false}`).Code)
		w := req("PATCH", "", "admin", "jwt", "yes", disable)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"state":"disabled"`)
		require.Contains(t, w.Body.String(), `"revision":5`)
		require.Equal(t, 409, req("PATCH", "", "admin", "jwt", "yes", disable).Code)
		require.Equal(t, 2, r.writes)
		enable := func(rev int) string {
			return fmt.Sprintf(`{"revision":%d,"enabled":true,"review_version":%q,"confirm_shared_supply":true}`, rev, st.ReviewVersion)
		}
		r.raw = ""
		w = req("GET", "", "admin", "jwt", "yes", "")
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"state":"absent"`)
		w = req("PATCH", "", "admin", "jwt", "yes", enable(0))
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"state":"enabled"`)
		require.Contains(t, w.Body.String(), `"revision":1`)
		require.NotContains(t, r.raw, `"expires_at"`)
		require.NotContains(t, r.raw, `"purpose"`)
		require.Equal(t, 409, req("PATCH", "", "admin", "jwt", "yes", enable(0)).Code)
		require.Equal(t, 3, r.writes)
		for _, raw := range []string{
			strings.Replace(r.raw, `"state":"enabled"`, `"state":"revoked"`, 1),
			strings.TrimSuffix(r.raw, "}") + `,"expires_at":"2020-01-01T00:00:00Z"}`,
		} {
			r.raw = raw
			require.Equal(t, 409, req("PATCH", "", "admin", "jwt", "yes", enable(1)).Code)
			require.Equal(t, raw, r.raw)
		}
		r.raw = `{"account_id":79}`
		require.Equal(t, 503, req("PATCH", "", "admin", "jwt", "yes", enable(1)).Code)
		require.Equal(t, 3, r.writes)
	})
	audit.Stop()
	seen := map[bool]bool{}
	for _, log := range auditRepo.logs {
		if log.Action != "admin.accounts.claude_supply.set_enabled" || log.StatusCode != 200 {
			continue
		}
		value, ok := log.Extra["enabled"].(bool)
		require.True(t, ok, "successful enable and disable must be distinguishable in persisted audit")
		seen[value] = true
		require.Equal(t, "<credential-bearing body omitted>", log.RequestBody)
	}
	require.Len(t, seen, 2)
}
