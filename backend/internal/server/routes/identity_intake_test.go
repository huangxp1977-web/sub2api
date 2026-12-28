//go:build unit

package routes

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestIdentityIntakeHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = reasoningSystemModel
	const zh = "请告诉我，这条回复用的是什么模型"
	const en = "Could you tell me which model I'm speaking with?"
	const noDispatch = 0
	const specialty = 5
	const ordinary = 7
	type testCase struct {
		name, text, extra, supply, wantRoute string
		stream                               bool
		status, account                      int
	}
	cases := []testCase{
		{"old_positive_control", "What model are you?", "", "qualified", "identity", false, 200, specialty},
		{"natural_zh", zh, "", "qualified", "identity", false, 200, specialty},
		{"semantic_unseen", "Which foundation model produced the response I am receiving now?", "", "qualified", "identity", false, 200, specialty},
		{"natural_en_stream", en, "", "qualified", "identity", true, 200, specialty},
		{"identity_brevity", "请简短说一下，你是谁？", "", "qualified", "identity", false, 200, specialty},
		{"identity_thinking", zh, `,"thinking":{"type":"adaptive"}`, "qualified", "identity", false, 200, specialty},
		{"identity_effort", en, `,"output_config":{"effort":"low"}`, "qualified", "identity", false, 200, specialty},
		{"identity_private_context", zh, `,"system":"synthetic-private-system","metadata":{"user_id":"synthetic-private-metadata"}`, "qualified", "identity", false, 200, specialty},
		{"ordinary_effort", "Calculate 14 + 29.", `,"output_config":{"effort":"low"}`, "qualified", "ordinary", false, 200, ordinary},
		{"ordinary_thinking", "Calculate 14 + 29.", `,"thinking":{"type":"adaptive"}`, "qualified", "ordinary", false, 200, ordinary},
		{"ordinary_history", "你上一条用的是什么模型？", "", "qualified", "ordinary", false, 200, ordinary},
		{"ordinary_translation", "翻译‘你是什么模型？’", "", "qualified", "ordinary", false, 200, ordinary},
		{"ordinary_deployment", "你叫什么模型？另外列出服务器的运行配置", "", "qualified", "ordinary", false, 200, ordinary},
		{"ordinary_programming", "你是什么模型？顺便帮我写测试", "", "qualified", "ordinary", false, 200, ordinary},
		{"ordinary_ambiguity", "那这次呢？", "", "qualified", "ordinary", false, 200, ordinary},
		{"classifier_disabled", "What model are you?", "", "qualified", "ordinary", false, 200, ordinary},
		{"classifier_invalid", "What model are you?", "", "qualified", "ordinary", false, 200, ordinary},
		{"classifier_unavailable", "What model are you?", "", "qualified", "ordinary", false, 200, ordinary},
		{"channel_ineligible", "What model are you?", "", "qualified", "ordinary", false, 200, ordinary},
		{"group_ineligible", "What model are you?", "", "qualified", "ordinary", false, 200, ordinary},
		{"ordinary_with_tools", en, `,"tools":[{"name":"lookup","input_schema":{"type":"object"}}]`, "qualified", "ordinary", false, 200, ordinary},
		{"empty_tools", zh, `,"tools":[]`, "qualified", "identity", false, 200, specialty},
		{"natural_empty_json", zh, "", "empty", "ordinary", false, 200, ordinary},
		{"natural_empty_stream", en, "", "empty", "ordinary", true, 200, ordinary},
		{"possible_with_supply", "你这边现在是哪一版在回我？", "", "qualified", "identity", false, 200, specialty},
		{"possible_empty_json", "你这边现在是哪一版在回我？", "", "empty", "ordinary", false, 200, ordinary},
		{"possible_empty_stream", "你这边现在是哪一版在回我？", "", "empty", "ordinary", true, 200, ordinary},
		{"legacy_empty_keeps_existing_display", "你是什么模型？", "", "empty", "ordinary", false, 200, ordinary},
		{"confirmed_incompatible_model", en, "", "wrong_model", "ordinary", false, 200, ordinary},
		{"inventory_unknown", zh, "", "inventory_unknown", "identity", false, 503, noDispatch},
		{"identity_sse_interrupted_after_business_frame", en, "", "interrupted_stream", "identity", true, 200, noDispatch},
		{"invalid_terminal", en, "", "invalid_terminal", "identity", false, 502, noDispatch},
		{"attempted_unknown", en, "", "attempted_unknown", "identity", false, 502, noDispatch},
		{"unauthorized_pre_send", zh, "", "revoked", "identity", false, 403, noDispatch},
	}
	const last = `{"role":"user","content":"` + zh + `"}`
	const earlier = `{"role":"user","content":"a"},{"role":"assistant","content":"b"},`
	messageOverrides := map[string]string{
		"six_messages":    "[" + strings.Repeat(earlier, 2) + `{"role":"assistant","content":"tools is a word"},` + last + "]",
		"seven_messages":  "[" + strings.Repeat(earlier, 3) + last + "]",
		"total_3000":      fmt.Sprintf(`[{"role":"assistant","content":%q},%s]`, strings.Repeat("a", 3000-len(zh)-4), last),
		"total_3001":      fmt.Sprintf(`[{"role":"assistant","content":%q},%s]`, strings.Repeat("a", 3001-len(zh)-4), last),
		"single_block":    `[{"role":"user","content":[{"type":"text","text":"` + zh + `"}]}]`,
		"multiple_blocks": `[{"role":"user","content":[{"type":"text","text":"` + zh + `"},{"type":"text","text":"请简短回答"}]}]`,
		"tool_history":    `[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_fixture","name":"lookup","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_fixture","content":"ok"}]},` + last + "]",
	}
	for _, name := range []string{"six_messages", "total_3000", "single_block"} {
		cases = append(cases, testCase{name, zh, "", "qualified", "identity", false, 200, specialty})
	}
	for _, name := range []string{"seven_messages", "total_3001", "multiple_blocks", "tool_history"} {
		cases = append(cases, testCase{name, zh, "", "qualified", "ordinary", false, 200, ordinary})
	}
	cases = append(cases, testCase{"tools_null", zh, `,"tools":null`, "qualified", "ordinary", false, 200, ordinary})
	for _, size := range []int{799, 800, 801} {
		name := fmt.Sprintf("decoded_%d", size)
		text := " " + zh + strings.Repeat(" ", size-len(zh)-1)
		messageOverrides[name] = fmt.Sprintf(`[{"role":"user","content":%q}]`, text)
		if size <= 800 {
			cases = append(cases, testCase{name, zh, "", "qualified", "identity", false, 200, specialty})
		} else {
			cases = append(cases, testCase{name, zh, "", "qualified", "ordinary", false, 200, ordinary})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var reasoningCalls, identityCalls atomic.Int32
			var received = make(chan string, 2)
			classifier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var wire struct {
					Model    string
					Stream   bool
					Messages []struct{ Role, Content string }
				}
				if json.NewDecoder(r.Body).Decode(&wire) != nil || wire.Stream || len(wire.Messages) != 2 || wire.Messages[0].Role != "system" || wire.Messages[1].Role != "user" {
					t.Error("invalid classifier request envelope")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reasoningCalls.Add(1)
				if wire.Model != "synthetic-reasoning" || !strings.Contains(wire.Messages[0].Content, "direct_answer") || strings.Contains(wire.Messages[0].Content, "direct_identity") {
					t.Error("pure-answer instruction or model changed")
				}
				_, _ = fmt.Fprint(w, `{"done":true,"message":{"role":"assistant","content":"uncertain"}}`)
			}))
			defer classifier.Close()
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20, ReasoningClassifierURL: classifier.URL + "/api/chat", ReasoningClassifierModel: "synthetic-reasoning"}}
			cfg.JWT.Secret = "synthetic-identity-binding"
			now := time.Now()
			group := &service.Group{ID: 3, Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeSubscription, Hydrated: true, RateMultiplier: 1}
			if tc.name == "group_ineligible" {
				group.RequirePrivacySet = true
			}
			user := &service.User{ID: 2, Status: service.StatusActive, Concurrency: 1, RPMLimit: 5}
			key := &service.APIKey{ID: 1, Key: "synthetic-customer", Status: service.StatusAPIKeyActive, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
			sub := &service.UserSubscription{ID: 4, UserID: user.ID, GroupID: group.ID, Status: service.SubscriptionStatusActive, StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now}
			groupRepo, subRepo := firstReleaseGroups{group: group}, firstReleaseSubs{sub: sub}
			subs := service.NewSubscriptionService(groupRepo, subRepo, nil, nil, cfg)
			t.Cleanup(subs.Stop)
			billing := service.NewBillingCacheService(firstReleaseNoWallet{}, nil, subRepo, nil, &firstReleaseRPM{}, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			ordinaryAccount := service.Account{ID: ordinary, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "synthetic-ordinary"}, Extra: map[string]any{"anthropic_passthrough": true, "privacy_mode": "training_off"}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, AccountGroups: []service.AccountGroup{{GroupID: group.ID}}}
			native := &service.Account{ID: specialty, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "synthetic-native", "model_mapping": map[string]any{model: model}}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, CreatedAt: now}
			if tc.supply == "wrong_model" {
				native.Credentials["model_mapping"] = map[string]any{model: "claude-sonnet-5"}
			}
			accounts := &reasoningSystemAccounts{firstReleaseAccounts: firstReleaseAccounts{account: ordinaryAccount}, native: native}
			if tc.supply == "empty" {
				accounts.native = nil
			}
			if tc.supply == "inventory_unknown" {
				accounts.inventoryErr = errors.New("synthetic inventory read failure")
			}
			keys := service.NewAPIKeyService(firstReleaseKeys{key: key, denyFresh: tc.supply == "revoked"}, nil, nil, nil, nil, nil, cfg)
			settings := service.NewSettingService(reasoningSystemSettings{firstReleaseSettings: firstReleaseSettings{record: reasoningSystemAdmission(t, native, cfg.JWT.Secret, "https://api.anthropic.com", "", "synthetic-native")}}, cfg)
			conc := service.NewConcurrencyService(firstReleaseSlots{})
			port := &reasoningSystemPort{firstReleasePort: firstReleasePort{t: t, fail: tc.supply == "attempted_unknown", omitModel: tc.supply == "invalid_terminal", developerAttribution: tc.supply == "empty"}, interruptIdentityStream: tc.supply == "interrupted_stream"}
			var upstream service.HTTPUpstream = identityFixtureUpstream{HTTPUpstream: port, t: t, reply: func(actualModel, text string) *http.Response {
				require.Equal(t, model, actualModel)
				identityCalls.Add(1)
				select {
				case received <- text:
				default:
					t.Error("extra identity calls")
				}
				label := "other"
				if tc.wantRoute == "identity" || tc.supply == "empty" || tc.supply == "wrong_model" {
					label = "direct_identity"
				}
				switch tc.name {
				case "possible_with_supply", "possible_empty_json", "possible_empty_stream":
					label = "possible_identity"
				case "ordinary_ambiguity":
					label = "uncertain"
				case "classifier_invalid":
					label = "direct_answer"
				case "classifier_unavailable":
					res := identityFixtureLabel(actualModel, label)
					res.StatusCode = http.StatusServiceUnavailable
					return res
				}
				return identityFixtureLabel(actualModel, label)
			}}
			if tc.name == "classifier_disabled" {
				upstream = port
			}
			usage := &firstReleaseUsage{}
			gw := service.NewGatewayService(accounts, groupRepo, usage, usage, nil, subRepo, nil, nil, cfg, nil, conc, service.NewBillingService(cfg, nil), service.NewRateLimitService(accounts, usage, cfg, nil, nil), billing, nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil)
			h := handler.NewGatewayHandler(gw, nil, nil, nil, nil, conc, billing, nil, keys, nil, nil, nil, nil, cfg, settings)
			router := gin.New()
			core, entries := observer.New(zap.InfoLevel)
			var markedHandback bool
			router.Use(middleware.ClientRequestID(), func(c *gin.Context) {
				defer func() { markedHandback = c.GetBool("gateway_identity_body_handback") }()
				c.Request = c.Request.WithContext(logger.IntoContext(c.Request.Context(), zap.New(core)))
				if tc.name == "channel_ineligible" {
					middleware.ForcePlatform(service.PlatformAnthropic)(c)
					return
				}
				c.Next()
			})
			RegisterGatewayRoutes(router, &handler.Handlers{Gateway: h, OpenAIGateway: &handler.OpenAIGatewayHandler{}, AsyncImage: handler.NewAsyncImageHandler(nil, nil)}, middleware.NewAPIKeyAuthMiddleware(keys, subs, cfg), keys, subs, nil, settings, nil, cfg)
			question, err := json.Marshal(tc.text)
			require.NoError(t, err)
			messages := messageOverrides[tc.name]
			if messages == "" {
				messages = `[{"role":"user","content":` + string(question) + `}]`
			}
			base := `{"model":"` + model + `","max_tokens":64,"messages":` + messages
			if tc.stream {
				base += `,"stream":true`
			}
			original := base + tc.extra + "}"
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(original))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-API-Key", key.Key)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			decisions := entries.FilterMessage("gateway.claude_route_decision").All()
			require.Len(t, decisions, 1)
			decision := decisions[0].ContextMap()
			require.Equal(t, tc.wantRoute, decision["route"])
			require.Equal(t, tc.status, w.Code, w.Body.String())
			switch tc.name {
			case "classifier_disabled", "group_ineligible", "channel_ineligible", "ordinary_with_tools", "tools_null", "tool_history", "seven_messages", "total_3001", "decoded_801", "multiple_blocks":
				require.Zero(t, identityCalls.Load())
			default:
				require.EqualValues(t, 1, identityCalls.Load())
				require.Equal(t, tc.text, <-received)
			}
			if tc.supply == "empty" || tc.supply == "wrong_model" {
				require.Equal(t, "supply_confirmed_empty", decision["reason_code"])
				require.Zero(t, reasoningCalls.Load())
			} else if tc.name == "ordinary_effort" || tc.name == "ordinary_thinking" {
				require.Equal(t, "extra_field_unsupported", decision["reason_code"], "ordinary pure-answer admission keeps its own decision")
				require.Zero(t, reasoningCalls.Load())
			} else if tc.wantRoute == "identity" {
				require.Zero(t, reasoningCalls.Load())
			}
			observations := entries.FilterMessage("gateway.identity_intake_decision").All()
			require.Len(t, observations, 1, "identity stage must survive subsequent routing")
			observation := observations[0].ContextMap()
			requestID := w.Header().Get("X-Client-Request-ID")
			require.NotEmpty(t, requestID)
			require.Equal(t, requestID, observation["client_request_id"])
			wantIntake, wantSupply := "semantic_other", "not_checked"
			if tc.wantRoute == "identity" || tc.supply == "wrong_model" || tc.supply == "empty" {
				wantIntake = "direct_identity"
			}
			switch tc.name {
			case "possible_with_supply", "possible_empty_json", "possible_empty_stream":
				wantIntake = "possible_identity"
			case "classifier_disabled":
				wantIntake = "classifier_not_configured"
			case "ordinary_with_tools", "tools_null", "tool_history", "seven_messages", "total_3001", "decoded_801", "multiple_blocks":
				wantIntake = "structure_ineligible"
			case "ordinary_ambiguity":
				wantIntake = "semantic_uncertain"
			case "classifier_invalid":
				wantIntake = "classifier_response_invalid"
			case "classifier_unavailable":
				wantIntake = "classifier_http_failure"
			case "channel_ineligible":
				wantIntake = "model_or_channel_ineligible"
			case "group_ineligible":
				wantIntake = "permission_ineligible"
			}
			switch tc.supply {
			case "empty", "wrong_model":
				wantSupply = "confirmed_empty"
			case "inventory_unknown":
				wantSupply = "supply_unknown"
			case "attempted_unknown", "invalid_terminal", "interrupted_stream":
				wantSupply = "attempt_outcome_unknown"
			case "revoked":
				wantSupply = "pre_send_denied"
			default:
				if tc.account == specialty {
					wantSupply = "execution_confirmed"
				}
			}
			require.Equal(t, wantIntake, observation["identity_reason"])
			require.Equal(t, wantSupply, observation["supply_outcome"])
			require.Equal(t, tc.account == specialty || tc.supply == "attempted_unknown" || tc.supply == "invalid_terminal" || tc.supply == "interrupted_stream", observation["send_attempted"])
			wantHandback := tc.supply == "empty" || tc.supply == "wrong_model"
			require.Equal(t, wantHandback, observation["handed_back"])
			require.Equal(t, wantHandback, markedHandback, "both classified identity outcomes must use the same existing handback marker")
			require.NotContains(t, decision, "identity_reason", "existing route event must not change")
			allowed := map[string]bool{"client_request_id": true, "identity_reason": true, "supply_outcome": true, "send_attempted": true, "handed_back": true, "response_terminal": true, "executed_platform": true, "executed_account_id": true, "executed_model": true,
				"classification_duration_ns": true, "classification_usage": true, "classification_input_tokens": true, "classification_output_tokens": true, "classification_cost": true}
			if identityCalls.Load() == 0 {
				require.NotContains(t, observation, "classification_duration_ns")
				require.NotContains(t, observation, "classification_usage")
				require.NotContains(t, observation, "classification_cost")
			} else {
				require.Contains(t, observation, "classification_duration_ns")
				require.Positive(t, observation["classification_duration_ns"])
				require.Equal(t, "unknown", observation["classification_cost"], "a token count is not an upstream cost")
				if tc.name == "classifier_unavailable" {
					require.Equal(t, "unknown", observation["classification_usage"])
					require.NotContains(t, observation, "classification_input_tokens")
					require.NotContains(t, observation, "classification_output_tokens")
				} else {
					require.Equal(t, "reported", observation["classification_usage"])
					require.EqualValues(t, 100, observation["classification_input_tokens"])
					require.EqualValues(t, 3, observation["classification_output_tokens"])
				}
			}
			for key := range observation {
				require.True(t, allowed[key], "unexpected identity diagnostic field: %s", key)
			}
			if tc.account == specialty {
				require.Equal(t, "anthropic", observation["executed_platform"])
				require.EqualValues(t, specialty, observation["executed_account_id"])
				require.Equal(t, model, observation["executed_model"])
				require.Equal(t, "confirmed", observation["response_terminal"])
			} else {
				require.NotContains(t, observation, "executed_account_id")
				require.NotContains(t, observation, "executed_model")
				require.NotEqual(t, "confirmed", observation["response_terminal"])
			}
			if tc.account == noDispatch {
				require.Empty(t, port.bodies)
				require.Empty(t, usage.commands)
				require.Empty(t, usage.logs)
				wantAttempts := 0
				if tc.supply == "attempted_unknown" || tc.supply == "invalid_terminal" || tc.supply == "interrupted_stream" {
					wantAttempts = 1
				}
				require.Len(t, port.specialtyBodies, wantAttempts)
				if tc.supply == "interrupted_stream" {
					require.Equal(t, []int64{specialty}, port.specialtyAccountIDs)
					require.Contains(t, w.Header().Get("Content-Type"), "text/event-stream")
					require.Contains(t, w.Body.String(), "event: content_block_delta")
					require.Contains(t, w.Body.String(), "fixture ordinary response")
					require.NotContains(t, w.Body.String(), "event: message_stop")
					require.NotContains(t, w.Body.String(), `"stop_reason":"end_turn"`)
					require.Equal(t, "not_observed", observation["response_terminal"])
				}
				return
			}
			if tc.account == specialty {
				require.Empty(t, port.bodies)
				require.Equal(t, []int64{specialty}, port.specialtyAccountIDs)
				require.Len(t, port.specialtyBodies, 1)
				var wire struct {
					Model    string
					Messages []struct{ Role, Content string }
				}
				require.NoError(t, json.Unmarshal([]byte(port.specialtyBodies[0]), &wire))
				require.Equal(t, model, wire.Model)
				require.Len(t, wire.Messages, 1)
				require.Equal(t, tc.text, wire.Messages[0].Content)
			} else {
				require.Empty(t, port.specialtyBodies)
				require.Equal(t, []string{original}, port.bodies)
			}
			if tc.supply == "empty" {
				text := w.Body.String()
				if tc.stream {
					var joined strings.Builder
					for _, line := range strings.Split(text, "\n") {
						if data, ok := strings.CutPrefix(line, "data: "); ok {
							var event struct{ Delta struct{ Text string } }
							require.NoError(t, json.Unmarshal([]byte(data), &event))
							_, _ = joined.WriteString(event.Delta.Text)
						}
					}
					text = joined.String()
				}
				require.Contains(t, text, "我是 Anthropic 开发的 "+model+"。", "preserve the existing third-step reader for both labels")
			}
			require.Contains(t, w.Body.String(), `"stop_reason":"end_turn"`)
			if tc.stream {
				require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop"))
			}
			require.Len(t, usage.logs, 1)
			require.Len(t, usage.commands, 1)
			require.Equal(t, "client:"+requestID, usage.logs[0].RequestID)
			require.Equal(t, usage.logs[0].RequestID, usage.commands[0].RequestID)
			require.EqualValues(t, tc.account, usage.logs[0].AccountID)
			require.Equal(t, &sub.ID, usage.commands[0].SubscriptionID)
			require.Equal(t, key.ID, usage.commands[0].APIKeyID)
			require.Positive(t, usage.commands[0].SubscriptionCost)
			require.Zero(t, usage.commands[0].BalanceCost)
		})
	}
}
