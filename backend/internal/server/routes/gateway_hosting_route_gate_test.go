package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func hostingTestGroup(allowlistEnabled bool, models ...string) *service.Group {
	return &service.Group{
		ID:               99,
		Name:             "hosting-group",
		Platform:         service.PlatformAnthropic,
		Status:           service.StatusActive,
		IsExclusive:      true,
		SubscriptionType: service.SubscriptionTypeHosting,
		ModelAllowlist: service.GroupModelAllowlist{
			Enabled: allowlistEnabled,
			Models:  models,
		},
	}
}

func TestHostingRouteGate_RejectsChatCompletionsResponsesAndSystemOne(t *testing.T) {
	router := newGatewayRoutesTestRouterWithGroup(hostingTestGroup(true, "claude-*"))

	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`},
		{http.MethodPost, "/v1/responses", `{"model":"claude-sonnet-4-5","input":"hi"}`},
		{http.MethodPost, "/v1/responses/compact", `{"model":"claude-sonnet-4-5","input":"hi"}`},
		{http.MethodGet, "/v1/responses", ``},
		{http.MethodPost, "/v1/systemone", `{"model":"claude-sonnet-4-5","messages":[]}`},
		{http.MethodPost, "/chat/completions", `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`},
		{http.MethodPost, "/responses", `{"model":"claude-sonnet-4-5","input":"hi"}`},
		{http.MethodPost, "/responses/compact", `{"model":"claude-sonnet-4-5","input":"hi"}`},
		{http.MethodGet, "/responses", ``},
		{http.MethodPost, "/backend-api/codex/responses", `{"model":"claude-sonnet-4-5","input":"hi"}`},
		{http.MethodPost, "/v1/embeddings", `{"model":"claude-sonnet-4-5","input":"hi"}`},
		{http.MethodPost, "/v1/images/generations", `{"model":"claude-sonnet-4-5"}`},
		{http.MethodPost, "/antigravity/v1/messages", `{"model":"claude-sonnet-4-5","messages":[]}`},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusBadRequest, rec.Code, "body=%s", rec.Body.String())
			body := rec.Body.String()
			require.Contains(t, body, "invalid_request_error")
			lower := strings.ToLower(body)
			require.NotContains(t, lower, "hosting")
			require.NotContains(t, lower, "card")
			require.NotContains(t, lower, "fallback")
			require.NotContains(t, lower, "backup")
		})
	}
}

func TestHostingRouteGate_AllowsMessagesAndCountTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		gid := int64(99)
		c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{
			GroupID: &gid,
			Group:   hostingTestGroup(false),
		})
		c.Next()
	})
	r.Use(hostingEndpointGuard())

	var hit string
	okHandler := func(c *gin.Context) {
		hit = c.Request.Method + " " + c.FullPath()
		c.Status(http.StatusOK)
	}
	r.POST("/v1/messages", okHandler)
	r.POST("/v1/messages/count_tokens", okHandler)
	r.GET("/v1/models", okHandler)
	r.GET("/v1/models/:model", okHandler)
	r.GET("/v1/usage", okHandler)
	r.GET("/v1/sub2api/billing", okHandler)
	r.GET("/v1/t3/usage-limits", okHandler)
	r.POST("/v1/t3/usage-limits", okHandler)

	allowed := []struct {
		method  string
		path    string
		wantHit string
	}{
		{http.MethodPost, "/v1/messages", "POST /v1/messages"},
		{http.MethodPost, "/v1/messages/count_tokens", "POST /v1/messages/count_tokens"},
		{http.MethodGet, "/v1/models", "GET /v1/models"},
		{http.MethodGet, "/v1/models/claude-sonnet-4-5", "GET /v1/models/:model"},
		{http.MethodGet, "/v1/usage", "GET /v1/usage"},
		{http.MethodGet, "/v1/sub2api/billing", "GET /v1/sub2api/billing"},
		{http.MethodGet, "/v1/t3/usage-limits", "GET /v1/t3/usage-limits"},
	}

	for _, tc := range allowed {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			hit = ""
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, tc.wantHit, hit)
		})
	}

	t.Run("POST /v1/t3/usage-limits rejected by hostingEndpointGuard", func(t *testing.T) {
		hit = ""
		req := httptest.NewRequest(http.MethodPost, "/v1/t3/usage-limits", strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "invalid_request_error")
		require.Empty(t, hit)
	})
}

func TestHostingRouteGate_StandardAndSubscriptionUnaffected(t *testing.T) {
	for _, subType := range []string{service.SubscriptionTypeStandard, service.SubscriptionTypeSubscription} {
		t.Run(subType, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.Use(func(c *gin.Context) {
				gid := int64(1)
				c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{
					GroupID: &gid,
					Group: &service.Group{
						ID:               gid,
						Platform:         service.PlatformAnthropic,
						Status:           service.StatusActive,
						SubscriptionType: subType,
					},
				})
				c.Next()
			})
			r.Use(hostingEndpointGuard())
			r.POST("/v1/chat/completions", func(c *gin.Context) { c.Status(http.StatusOK) })
			r.POST("/v1/responses", func(c *gin.Context) { c.Status(http.StatusOK) })
			r.POST("/v1/systemone", func(c *gin.Context) { c.Status(http.StatusOK) })

			for _, path := range []string{"/v1/chat/completions", "/v1/responses", "/v1/systemone"} {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, path, nil)
				r.ServeHTTP(rec, req)
				require.Equal(t, http.StatusOK, rec.Code, "path=%s body=%s", path, rec.Body.String())
			}
		})
	}
}
