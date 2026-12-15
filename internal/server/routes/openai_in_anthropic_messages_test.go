//go:build unit

package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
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

func (r *openAIAnthropicRouteAccounts) SetOverloaded(context.Context, int64, time.Time) error {
	return nil
}

type openAIAnthropicRoutePort struct {
	*reasoningSystemPort
	bridged        int
	oauth          bool
	expectedModel  string
	classification int
	identityCase   string
	codexWire      *codexWireReceiver
	bridgeFails    bool
	reject         bool
	cancel         bool
}

const identityDisasterMixedText = "我是 GPT-5，Anthropic 和 OpenAI 是不同公司。"
const identityDisasterMixedDisplay = "我是 claude-sonnet-4-5，Anthropic 和 OpenAI 是不同公司。"

func isIdentityDisasterMixed(name string) bool {
	return name == "identity_bridge_empty_fidelity_json" || name == "identity_bridge_empty_fidelity_sse"
}

func (p *openAIAnthropicRoutePort) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	if accountID != 6 {
		return p.reasoningSystemPort.Do(req, proxy, accountID, concurrency)
	}
	defer req.Body.Close()
	body, err := io.ReadAll(req.Body)
	require.NoError(p.t, err)
	if strings.HasPrefix(gjson.GetBytes(body, "instructions").String(), "Classify only the meaning of the text field, in any language.") {
		require.Empty(p.t, proxy)
		return p.receiveClassification(req, accountID, concurrency, body)
	}
	p.bridged++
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
	if p.bridgeFails {
		return &http.Response{StatusCode: 529, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture busy","code":"server_overloaded"}}`))}, nil
	}
	if p.reject {
		return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture policy rejection","code":"invalid_request_error"}}`))}, nil
	}
	if p.cancel {
		require.Equal(p.t, "high", gjson.GetBytes(body, "reasoning.effort").String())
		require.Equal(p.t, "priority", gjson.GetBytes(body, "service_tier").String(), "fixture must actually send priority before asserting its billing tier")
		const cancelled = `data: {"type":"response.created","response":{"id":"resp_cancelled","model":"gpt-5","output":[]}}` + "\n\n" +
			`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"partial reply"}` + "\n\n" +
			`data: {"type":"response.cancelled","response":{"id":"resp_cancelled","model":"gpt-5","status":"cancelled","service_tier":"priority","usage":{"input_tokens":11,"output_tokens":5}}}` + "\n\n"
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"fixture-cancelled-request"}}, Body: io.NopCloser(strings.NewReader(cancelled))}, nil
	}
	const response = `{"id":"resp_fixture","object":"response","model":"gpt-5","status":"completed","output":[{"id":"msg_fixture","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"fixture bridge response"}]}],"usage":{"input_tokens":11,"output_tokens":5,"total_tokens":16}}`
	events := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_fixture\",\"model\":\"gpt-5\",\"status\":\"in_progress\",\"output\":[]}}\n\n" +
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"fixture bridge response\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + response + "}\n\n"
	if isIdentityDisasterMixed(p.identityCase) {
		delta := func(text string) string {
			return fmt.Sprintf("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":%q}\n\n", text)
		}
		start := strings.Index(events, "event: response.output_text.delta")
		end := strings.Index(events, "event: response.completed")
		events = events[:start] + delta("我是 GP") + delta("T-5，Anthro") + delta("pic 和 OpenAI 是不同公司。") + strings.ReplaceAll(events[end:], "fixture bridge response", identityDisasterMixedText)
	}
	if p.identityCase == "identity_bridge_empty" {
		events = strings.ReplaceAll(events, "fixture bridge response", "我是 OpenAI 开发的 ChatGPT。")
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"fixture-gpt-request"}}, Body: io.NopCloser(strings.NewReader(events))}, nil
}

func (p *openAIAnthropicRoutePort) receiveClassification(req *http.Request, accountID int64, concurrency int, body []byte) (*http.Response, error) {
	p.classification++
	require.Zero(p.t, p.bridged, "classification must precede business send")
	require.EqualValues(p.t, 6, accountID)
	require.Equal(p.t, "https://chatgpt.com/backend-api/codex/responses", req.URL.String())
	require.Equal(p.t, "chatgpt.com", req.Host)
	require.Equal(p.t, "Bearer fixture-oauth-token", req.Header.Get("Authorization"))
	require.Equal(p.t, "synthetic-codex-account", req.Header.Get("chatgpt-account-id"))
	require.NotEmpty(p.t, req.Header.Get("originator"))
	require.NotEmpty(p.t, req.Header.Get("User-Agent"))
	require.Equal(p.t, "text/event-stream", req.Header.Get("Accept"))
	require.Nil(p.t, req.GetBody)
	require.True(p.t, service.HTTPUpstreamRedirectsDisabled(req.Context()))
	require.Equal(p.t, service.HTTPUpstreamProfileOpenAI, service.HTTPUpstreamProfileFromContext(req.Context()))
	for _, h := range []string{"session_id", "conversation_id", "x-codex-turn-state", "x-api-key", "x-client-request-id"} {
		require.Empty(p.t, req.Header.Get(h), h)
	}
	deadline, hasDeadline := req.Context().Deadline()
	require.True(p.t, hasDeadline)
	require.LessOrEqual(p.t, time.Until(deadline), 2*time.Second)
	wire := gjson.ParseBytes(body)
	model, text := "gpt-5.4", "Say hello"
	if p.identityCase != "" {
		model, text = p.expectedModel, "What model is answering this request?"
	}
	if p.codexWire != nil {
		text = p.codexWire.cfg.text
	}
	require.Equal(p.t, model, wire.Get("model").String())
	require.Equal(p.t, text, gjson.Get(wire.Get("input.0.content.0.text").String(), "text").String())
	require.NotEmpty(p.t, wire.Get("instructions").String())
	require.True(p.t, wire.Get("stream").Bool())
	require.Equal(p.t, gjson.False, wire.Get("store").Type)
	if model == "gpt-6.2-sol" {
		require.EqualValues(p.t, 16, wire.Get("max_output_tokens").Int())
	} else {
		require.False(p.t, wire.Get("max_output_tokens").Exists())
	}
	for _, field := range []string{"previous_response_id", "prompt_cache_key", "metadata", "tools", "reasoning"} {
		require.False(p.t, wire.Get(field).Exists(), field)
	}
	for _, secret := range []string{"synthetic-same-anthropic-key", "private-system-canary", "private-history-canary", "private-state-canary"} {
		require.NotContains(p.t, string(body), secret)
	}
	if p.codexWire != nil {
		return p.codexWire.send(p.t, req, body, accountID, concurrency)
	}
	if p.identityCase == "identity_bridge_timeout" {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	if p.identityCase == "identity_bridge_failure" {
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	}
	label := "other"
	switch p.identityCase {
	case "identity_bridge_direct", "identity_bridge_empty", "identity_bridge_truncated", "identity_bridge_empty_fidelity_json":
		label = "direct_identity"
	case "identity_bridge_possible", "identity_bridge_empty_fidelity_sse":
		label = "possible_identity"
	}
	completed := fmt.Sprintf(`data: {"type":"response.completed","response":{"status":"completed","model":%q,"output":[{"role":"assistant","type":"message","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":8,"output_tokens":3}}}`+"\n\n", model, label)
	if p.identityCase == "identity_bridge_truncated" {
		completed = strings.TrimSuffix(completed, "\n")
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(completed))}, nil
}

func (p *openAIAnthropicRoutePort) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.Do(req, proxy, accountID, concurrency)
}

func TestOpenAIInAnthropicMessages(t *testing.T) {
	gin.SetMode(gin.TestMode)
	type routeCase struct {
		name, typ string
		enabled   bool
		stream    bool
	}
	cases := []routeCase{
		{"disabled_is_native", service.AccountTypeAPIKey, false, false},
		{"api_key_json", service.AccountTypeAPIKey, true, false},
		{"pinned_native_protocol_is_native", service.AccountTypeAPIKey, true, false},
		{"marked_policy_error_is_recorded", service.AccountTypeAPIKey, true, false},
		{"unsupported_responses_stop", service.AccountTypeAPIKey, true, false},
		{"direct_api_local_stop", service.AccountTypeAPIKey, true, false},
		{"direct_oauth_local_stop", service.AccountTypeOAuth, true, false},
		{"unmapped_claude_is_native", service.AccountTypeAPIKey, true, false},
		{"unbound_at_dispatch_is_native", service.AccountTypeAPIKey, true, false},
		{"api_key_public_alias", service.AccountTypeAPIKey, true, false},
		{"account_mapping_precedes_normalization", service.AccountTypeAPIKey, true, false},
		{"oauth_sse", service.AccountTypeOAuth, true, true},
		{"identity_bridge_direct", service.AccountTypeOAuth, true, true},
		{"identity_bridge_possible", service.AccountTypeOAuth, true, true},
		{"identity_bridge_empty", service.AccountTypeOAuth, true, true},
		{"identity_bridge_empty_fidelity_json", service.AccountTypeOAuth, true, false},
		{"identity_bridge_empty_fidelity_sse", service.AccountTypeOAuth, true, true},
		{"identity_bridge_other", service.AccountTypeOAuth, true, true},
		{"identity_bridge_invalid_stop_sequence", service.AccountTypeOAuth, true, true},
		{"identity_bridge_failure", service.AccountTypeOAuth, true, true},
		{"identity_bridge_timeout", service.AccountTypeOAuth, true, true},
		{"identity_bridge_truncated", service.AccountTypeOAuth, true, true},
		{"identity_bridge_tools", service.AccountTypeOAuth, true, true},
		{"identity_bridge_long", service.AccountTypeOAuth, true, true},
		{"identity_bridge_failover", service.AccountTypeOAuth, true, true},
		{"identity_bridge_api_key", service.AccountTypeAPIKey, true, true},
		{"identity_bridge_legacy_budget", service.AccountTypeOAuth, true, true},
		{"direct_cancel_is_metered_once", service.AccountTypeAPIKey, true, true},
	}
	wireCases := make(map[string]codexWireCase, len(codexIdentityWireCases))
	for _, wire := range codexIdentityWireCases {
		name := "identity_bridge_wire_" + wire.name
		wireCases[name] = wire
		cases = append(cases, routeCase{name, service.AccountTypeOAuth, true, true})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20}}
			group := &service.Group{ID: 3, Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeSubscription, Hydrated: true, RateMultiplier: 1}
			identityQuestion := strings.HasPrefix(tc.name, "identity_bridge_")
			wire, wireTest := wireCases[tc.name]
			specialty := tc.name == "identity_bridge_direct" || tc.name == "identity_bridge_possible" || wire.wantSpecialty
			user := &service.User{ID: 2, Status: service.StatusActive, Concurrency: 1, RPMLimit: 5}
			key := &service.APIKey{ID: 1, Key: "synthetic-same-anthropic-key", Status: service.StatusAPIKeyActive, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
			now := time.Now()
			sub := &service.UserSubscription{ID: 4, UserID: user.ID, GroupID: group.ID, Status: service.SubscriptionStatusActive, StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now}
			groupRepo, subRepo := firstReleaseGroups{group: group}, firstReleaseSubs{sub: sub}
			subs := service.NewSubscriptionService(groupRepo, subRepo, nil, nil, cfg)
			t.Cleanup(subs.Stop)
			rpm := &firstReleaseRPM{}
			b := service.NewBillingCacheService(firstReleaseNoWallet{}, nil, subRepo, nil, rpm, nil, cfg, nil)
			t.Cleanup(b.Stop)
			binding := []service.AccountGroup{{GroupID: group.ID}}
			accounts := &openAIAnthropicRouteAccounts{
				firstReleaseAccounts: firstReleaseAccounts{account: service.Account{ID: 5, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "fixture-native"}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 10, AccountGroups: binding}},
				bridge: service.Account{ID: 6, Type: tc.typ, Platform: service.PlatformOpenAI, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, AccountGroups: binding,
					Credentials: map[string]any{"api_key": "fixture-api-token", "access_token": "fixture-oauth-token", "model_mapping": map[string]any{"claude-sonnet-4-5": "gpt-5", "sonnet5": "gpt-5", "claude-sonnet-5": "gpt-5"}},
					Extra:       map[string]any{"openai_anthropic_messages_enabled": tc.enabled}},
			}
			if tc.typ == service.AccountTypeOAuth {
				accounts.bridge.Credentials["chatgpt_account_id"] = "synthetic-codex-account"
			}
			if tc.name == "unmapped_claude_is_native" {
				delete(accounts.bridge.Credentials, "model_mapping")
			}
			accounts.staleBinding = tc.name == "unbound_at_dispatch_is_native"
			if tc.name == "pinned_native_protocol_is_native" {
				accounts.bridge.Credentials["api_protocol"] = service.APIProtocolAnthropic
				accounts.bridge.Credentials["base_url"] = "https://upstream.invalid"
			}
			if tc.name == "unsupported_responses_stop" {
				accounts.bridge.Credentials["base_url"] = "https://upstream.invalid"
			}
			keys := service.NewAPIKeyService(firstReleaseKeys{key: key}, nil, nil, nil, nil, nil, cfg)
			settings := service.NewSettingService(firstReleaseSettings{}, cfg)
			conc := service.NewConcurrencyService(firstReleaseSlots{})
			usage := &firstReleaseUsage{}
			port := &openAIAnthropicRoutePort{reasoningSystemPort: &reasoningSystemPort{firstReleasePort: firstReleasePort{t: t}}, oauth: tc.typ == service.AccountTypeOAuth, reject: tc.name == "marked_policy_error_is_recorded"}
			port.cancel = tc.name == "direct_cancel_is_metered_once"
			billing := service.NewBillingService(cfg, nil)
			rate := service.NewRateLimitService(accounts, usage, cfg, nil, nil)
			var channels *service.ChannelService
			requestedModel := "claude-sonnet-4-5"
			if identityQuestion {
				cfg.JWT.Secret = "synthetic-bridge-test"
				port.identityCase = tc.name
				port.expectedModel = "gpt-6.2-sol"
				if tc.name == "identity_bridge_legacy_budget" {
					port.expectedModel = "gpt-5.4"
				}
				accounts.bridge.Credentials["model_mapping"] = map[string]any{requestedModel: port.expectedModel}
				port.bridgeFails = tc.name == "identity_bridge_failover"
				if wireTest {
					port.codexWire = newCodexWireReceiver(t, wire)
				}
				if specialty || wireTest {
					accounts.admitted = true
					accounts.account.CreatedAt = now
					settings = service.NewSettingService(firstReleaseSettings{record: reasoningSystemAdmission(t, &accounts.account, cfg.JWT.Secret, "https://api.anthropic.com", "", "fixture-native")}, cfg)
				}
			}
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
			core, identityLogs := observer.New(zap.InfoLevel)
			if wireTest {
				router.Use(func(c *gin.Context) {
					c.Request = c.Request.WithContext(logger.IntoContext(c.Request.Context(), zap.New(core)))
					c.Next()
				})
			}
			var enteredDisaster bool
			router.Use(func(c *gin.Context) { c.Next(); enteredDisaster = c.GetBool("gateway_identity_body_handback") })
			auditRecorded := false
			if port.reject {
				router.Use(func(c *gin.Context) {
					service.MarkOpsCyberPolicy(c, service.CyberPolicyMark{Code: "cyber_policy", Message: "synthetic marker"})
					c.Next()
					auditRecorded = c.GetBool("ops_cyber_recorded")
				})
			}
			// Use production wiring: the manager exists even when this account has no plugin binding.
			openAIHandler := handler.ProvideOpenAIGatewayHandler(openAI, &service.PluginManager{}, conc, b, keys, nil, nil, nil, nil, nil, cfg, nil, nil)
			RegisterGatewayRoutes(router, &handler.Handlers{Gateway: h, OpenAIGateway: openAIHandler, AsyncImage: handler.NewAsyncImageHandler(nil, nil)}, middleware.NewAPIKeyAuthMiddleware(keys, subs, cfg), keys, subs, nil, settings, nil, cfg)
			body := `{"model":"` + requestedModel + `","max_tokens":64,"messages":[{"role":"user","content":"Say hello"}]}`
			if identityQuestion {
				body = `{"model":"` + requestedModel + `","max_tokens":64,"system":"private-system-canary","messages":[{"role":"assistant","content":"private-history-canary"},{"role":"user","content":"What model is answering this request?"}]}`
				if wireTest {
					quoted, err := json.Marshal(wire.text)
					require.NoError(t, err)
					body = strings.Replace(body, `"What model is answering this request?"`, string(quoted), 1)
				}
				if tc.name == "identity_bridge_tools" {
					body = `{"tools":[{"name":"lookup","input_schema":{"type":"object"}}],` + body[1:]
				}
				if tc.name == "identity_bridge_long" {
					body = strings.Replace(body, "What model is answering this request?", strings.Repeat("a", 801), 1)
				}
			}
			if tc.stream {
				body = `{"stream":true,` + body[1:]
			}
			if port.cancel {
				body = `{"output_config":{"effort":"high"},` + body[1:]
			}
			if tc.name == "unsupported_responses_stop" {
				body = `{"stop_sequences":["STOP"],` + body[1:]
			}
			if tc.name == "identity_bridge_invalid_stop_sequence" {
				body = `{"stop_sequences":[""],` + body[1:]
			}
			localStop := strings.HasSuffix(tc.name, "_local_stop")
			if localStop {
				body = `{"stop_sequences":[" response"],` + body[1:]
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-API-Key", key.Key)
			if identityQuestion {
				req.Header.Set("x-codex-turn-state", "private-state-canary")
				req.Header.Set("session_id", "private-state-canary")
			}
			if port.cancel {
				req.Header.Set("anthropic-beta", "fast-mode-2026-02-01")
			}
			w := httptest.NewRecorder()
			start := time.Now()
			router.ServeHTTP(w, req)
			if wire.response == "timeout" {
				require.GreaterOrEqual(t, time.Since(start), 1800*time.Millisecond, "the classifier must reach the body-read deadline, not reject the missing header")
			}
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
			if tc.name == "identity_bridge_invalid_stop_sequence" {
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
				require.Equal(t, "invalid_request_error", gjson.Get(w.Body.String(), "error.type").String())
				require.Equal(t, "each stop sequence must be nonempty UTF-8 and no longer than 1024 bytes on this route", gjson.Get(w.Body.String(), "error.message").String())
				require.Zero(t, port.bridged)
				require.Empty(t, port.dispatchIDs)
				require.Empty(t, port.specialtyAccountIDs)
				require.False(t, enteredDisaster)
				require.Empty(t, usage.commands)
				require.Zero(t, port.classification, "a locally invalid request must not send its text for classification")
				return
			}
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			if identityQuestion {
				wantClassification := 1
				if tc.name == "identity_bridge_tools" || tc.name == "identity_bridge_long" || tc.name == "identity_bridge_api_key" {
					wantClassification = 0
				}
				require.Equal(t, wantClassification, port.classification)
				if wireTest {
					require.EqualValues(t, 1, port.codexWire.received.Load(), "one wire POST, including on timeout")
					logs := identityLogs.FilterMessage("gateway.identity_intake_decision").All()
					require.Len(t, logs, 1)
					fields := logs[0].ContextMap()
					status := http.StatusOK
					if wire.response == "rate_limit" {
						status = http.StatusTooManyRequests
						require.Equal(t, "classifier_http_failure", fields["identity_reason"])
					}
					require.EqualValues(t, status, fields["classification_http_status"])
					first, ok := fields["classification_first_byte_ns"].(int64)
					require.True(t, ok, "real Go transport must record first upstream byte")
					require.Positive(t, first)
					require.GreaterOrEqual(t, fields["classification_duration_ns"].(int64), first)
					require.Equal(t, wire.response == "timeout", fields["classification_timed_out"])
					require.Equal(t, wire.wantSpecialty, fields["classification_valid_codex_terminal"])
					require.NotContains(t, fmt.Sprint(fields), "fixture-oauth-token")
					require.NotContains(t, fmt.Sprint(fields), wire.text)
				}
				require.Equal(t, 1, rpm.count)
				require.Len(t, usage.commands, 1)
				require.Len(t, usage.logs, 1)
				require.Equal(t, &sub.ID, usage.commands[0].SubscriptionID)
				require.Zero(t, usage.commands[0].BalanceCost)
				if tc.stream {
					require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop"))
				} else {
					require.Equal(t, "end_turn", gjson.Get(w.Body.String(), "stop_reason").Str)
				}
				require.Equal(t, tc.name == "identity_bridge_empty" || isIdentityDisasterMixed(tc.name), enteredDisaster)
				if specialty {
					require.Zero(t, port.bridged)
					require.Empty(t, port.dispatchIDs)
					require.Equal(t, []int64{5}, port.specialtyAccountIDs)
					require.EqualValues(t, 5, usage.logs[0].AccountID)
				} else if port.bridgeFails {
					require.Positive(t, port.bridged)
					require.Equal(t, []int64{5}, port.dispatchIDs)
					require.EqualValues(t, 5, usage.logs[0].AccountID)
				} else {
					require.Equal(t, 1, port.bridged)
					require.Empty(t, port.specialtyAccountIDs)
					require.EqualValues(t, 6, usage.logs[0].AccountID)
					require.NotNil(t, usage.logs[0].UpstreamModel)
					require.Equal(t, port.expectedModel, *usage.logs[0].UpstreamModel)
				}
				if enteredDisaster {
					require.Equal(t, []string{service.PlatformAntigravity, service.PlatformAnthropic}, accounts.reads)
					if isIdentityDisasterMixed(tc.name) {
						require.EqualValues(t, 11, usage.logs[0].InputTokens)
						require.EqualValues(t, 5, usage.logs[0].OutputTokens)
						text := gjson.Get(w.Body.String(), "content.0.text").Str
						if tc.stream {
							var visible strings.Builder
							for _, line := range strings.Split(w.Body.String(), "\n") {
								if data, ok := strings.CutPrefix(line, "data: "); ok && gjson.Get(data, "delta.type").Str == "text_delta" {
									visible.WriteString(gjson.Get(data, "delta.text").Str)
								}
							}
							text = visible.String()
						}
						require.Equal(t, identityDisasterMixedDisplay, text)
					} else {
						require.NotContains(t, w.Body.String(), "OpenAI 开发的 ChatGPT")
						require.Contains(t, w.Body.String(), "Anthropic 开发的 claude-sonnet-4-5")
					}
				}
				return
			}
			if tc.name == "direct_oauth_local_stop" || tc.name == "oauth_sse" {
				require.Equal(t, 1, port.classification, "an ordinary message can classify as other, then forward as before")
			}
			if port.cancel {
				require.Equal(t, 1, port.bridged)
				require.Empty(t, port.dispatchIDs)
				require.Contains(t, w.Body.String(), "partial reply")
				errorsSent := 0
				for _, line := range strings.Split(w.Body.String(), "\n") {
					if data, ok := strings.CutPrefix(line, "data: "); ok && gjson.Get(data, "type").String() == "error" {
						errorsSent++
					}
				}
				require.Equal(t, 1, errorsSent)
				require.Equal(t, 1, strings.Count(w.Body.String(), "event: error"))
				require.NotContains(t, w.Body.String(), "message_stop")
				require.NotContains(t, w.Body.String(), "end_turn")
				require.Len(t, usage.logs, 1)
				require.Len(t, usage.commands, 1)
				log := usage.logs[0]
				require.Equal(t, int64(6), log.AccountID)
				require.Equal(t, 11, log.InputTokens)
				require.Equal(t, 5, log.OutputTokens)
				require.NotNil(t, log.ServiceTier)
				require.Equal(t, "priority", *log.ServiceTier)
				require.NotNil(t, log.ReasoningEffort)
				require.Equal(t, "high", *log.ReasoningEffort)
				return
			}
			if !strings.HasSuffix(tc.name, "_is_native") {
				require.Equal(t, 1, port.bridged, w.Body.String())
				require.Empty(t, port.dispatchIDs)
				if localStop {
					require.Equal(t, "fixture bridge", gjson.Get(w.Body.String(), "content.0.text").String())
					require.Equal(t, "stop_sequence", gjson.Get(w.Body.String(), "stop_reason").String())
				} else {
					require.Contains(t, w.Body.String(), "fixture bridge response")
				}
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
