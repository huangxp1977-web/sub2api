//go:build unit

package routes

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type openAIAnthropicRouteAccounts struct {
	firstReleaseAccounts
	bridge       service.Account
	staleBinding bool
}

func (r *openAIAnthropicRouteAccounts) ListSchedulableByGroupIDAndPlatforms(_ context.Context, _ int64, platforms []string) ([]service.Account, error) {
	var out []service.Account
	for _, platform := range platforms {
		if platform == service.PlatformAnthropic {
			out = append(out, r.account)
		}
		if platform == service.PlatformOpenAI {
			out = append(out, r.bridge)
		}
	}
	return out, nil
}

func (r *openAIAnthropicRouteAccounts) ListSchedulableByGroupIDAndPlatform(ctx context.Context, id int64, platform string) ([]service.Account, error) {
	return r.ListSchedulableByGroupIDAndPlatforms(ctx, id, []string{platform})
}

func (r *openAIAnthropicRouteAccounts) GetByID(_ context.Context, id int64) (*service.Account, error) {
	if id == r.bridge.ID {
		if r.staleBinding {
			unbound := r.bridge
			unbound.AccountGroups = nil
			return &unbound, nil
		}
		return &r.bridge, nil
	}
	return &r.account, nil
}

type openAIAnthropicRoutePort struct {
	*firstReleasePort
	bridged       int
	oauth         bool
	expectedModel string
	reject        bool
}

func (p *openAIAnthropicRoutePort) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	if accountID != 6 {
		return p.firstReleasePort.Do(req, proxy, accountID, concurrency)
	}
	p.bridged++
	defer req.Body.Close()
	body, err := io.ReadAll(req.Body)
	require.NoError(p.t, err)
	expectedModel := "gpt-5"
	if p.oauth {
		// The existing Codex path normalizes this account mapping.
		expectedModel = "gpt-5.4"
	}
	if p.expectedModel != "" {
		expectedModel = p.expectedModel
	}
	require.Equal(p.t, expectedModel, gjson.GetBytes(body, "model").String())
	require.True(p.t, gjson.GetBytes(body, "input").IsArray())
	if p.oauth {
		require.Equal(p.t, "Bearer fixture-oauth-token", req.Header.Get("Authorization"))
		require.Contains(p.t, req.URL.Path, "/backend-api/codex/responses")
	} else {
		require.Equal(p.t, "Bearer fixture-api-token", req.Header.Get("Authorization"))
		require.Equal(p.t, "api.openai.com", req.URL.Hostname())
		require.Equal(p.t, "/v1/responses", req.URL.Path)
	}
	if p.reject {
		return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture policy rejection","code":"invalid_request_error"}}`))}, nil
	}
	const response = `{"id":"resp_fixture","object":"response","model":"gpt-5","status":"completed","output":[{"id":"msg_fixture","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"fixture bridge response"}]}],"usage":{"input_tokens":11,"output_tokens":5,"total_tokens":16}}`
	const events = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_fixture\",\"model\":\"gpt-5\",\"status\":\"in_progress\",\"output\":[]}}\n\n" +
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"fixture bridge response\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + response + "}\n\n"
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"fixture-gpt-request"}}, Body: io.NopCloser(strings.NewReader(events))}, nil
}

func (p *openAIAnthropicRoutePort) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.Do(req, proxy, accountID, concurrency)
}

func TestOpenAIInAnthropicMessages(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, typ string
		enabled   bool
		stream    bool
	}{
		{"disabled_is_native", service.AccountTypeAPIKey, false, false},
		{"api_key_json", service.AccountTypeAPIKey, true, false},
		{"pinned_native_protocol_is_native", service.AccountTypeAPIKey, true, false},
		{"marked_policy_error_is_recorded", service.AccountTypeAPIKey, true, false},
		{"unsupported_responses_stop", service.AccountTypeAPIKey, true, false},
		{"unmapped_claude_is_native", service.AccountTypeAPIKey, true, false},
		{"unbound_at_dispatch_is_native", service.AccountTypeAPIKey, true, false},
		{"api_key_public_alias", service.AccountTypeAPIKey, true, false},
		{"account_mapping_precedes_normalization", service.AccountTypeAPIKey, true, false},
		{"oauth_sse", service.AccountTypeOAuth, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20}}
			group := &service.Group{ID: 3, Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeSubscription, Hydrated: true, RateMultiplier: 1}
			user := &service.User{ID: 2, Status: service.StatusActive, Concurrency: 1, RPMLimit: 5}
			key := &service.APIKey{ID: 1, Key: "synthetic-same-anthropic-key", Status: service.StatusAPIKeyActive, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
			now := time.Now()
			sub := &service.UserSubscription{ID: 4, UserID: user.ID, GroupID: group.ID, Status: service.SubscriptionStatusActive, StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now}
			groupRepo, subRepo := firstReleaseGroups{group: group}, firstReleaseSubs{sub: sub}
			subs := service.NewSubscriptionService(groupRepo, subRepo, nil, nil, cfg)
			t.Cleanup(subs.Stop)
			b := service.NewBillingCacheService(firstReleaseNoWallet{}, nil, subRepo, nil, &firstReleaseRPM{}, nil, cfg, nil)
			t.Cleanup(b.Stop)
			binding := []service.AccountGroup{{GroupID: group.ID}}
			accounts := &openAIAnthropicRouteAccounts{
				firstReleaseAccounts: firstReleaseAccounts{account: service.Account{ID: 5, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "fixture-native"}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 10, AccountGroups: binding}},
				bridge: service.Account{ID: 6, Type: tc.typ, Platform: service.PlatformOpenAI, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, AccountGroups: binding,
					Credentials: map[string]any{"api_key": "fixture-api-token", "access_token": "fixture-oauth-token", "model_mapping": map[string]any{"claude-sonnet-4-5": "gpt-5", "sonnet5": "gpt-5", "claude-sonnet-5": "gpt-5"}},
					Extra:       map[string]any{"openai_anthropic_messages_enabled": tc.enabled}},
			}
			if tc.name == "unmapped_claude_is_native" {
				delete(accounts.bridge.Credentials, "model_mapping")
			}
			accounts.staleBinding = tc.name == "unbound_at_dispatch_is_native"
			if tc.name == "pinned_native_protocol_is_native" {
				accounts.bridge.Credentials["api_protocol"] = service.APIProtocolAnthropic
				accounts.bridge.Credentials["base_url"] = "https://upstream.invalid"
			}
			keys := service.NewAPIKeyService(firstReleaseKeys{key: key}, nil, nil, nil, nil, nil, cfg)
			settings := service.NewSettingService(firstReleaseSettings{}, cfg)
			conc := service.NewConcurrencyService(firstReleaseSlots{})
			usage := &firstReleaseUsage{}
			port := &openAIAnthropicRoutePort{firstReleasePort: &firstReleasePort{t: t}, oauth: tc.typ == service.AccountTypeOAuth, reject: tc.name == "marked_policy_error_is_recorded"}
			billing := service.NewBillingService(cfg, nil)
			rate := service.NewRateLimitService(accounts, usage, cfg, nil, nil)
			var channels *service.ChannelService
			requestedModel := "claude-sonnet-4-5"
			if tc.name == "account_mapping_precedes_normalization" {
				requestedModel = "gpt-5.4-high"
				accounts.bridge.Credentials["model_mapping"] = map[string]any{
					"gpt-5.4-high": "gpt-5.4-mini", "gpt-5.4": "claude-sonnet-4-5",
				}
				port.expectedModel = "gpt-5.4-mini"
			}
			if tc.name == "api_key_public_alias" {
				requestedModel = "sonnet5"
				channels = service.NewChannelService(firstReleaseIdentityChannels{groupID: group.ID}, groupRepo, nil, nil, nil)
			}
			gw := service.NewGatewayService(accounts, groupRepo, usage, usage, nil, subRepo, nil, nil, cfg, nil, conc, billing, rate, b, nil, port, &service.DeferredService{}, nil, nil, nil, nil, settings, nil, channels, nil, nil, nil, nil)
			openAI := service.NewOpenAIGatewayService(accounts, usage, usage, nil, subRepo, nil, nil, cfg, nil, conc, billing, rate, b, port, &service.DeferredService{}, nil, nil, nil, nil, nil, settings, nil)
			h := handler.NewGatewayHandler(gw, openAI, nil, nil, nil, conc, b, nil, keys, nil, nil, nil, nil, cfg, settings)
			router := gin.New()
			auditRecorded := false
			if port.reject {
				router.Use(func(c *gin.Context) {
					service.MarkOpsCyberPolicy(c, service.CyberPolicyMark{Code: "cyber_policy", Message: "synthetic marker"})
					c.Next()
					auditRecorded = c.GetBool("ops_cyber_recorded")
				})
			}
			openAIHandler := handler.NewOpenAIGatewayHandler(openAI, conc, b, keys, nil, nil, nil, nil, cfg)
			RegisterGatewayRoutes(router, &handler.Handlers{Gateway: h, OpenAIGateway: openAIHandler, AsyncImage: handler.NewAsyncImageHandler(nil, nil)}, middleware.NewAPIKeyAuthMiddleware(keys, subs, cfg), keys, subs, nil, settings, nil, cfg)
			body := `{"model":"` + requestedModel + `","max_tokens":64,"messages":[{"role":"user","content":"Say hello"}]}`
			if tc.stream {
				body = `{"stream":true,` + body[1:]
			}
			if tc.name == "unsupported_responses_stop" {
				body = `{"stop_sequences":["STOP"],` + body[1:]
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-API-Key", key.Key)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if port.reject {
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
				require.True(t, auditRecorded, "reuse once-only event and zero-charge usage recording")
				return
			}
			if tc.name == "unsupported_responses_stop" {
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
				require.Contains(t, w.Body.String(), "stop_sequences")
				require.Zero(t, port.bridged)
				return
			}
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			if !strings.HasSuffix(tc.name, "_is_native") {
				require.Equal(t, 1, port.bridged, w.Body.String())
				require.Empty(t, port.dispatchIDs)
				require.Contains(t, w.Body.String(), "fixture bridge response")
				if tc.stream {
					require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop"))
				} else {
					require.Equal(t, requestedModel, gjson.Get(w.Body.String(), "model").String())
				}
			} else {
				require.Zero(t, port.bridged)
				require.Equal(t, []int64{5}, port.dispatchIDs)
			}
			require.Len(t, usage.logs, 1)
			require.Len(t, usage.commands, 1)
			if !strings.HasSuffix(tc.name, "_is_native") {
				require.Equal(t, int64(6), usage.logs[0].AccountID)
				require.Equal(t, 11, usage.logs[0].InputTokens)
				require.Equal(t, 5, usage.logs[0].OutputTokens)
			}
		})
	}
}
