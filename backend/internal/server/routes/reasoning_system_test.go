//go:build unit

package routes

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const reasoningSystemModel = "claude-sonnet-4-5"

type reasoningSystemAccounts struct {
	firstReleaseAccounts // ordinary scheduling fixture
	native, ag           *service.Account
	inventoryErr         error
	noOrdinary           bool
}

func (a *reasoningSystemAccounts) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, group int64, platforms []string) ([]service.Account, error) {
	if a.noOrdinary {
		return nil, nil
	}
	return a.firstReleaseAccounts.ListSchedulableByGroupIDAndPlatforms(ctx, group, platforms)
}

func (a *reasoningSystemAccounts) ListSchedulableByGroupIDAndPlatform(ctx context.Context, group int64, platform string) ([]service.Account, error) {
	if a.noOrdinary {
		return nil, nil
	}
	return a.firstReleaseAccounts.ListSchedulableByGroupIDAndPlatform(ctx, group, platform)
}

func (a *reasoningSystemAccounts) ListByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	a.reads = append(a.reads, platform)
	if platform == service.PlatformAntigravity && a.ag != nil {
		return []service.Account{*a.ag}, nil
	}
	if platform == service.PlatformAnthropic {
		if a.inventoryErr != nil {
			return nil, a.inventoryErr
		}
		if a.native != nil {
			return []service.Account{*a.native}, nil
		}
	}
	return nil, nil
}

func (a *reasoningSystemAccounts) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	for _, account := range []*service.Account{a.native, a.ag} {
		if account != nil && account.ID == id {
			return account, nil
		}
	}
	return a.firstReleaseAccounts.GetByID(ctx, id)
}

type reasoningSystemSettings struct {
	firstReleaseSettings
	agRecord string
}

func (s reasoningSystemSettings) GetValue(ctx context.Context, key string) (string, error) {
	if key == "claude_supply_account:6" && s.agRecord != "" {
		return s.agRecord, nil
	}
	return s.firstReleaseSettings.GetValue(ctx, key)
}

func reasoningSystemAdmission(t *testing.T, a *service.Account, secret, base, project, credential string) string {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	for _, v := range []string{"claude-supply-binding-v1", fmt.Sprint(a.ID), a.CreatedAt.UTC().Format(time.RFC3339Nano), a.Platform, a.Type, base, "", "", project, credential, "", "", "", "", ""} {
		_, _ = fmt.Fprintf(mac, "%d:%s", len(v), v)
	}
	raw, err := json.Marshal(map[string]any{
		"account_id": a.ID, "state": "enabled", "revision": 1, "approved_by": 2, "changed_at": a.CreatedAt,
		"binding": hex.EncodeToString(mac.Sum(nil)), "platform": a.Platform, "auth_type": a.Type,
		"purpose": "identity-model-query", "authorization_ref": "synthetic fixture", "order": 1,
	})
	require.NoError(t, err)
	return string(raw)
}

type reasoningSystemPort struct {
	firstReleasePort
	specialtyBodies         []string
	interruptIdentityStream bool
	svgSpecialtyReplyText   string
}

func (p *reasoningSystemPort) Do(r *http.Request, proxy string, id int64, n int) (*http.Response, error) {
	if service.HTTPUpstreamRedirectsDisabled(r.Context()) {
		wire, err := io.ReadAll(r.Body)
		require.NoError(p.t, err)
		require.NoError(p.t, r.Body.Close())
		decoded := wire
		if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
			gz, gzErr := gzip.NewReader(bytes.NewReader(wire))
			require.NoError(p.t, gzErr)
			decoded, err = io.ReadAll(gz)
			require.NoError(p.t, err)
			require.NoError(p.t, gz.Close())
		}
		p.specialtyBodies = append(p.specialtyBodies, string(decoded))
		if r.URL.Host == "cloudcode-pa.googleapis.com" {
			p.specialtyAccountIDs = append(p.specialtyAccountIDs, id)
			p.lastURL = r.URL.String()
			const event = `data: {"response":{"modelVersion":"claude-sonnet-4-5","responseId":"synthetic-ag-reply","candidates":[{"content":{"role":"model","parts":[{"text":"fixture ordinary response"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3}}}`
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(event + "\n\n"))}, nil
		}
		r.Body = io.NopCloser(strings.NewReader(string(wire)))
		resp, err := p.firstReleasePort.Do(r, proxy, id, n)
		if err != nil {
			return resp, err
		}
		// The fixture shared with the ordinary router omits optional fields that
		// its own relay accepts but the specialty live parser validates explicitly.
		stream, err := io.ReadAll(resp.Body)
		require.NoError(p.t, err)
		require.NoError(p.t, resp.Body.Close())
		wireStream := strings.Replace(string(stream), `"content":[],"usage"`, `"content":[],"stop_reason":null,"stop_sequence":null,"usage"`, 1)
		wireStream = strings.Replace(wireStream, `"stop_reason":"end_turn"}`, `"stop_reason":"end_turn","stop_sequence":null}`, 1)
		if p.svgSpecialtyReplyText != "" {
			encoded, encErr := json.Marshal(p.svgSpecialtyReplyText)
			require.NoError(p.t, encErr)
			wireStream = strings.Replace(wireStream, `"fixture ordinary response"`, string(encoded), 1)
		}
		if p.interruptIdentityStream {
			// Deliver a complete business delta, then fail the next read.
			beforeStop, _, found := strings.Cut(wireStream, "event: content_block_stop\n")
			require.True(p.t, found)
			resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(beforeStop), identityInterruptedReader{}))
			return resp, nil
		}
		resp.Body = io.NopCloser(strings.NewReader(wireStream))
		return resp, nil
	}
	return p.firstReleasePort.Do(r, proxy, id, n)
}

type identityInterruptedReader struct{}

func (identityInterruptedReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func (p *reasoningSystemPort) DoWithTLS(r *http.Request, proxy string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.Do(r, proxy, id, n)
}

func TestReasoningSystemHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const task = "Choose two even integers from 2, 3, and 6."
	const taskMessage = `[{"role":"user","content":[{"type":"text","text":"` + task + `"}]}]`
	const systemArray = `[{"type":"text","text":"请用中文回答。"},{"type":"text","text":"只输出最终答案。"}]`
	const compoundSystemArray = `[{"type":"text","text":"Please answer in Chinese and be concise."},{"type":"text","text":"Do not use markdown or explain your work."}]`
	const toolHistory = `[{"role":"user","content":"Calculate 2 + 6."},{"role":"assistant","content":[{"type":"tool_use","id":"toolu_fixture","name":"calculator","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_fixture","content":"8"}]}]`
	for _, tc := range []struct {
		name, system, messages, label           string
		extra                                   string
		classifierUnavailable                   bool
		wantNative, withAG, noNative, readError bool
	}{
		{name: "no_system", label: "direct_answer", wantNative: true},
		{name: "ordinary_inventory_empty_preserves_reasoning", label: "direct_answer", wantNative: true},
		{name: "system_string", system: `"Reply in English. Give only the final answer."`, label: "direct_answer", wantNative: true},
		{name: "system_array_streaming", system: systemArray, label: "direct_answer", wantNative: true},
		{name: "empty_tools_allows_direct_answer", system: systemArray, extra: `,"tools":[],"tool_choice":{"type":"none"}`, label: "direct_answer", wantNative: true},
		{name: "declared_tool_routes_ordinary", system: systemArray, extra: `,"tools":[{"name":"calculator","input_schema":{"type":"object"}}]`},
		{name: "forced_tool_routes_ordinary", system: systemArray, extra: `,"tool_choice":{"type":"any"}`},
		{name: "compound_system_array_streaming", system: compoundSystemArray, label: "direct_answer", wantNative: true},
		{name: "system_cache_remains_ordinary", system: `[{"type":"text","text":"Answer in English.","cache_control":{"type":"ephemeral","ttl":"1h"}}]`},
		{name: "system_top_level_type", system: `{"text":"fixture-private-system"}`},
		{name: "system_block_invalid", system: `[{"type":"image","text":"fixture-private-system"}]`},
		{name: "system_extra_fields", system: `[{"type":"text","text":"Answer in English.","fixture-private-field":"fixture-private-system"}]`},
		{name: "no_system_ag_keeps_priority", label: "direct_answer", withAG: true},
		{name: "tool_instruction", system: `[{"type":"text","text":"Answer in English."},{"type":"text","text":"Use the calculator tool before answering."}]`, label: "direct_answer", wantNative: true},
		{name: "code_instruction", system: `"Answer in English and write a Python program."`, label: "direct_answer", wantNative: true},
		{name: "unknown_instruction", system: `"Follow the office procedure."`, label: "direct_answer", wantNative: true},
		{name: "classifier_busy", system: systemArray, classifierUnavailable: true},
		{name: "classifier_uncertain", system: systemArray, label: "uncertain"},
		{name: "programming", system: systemArray, messages: `[{"role":"user","content":"Write a program to choose two even integers."}]`, label: "code_or_tool"},
		{name: "programming_with_unfamiliar_system", system: `[{"type":"text","text":"Follow the office procedure. fixture-private-system"}]`, messages: `[{"role":"user","content":"Write a program to choose two even integers."}]`, label: "code_or_tool"},
		{name: "direct_answer_with_multiblock_system", system: `[{"type":"text","text":"You are a helpful assistant. fixture-private-system"},{"type":"text","text":"Use everyday language; mention assumptions if needed."},{"type":"text","text":"Apply the team's house style."}]`, label: "direct_answer", wantNative: true},
		{name: "tool_continuation", system: systemArray, messages: toolHistory},
		{name: "svg_still_takes_precedence", system: `"Keep the layout simple."`, messages: `[{"role":"user","content":"Create a standalone SVG icon of a circle."}]`, wantNative: true},
		{name: "svg_confirmed_empty_not_identity", messages: `[{"role":"user","content":"Create a standalone SVG icon of a circle."}]`, noNative: true},
		{name: "only_incompatible_ag", system: systemArray, label: "direct_answer", noNative: true},
		{name: "native_inventory_unknown", system: systemArray, label: "direct_answer", readError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var classifierCalls atomic.Int32
			classifier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				classifierCalls.Add(1)
				if tc.classifierUnavailable {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				var wire struct {
					Messages []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil || len(wire.Messages) != 2 {
					t.Error("bad classifier envelope")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				wantTask := task
				if tc.label == "code_or_tool" {
					wantTask = "Write a program to choose two even integers."
				}
				var data map[string]string
				if err := json.Unmarshal([]byte(wire.Messages[1].Content), &data); err != nil || len(data) != 1 || data["text"] != wantTask ||
					strings.Contains(wire.Messages[0].Content, "fixture-private-system") {
					t.Error("classifier must receive only the original user task as data")
				}
				_, _ = fmt.Fprintf(w, `{"done":true,"message":{"role":"assistant","content":%q}}`, tc.label)
			}))
			defer classifier.Close()
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20, ReasoningClassifierURL: classifier.URL + "/api/chat", ReasoningClassifierModel: "synthetic-local"}}
			if tc.name == "svg_confirmed_empty_not_identity" {
				cfg.Gateway.ReasoningClassifierURL = ""
			}
			cfg.JWT.Secret = "synthetic-reasoning-binding"
			now := time.Now()
			group := &service.Group{ID: 3, Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeSubscription, Hydrated: true, RateMultiplier: 1}
			user := &service.User{ID: 2, Status: service.StatusActive, Concurrency: 1, RPMLimit: 5}
			key := &service.APIKey{ID: 1, Key: "synthetic-customer", Status: service.StatusAPIKeyActive, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
			sub := &service.UserSubscription{ID: 4, UserID: user.ID, GroupID: group.ID, Status: service.SubscriptionStatusActive, StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now}
			groupRepo, subRepo := firstReleaseGroups{group: group}, firstReleaseSubs{sub: sub}
			subs := service.NewSubscriptionService(groupRepo, subRepo, nil, nil, cfg)
			t.Cleanup(subs.Stop)
			rpm := &firstReleaseRPM{}
			billing := service.NewBillingCacheService(firstReleaseNoWallet{}, nil, subRepo, nil, rpm, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			ordinary := service.Account{ID: 7, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "synthetic-ordinary"}, Extra: map[string]any{"anthropic_passthrough": true}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, AccountGroups: []service.AccountGroup{{GroupID: group.ID}}}
			native := &service.Account{ID: 5, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "synthetic-native", "model_mapping": map[string]any{reasoningSystemModel: reasoningSystemModel}}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, CreatedAt: now}
			ag := &service.Account{ID: 6, Type: service.AccountTypeOAuth, Platform: service.PlatformAntigravity, Credentials: map[string]any{"access_token": "synthetic-ag", "project_id": "synthetic-project", "expires_at": now.Add(time.Hour).Format(time.RFC3339Nano), "model_mapping": map[string]any{reasoningSystemModel: reasoningSystemModel}}, Extra: map[string]any{"mixed_scheduling": true}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, CreatedAt: now}
			accounts := &reasoningSystemAccounts{firstReleaseAccounts: firstReleaseAccounts{account: ordinary}, native: native, noOrdinary: tc.name == "ordinary_inventory_empty_preserves_reasoning"}
			settingsRepo := reasoningSystemSettings{firstReleaseSettings: firstReleaseSettings{record: reasoningSystemAdmission(t, native, cfg.JWT.Secret, "https://api.anthropic.com", "", "synthetic-native")}}
			if tc.system != "" && tc.name != "svg_still_takes_precedence" || tc.withAG {
				accounts.ag = ag
				settingsRepo.agRecord = reasoningSystemAdmission(t, ag, cfg.JWT.Secret, "https://cloudcode-pa.googleapis.com", "synthetic-project", "synthetic-ag")
			}
			if tc.noNative {
				accounts.native = nil
			}
			if tc.readError {
				accounts.inventoryErr = errors.New("synthetic inventory read failure")
			}
			keys := service.NewAPIKeyService(firstReleaseKeys{key: key}, nil, nil, nil, nil, nil, cfg)
			settings := service.NewSettingService(settingsRepo, cfg)
			conc := service.NewConcurrencyService(firstReleaseSlots{})
			port := &reasoningSystemPort{firstReleasePort: firstReleasePort{t: t}}
			if tc.name == "svg_still_takes_precedence" {
				port.svgSpecialtyReplyText = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>`
			}
			usage := &firstReleaseUsage{}
			var upstream service.HTTPUpstream = port
			if tc.name == "ordinary_inventory_empty_preserves_reasoning" {
				upstream = identityFixtureUpstream{HTTPUpstream: port, t: t, reply: func(model, text string) *http.Response {
					t.Fatal("must not classify when ordinary inventory is empty")
					return nil
				}}
			}
			gw := service.NewGatewayService(accounts, groupRepo, usage, usage, nil, subRepo, nil, nil, cfg, nil, conc, service.NewBillingService(cfg, nil), service.NewRateLimitService(accounts, usage, cfg, nil, nil), billing, nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil)
			h := handler.NewGatewayHandler(gw, nil, nil, nil, nil, conc, billing, nil, keys, nil, nil, nil, nil, cfg, settings)
			router := gin.New()
			core, entries := observer.New(zap.InfoLevel)
			var identityHandback bool
			router.Use(middleware.ClientRequestID(), func(c *gin.Context) {
				c.Request = c.Request.WithContext(logger.IntoContext(c.Request.Context(), zap.New(core).With(zap.String("request_id", "fixture-request-id"))))
				c.Next()
				identityHandback = c.GetBool("gateway_identity_body_handback")
			})
			RegisterGatewayRoutes(router, &handler.Handlers{Gateway: h, OpenAIGateway: &handler.OpenAIGatewayHandler{}, AsyncImage: handler.NewAsyncImageHandler(nil, nil)}, middleware.NewAPIKeyAuthMiddleware(keys, subs, cfg), keys, subs, nil, settings, nil, cfg)
			messages := tc.messages
			if messages == "" {
				messages = taskMessage
			}
			base := `{"model":"` + reasoningSystemModel + `","max_tokens":16384,"stream":true,"messages":` + messages
			if tc.system != "" {
				base += `,"system":` + tc.system
			}
			if tc.messages == toolHistory {
				base += `,"tools":[{"name":"calculator","input_schema":{"type":"object"}}]`
			}
			original := base + tc.extra + `,"metadata":{"user_id":"synthetic-private"}}`
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(original))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-API-Key", key.Key)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			logs := entries.FilterMessage("gateway.claude_route_decision").All()
			require.Len(t, logs, 1)
			fields := logs[0].ContextMap()
			require.Equal(t, "fixture-request-id", fields["request_id"])
			require.Equal(t, reasoningSystemModel, fields["requested_model"])
			require.EqualValues(t, w.Code, fields["status_code"])
			allowed := map[string]bool{"component": true, "user_id": true, "api_key_id": true, "group_id": true, "model": true, "stream": true, "request_id": true, "route": true, "reason_code": true, "requested_model": true, "status_code": true, "account_id": true, "upstream_model": true}
			for key := range fields {
				require.True(t, allowed[key], "unexpected log key: %s", key)
			}
			encoded, err := json.Marshal(fields)
			require.NoError(t, err)
			for _, private := range []string{task, tc.system, key.Key, "fixture-private-system", "fixture-private-field", "Follow the office procedure", "synthetic-private", "synthetic-native", "synthetic-ordinary"} {
				if private != "" {
					require.NotContains(t, string(encoded), private)
				}
			}
			wantRoute, wantReason := "reasoning", "supply_dispatch_completed"
			switch tc.name {
			case "svg_still_takes_precedence":
				wantRoute = "svg"
			case "system_cache_remains_ordinary", "system_top_level_type", "system_block_invalid", "system_extra_fields":
				wantRoute, wantReason = "ordinary", "request_protocol_unsupported"
			case "classifier_busy":
				wantRoute, wantReason = "ordinary", "classifier_http_failure"
			case "classifier_uncertain":
				wantRoute, wantReason = "ordinary", "classifier_uncertain"
			case "programming", "programming_with_unfamiliar_system":
				wantRoute, wantReason = "ordinary", "classifier_code_or_tool"
			case "tool_continuation":
				wantRoute, wantReason = "ordinary", "message_count"
			case "declared_tool_routes_ordinary":
				wantRoute, wantReason = "ordinary", "tools_required_or_unsupported"
			case "forced_tool_routes_ordinary":
				wantRoute, wantReason = "ordinary", "tool_choice_unsupported"
			case "only_incompatible_ag", "svg_confirmed_empty_not_identity":
				wantRoute, wantReason = "ordinary", "supply_confirmed_empty"
			case "native_inventory_unknown":
				wantReason = "supply_not_dispatched"
			}
			require.Equal(t, wantRoute, fields["route"])
			require.Equal(t, wantReason, fields["reason_code"])

			if tc.readError {
				require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
				require.Empty(t, port.bodies)
				require.Empty(t, port.specialtyBodies)
				require.Empty(t, usage.commands)
				require.Empty(t, usage.logs)
				require.EqualValues(t, 1, classifierCalls.Load())
				return
			}
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			if tc.label == "" && !tc.classifierUnavailable {
				require.Zero(t, classifierCalls.Load())
			} else {
				require.EqualValues(t, 1, classifierCalls.Load())
			}
			wantAccount := ordinary.ID
			if tc.wantNative {
				wantAccount = native.ID
				require.Equal(t, []int64{native.ID}, port.specialtyAccountIDs)
				require.Empty(t, port.bodies)
				require.Len(t, port.specialtyBodies, 1)
				require.JSONEq(t, base+`}`, port.specialtyBodies[0])
				require.Equal(t, "https://api.anthropic.com/v1/messages?beta=true", port.lastURL)
			} else if tc.withAG {
				wantAccount = ag.ID
				require.Equal(t, []int64{ag.ID}, port.specialtyAccountIDs)
				require.Empty(t, port.bodies)
				require.Len(t, port.specialtyBodies, 1)
				require.JSONEq(t, `{"model":"`+reasoningSystemModel+`","project":"synthetic-project","request":{"contents":[{"role":"user","parts":[{"text":"`+task+`"}]}],"generationConfig":{"maxOutputTokens":16384}}}`, port.specialtyBodies[0])
			} else {
				require.Empty(t, port.specialtyBodies)
				require.Len(t, port.bodies, 1)
				require.JSONEq(t, original, port.bodies[0])
			}
			if tc.name == "svg_still_takes_precedence" || tc.name == "svg_confirmed_empty_not_identity" {
				require.Equal(t, []string{service.PlatformAntigravity, service.PlatformAnthropic}, accounts.reads)
			} else if tc.wantNative && tc.system != "" || tc.noNative {
				require.Equal(t, []string{service.PlatformAnthropic}, accounts.reads)
			}
			if tc.name == "svg_still_takes_precedence" {
				require.Contains(t, w.Body.String(), `http://www.w3.org/2000/svg`)
				require.Contains(t, w.Body.String(), `circle cx=\"12\"`)
			} else {
				require.Contains(t, w.Body.String(), "fixture ordinary response")
			}
			require.Contains(t, w.Body.String(), `"stop_reason":"end_turn"`)
			require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop"))
			require.NotContains(t, w.Body.String(), "event: error")
			require.Equal(t, 1, rpm.count)
			require.Len(t, usage.commands, 1)
			require.Len(t, usage.logs, 1)
			require.Equal(t, &sub.ID, usage.commands[0].SubscriptionID)
			require.Zero(t, usage.commands[0].BalanceCost)
			require.Equal(t, &sub.ID, usage.logs[0].SubscriptionID)
			require.NotEmpty(t, usage.logs[0].RequestID)
			require.Equal(t, usage.logs[0].RequestID, usage.commands[0].RequestID)
			if tc.name == "svg_confirmed_empty_not_identity" {
				require.False(t, identityHandback)
				observations := entries.FilterMessage("gateway.identity_intake_decision").All()
				require.Len(t, observations, 1)
				observation := observations[0].ContextMap()
				require.Equal(t, false, observation["handed_back"])
				require.Equal(t, "not_checked", observation["supply_outcome"])
				id := w.Header().Get("X-Client-Request-ID")
				require.NotEmpty(t, id)
				require.Equal(t, id, observation["client_request_id"])
				require.Equal(t, "client:"+id, usage.commands[0].RequestID)
			}
			require.Equal(t, wantAccount, usage.logs[0].AccountID)
			require.Equal(t, wantAccount, fields["account_id"])
			if tc.wantNative || tc.withAG {
				require.Equal(t, reasoningSystemModel, fields["upstream_model"])
			}
			require.Equal(t, 2, usage.logs[0].InputTokens)
			require.Equal(t, 3, usage.logs[0].OutputTokens)
		})
	}
}
