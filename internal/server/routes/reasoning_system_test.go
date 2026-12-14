//go:build unit

package routes

import (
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
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const reasoningSystemModel = "claude-sonnet-4-5"

type reasoningSystemAccounts struct {
	firstReleaseAccounts // ordinary scheduling fixture
	native, ag           *service.Account
	inventoryErr         error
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
	specialtyBodies []string
}

func (p *reasoningSystemPort) Do(r *http.Request, proxy string, id int64, n int) (*http.Response, error) {
	if service.HTTPUpstreamRedirectsDisabled(r.Context()) {
		wire, err := io.ReadAll(r.Body)
		require.NoError(p.t, err)
		require.NoError(p.t, r.Body.Close())
		p.specialtyBodies = append(p.specialtyBodies, string(wire))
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
		resp.Body = io.NopCloser(strings.NewReader(wireStream))
		return resp, nil
	}
	return p.firstReleasePort.Do(r, proxy, id, n)
}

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
		wantNative, withAG, noNative, readError bool
	}{
		{name: "no_system", label: "direct_answer", wantNative: true},
		{name: "system_string", system: `"Reply in English. Give only the final answer."`, label: "direct_answer", wantNative: true},
		{name: "system_array_streaming", system: systemArray, label: "direct_answer", wantNative: true},
		{name: "compound_system_array_streaming", system: compoundSystemArray, label: "direct_answer", wantNative: true},
		{name: "system_cache_remains_ordinary", system: `[{"type":"text","text":"Answer in English.","cache_control":{"type":"ephemeral","ttl":"1h"}}]`},
		{name: "no_system_ag_keeps_priority", label: "direct_answer", withAG: true},
		{name: "tool_instruction", system: `[{"type":"text","text":"Answer in English."},{"type":"text","text":"Use the calculator tool before answering."}]`},
		{name: "code_instruction", system: `"Answer in English and write a Python program."`},
		{name: "unknown_instruction", system: `"Follow the office procedure."`},
		{name: "programming", system: systemArray, messages: `[{"role":"user","content":"Write a program to choose two even integers."}]`, label: "code_or_tool"},
		{name: "tool_continuation", system: systemArray, messages: toolHistory},
		{name: "svg_still_takes_precedence", system: `"Keep the layout simple."`, messages: `[{"role":"user","content":"Create a standalone SVG icon of a circle."}]`, wantNative: true},
		{name: "only_incompatible_ag", system: systemArray, label: "direct_answer", noNative: true},
		{name: "native_inventory_unknown", system: systemArray, label: "direct_answer", readError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var classifierCalls atomic.Int32
			classifier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				classifierCalls.Add(1)
				var wire struct {
					Messages []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil || len(wire.Messages) != 2 {
					t.Error("bad classifier envelope")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tc.label == "direct_answer" {
					var data map[string]string
					if err := json.Unmarshal([]byte(wire.Messages[1].Content), &data); err != nil || len(data) != 1 || data["text"] != task {
						t.Error("classifier must receive only the original user task as data")
					}
				}
				_, _ = fmt.Fprintf(w, `{"done":true,"message":{"role":"assistant","content":%q}}`, tc.label)
			}))
			defer classifier.Close()
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20, ReasoningClassifierURL: classifier.URL + "/api/chat", ReasoningClassifierModel: "synthetic-local"}}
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
			accounts := &reasoningSystemAccounts{firstReleaseAccounts: firstReleaseAccounts{account: ordinary}, native: native}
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
			usage := &firstReleaseUsage{}
			gw := service.NewGatewayService(accounts, groupRepo, usage, usage, nil, subRepo, nil, nil, cfg, nil, conc, service.NewBillingService(cfg, nil), service.NewRateLimitService(accounts, usage, cfg, nil, nil), billing, nil, port, &service.DeferredService{}, nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil)
			h := handler.NewGatewayHandler(gw, nil, nil, nil, nil, conc, billing, nil, keys, nil, nil, nil, nil, cfg, settings)
			router := gin.New()
			router.Use(middleware.ClientRequestID())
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
			original := base + `,"metadata":{"user_id":"synthetic-private"}}`
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(original))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-API-Key", key.Key)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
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
			if tc.label == "" {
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
			if tc.name == "svg_still_takes_precedence" {
				require.Equal(t, []string{service.PlatformAntigravity, service.PlatformAnthropic}, accounts.reads)
			} else if tc.wantNative && tc.system != "" || tc.noNative {
				require.Equal(t, []string{service.PlatformAnthropic}, accounts.reads)
			}
			require.Contains(t, w.Body.String(), "fixture ordinary response")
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
			require.Equal(t, wantAccount, usage.logs[0].AccountID)
			require.Equal(t, 2, usage.logs[0].InputTokens)
			require.Equal(t, 3, usage.logs[0].OutputTokens)
		})
	}
}
