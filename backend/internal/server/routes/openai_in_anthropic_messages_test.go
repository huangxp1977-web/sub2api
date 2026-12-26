//go:build unit

package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type v028AnthropicBridgeUpstream struct {
	compositeDispatchUpstream
	responseModel string
}

type v028BridgeAccountRepo struct {
	*compositeDispatchAccountRepo
	revokeAfterSelection bool
	revokedRead          bool
}

func (r *v028BridgeAccountRepo) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	account, err := r.compositeDispatchAccountRepo.GetByID(ctx, id)
	if err == nil && account != nil && id == 6202 && r.revokeAfterSelection {
		r.revokedRead = true
		account.GroupIDs = []int64{6205}
		account.AccountGroups = []service.AccountGroup{{AccountID: id, GroupID: 6205}}
	}
	return account, err
}

type v028BridgeUsage struct {
	service.UsageLogRepository
	service.UsageBillingRepository
	logs     []service.UsageLog
	commands []service.UsageBillingCommand
}

func (r *v028BridgeUsage) Apply(_ context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.commands = append(r.commands, *cmd)
	return &service.UsageBillingApplyResult{Applied: true}, nil
}

type v028BridgeUserRepo struct {
	service.UserRepository
	user *service.User
}

func (r v028BridgeUserRepo) GetByID(context.Context, int64) (*service.User, error) {
	return r.user, nil
}

func (r *v028BridgeUsage) Create(_ context.Context, log *service.UsageLog) (bool, error) {
	r.logs = append(r.logs, *log)
	return true, nil
}

func (u *v028AnthropicBridgeUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.record(req, accountID)
	if (accountID == 6202 || accountID == 6206) && (req.URL.Path == "/v1/responses" || req.URL.Path == "/backend-api/codex/responses") {
		frames := `data: {"type":"response.created","response":{"id":"resp_target","model":"gpt-5.4","output":[]}}` + "\n\n" +
			`data: {"type":"response.completed","response":{"id":"resp_target","model":"gpt-5.4","status":"completed","output":[{"type":"message","id":"msg_target","role":"assistant","content":[{"type":"output_text","text":"from OpenAI"}]}],"usage":{"input_tokens":11,"output_tokens":5,"total_tokens":16}}}` + "\n\n"
		return compositeDispatchResponse("text/event-stream", strings.ReplaceAll(frames, "gpt-5.4", u.responseModel)), nil
	}
	if accountID == 6201 && req.URL.Path == "/v1/messages" {
		return compositeDispatchResponse("application/json", `{"id":"msg_native","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"from Anthropic"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"output_tokens":5}}`), nil
	}
	return u.respond(req), nil
}

func (u *v028AnthropicBridgeUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, concurrency)
}

func TestV028OrdinaryAnthropicGroupOpenAI(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, typ, model       string
		enabled, bound, stream bool
		wantAccount            int64
	}{
		{"api_key_json", service.AccountTypeAPIKey, "gpt-public", true, true, false, 6202},
		{"standard_balance_single_deduction", service.AccountTypeAPIKey, "gpt-public", true, true, false, 6202},
		{"requested_price_does_not_require_upstream_price", service.AccountTypeAPIKey, "gpt-public", true, true, false, 6202},
		{"channel_alias_resolves_before_account_model", service.AccountTypeAPIKey, "gpt-channel-public", true, true, false, 6202},
		{"channel_alias_ignores_unused_account_public_mapping_cooldown", service.AccountTypeAPIKey, "gpt-channel-public", true, true, false, 6202},
		{"oauth_sse", service.AccountTypeOAuth, "gpt-public", true, true, true, 6202},
		{"disabled_is_native", service.AccountTypeAPIKey, "claude-sonnet-4-5", false, true, false, 6201},
		{"unbound_is_native", service.AccountTypeAPIKey, "claude-sonnet-4-5", true, false, false, 6201},
		{"disabled_openai_alias_is_not_forwarded", service.AccountTypeAPIKey, "gpt-public", false, true, false, 0},
		{"unbound_openai_alias_is_not_forwarded", service.AccountTypeAPIKey, "gpt-public", true, false, false, 0},
		{"stale_binding_not_sent", service.AccountTypeAPIKey, "gpt-public", true, true, false, 0},
		{"stale_binding_reselects", service.AccountTypeAPIKey, "gpt-public", true, true, false, 6206},
		{"unsupported_field_rejected", service.AccountTypeAPIKey, "gpt-public", true, true, false, 0},
		{"api_key_excluded_from_oauth_only_group", service.AccountTypeAPIKey, "gpt-public", true, true, false, 0},
		{"oauth_allowed_in_oauth_only_group", service.AccountTypeOAuth, "gpt-public", true, true, true, 6202},
		{"production_claude_api_key", service.AccountTypeAPIKey, "claude-opus-4-8", true, true, false, 6202},
		{"production_claude_oauth_stream", service.AccountTypeOAuth, "claude-opus-4-8", true, true, true, 6202},
		{"production_claude_cooldown_api_key", service.AccountTypeAPIKey, "claude-opus-4-8", true, true, false, 0},
		{"production_claude_cooldown_oauth", service.AccountTypeOAuth, "claude-opus-4-8", true, true, true, 0},
		{"production_claude_cooldown_other_alias", service.AccountTypeAPIKey, "claude-sonnet-5", true, true, false, 6202},
		{"production_claude_disabled", service.AccountTypeAPIKey, "claude-opus-4-8", false, true, false, 0},
		{"production_claude_unbound", service.AccountTypeOAuth, "claude-opus-4-8", true, false, true, 0},
		{"unconfigured_claude_stays_native", service.AccountTypeAPIKey, "claude-sonnet-4-5", true, true, false, 6201},
		{"wildcard_only_bedrock_claude_not_converted", service.AccountTypeAPIKey, "us.anthropic.claude-sonnet-4-5-20250929-v1:0", true, true, false, 0},
		{"unconfigured_gpt_model_not_forwarded", service.AccountTypeAPIKey, "gpt-5.4", true, true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupID := int64(6200)
			group := &service.Group{ID: groupID, Platform: service.PlatformAnthropic, Status: service.StatusActive, Hydrated: true, RateMultiplier: 1, RequireOAuthOnly: strings.HasSuffix(tc.name, "oauth_only_group")}
			user := &service.User{ID: 6203, Status: service.StatusActive, Concurrency: 2, Balance: 100}
			users := v028BridgeUserRepo{user: user}
			key := &service.APIKey{ID: 6204, GroupID: &groupID, Group: group, User: user, UserID: user.ID}
			bridgeGroup := groupID
			if !tc.bound {
				bridgeGroup++
			}
			repo := &v028BridgeAccountRepo{revokeAfterSelection: strings.HasPrefix(tc.name, "stale_binding_"), compositeDispatchAccountRepo: &compositeDispatchAccountRepo{accounts: []service.Account{
				{ID: 6201, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 10,
					GroupIDs: []int64{groupID}, AccountGroups: []service.AccountGroup{{AccountID: 6201, GroupID: groupID, Priority: 10}},
					Credentials: map[string]any{"api_key": "fixture-anthropic", "model_mapping": map[string]any{"claude-sonnet-4-5": "claude-sonnet-4-5"}}},
				{ID: 6202, Platform: service.PlatformOpenAI, Type: tc.typ, Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 1,
					GroupIDs: []int64{bridgeGroup}, AccountGroups: []service.AccountGroup{{AccountID: 6202, GroupID: bridgeGroup, Priority: 1}},
					Extra:       map[string]any{"openai_anthropic_messages_enabled": tc.enabled},
					Credentials: map[string]any{"api_key": "fixture-openai", "access_token": "fixture-oauth", "base_url": "https://openai-bridge.invalid", "model_mapping": map[string]any{"gpt-public": "gpt-5.4"}}},
			}}}
			wantOpenAIModel := "gpt-5.4"
			productionAlias := strings.HasPrefix(tc.name, "production_claude_")
			if productionAlias {
				repo.accounts[1].Credentials["model_mapping"] = map[string]any{"claude-opus-4-8": "gpt-6.2-sol"}
				wantOpenAIModel = "gpt-6.2-sol"
			} else if tc.name == "unconfigured_gpt_model_not_forwarded" {
				delete(repo.accounts[1].Credentials, "model_mapping")
			} else if tc.name == "wildcard_only_bedrock_claude_not_converted" {
				repo.accounts[1].Credentials["model_mapping"] = map[string]any{"us.anthropic.claude-*": "gpt-5.4"}
			}
			if strings.HasPrefix(tc.name, "production_claude_cooldown_") {
				repo.accounts[1].Credentials["model_mapping"] = map[string]any{
					"claude-opus-4-8": "gpt-6.2-sol",
					"claude-sonnet-5": "gpt-5.4",
				}
				repo.accounts[1].Extra["model_rate_limits"] = map[string]any{
					"gpt-6.2-sol": map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
				}
				if tc.name == "production_claude_cooldown_other_alias" {
					wantOpenAIModel = "gpt-5.4"
				}
			}
			if tc.name == "stale_binding_reselects" {
				backup := repo.accounts[1]
				backup.ID = 6206
				backup.Priority = 2
				backup.AccountGroups = []service.AccountGroup{{AccountID: backup.ID, GroupID: groupID, Priority: 2}}
				repo.accounts = append(repo.accounts, backup)
			}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			if tc.name == "standard_balance_single_deduction" {
				cfg.RunMode = config.RunModeStandard
			}
			cfg.Gateway.MaxBodySize = 1 << 20
			cfg.Gateway.TextMaxBodySize = 1 << 20
			cfg.Gateway.MaxAccountSwitches = 1
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			groups := &compositeDispatchGroupRepo{group: group}
			var channel *service.ChannelService
			if tc.name == "requested_price_does_not_require_upstream_price" || strings.HasPrefix(tc.name, "channel_alias_") {
				rate := 0.000001
				ch := service.Channel{
					ID: 6270, Status: service.StatusActive, GroupIDs: []int64{groupID},
					RestrictModels: true, BillingModelSource: service.BillingModelSourceRequested,
					ModelPricing: []service.ChannelModelPricing{{
						Platform: service.PlatformAnthropic, Models: []string{tc.model}, InputPrice: &rate, OutputPrice: &rate,
					}},
				}
				if strings.HasPrefix(tc.name, "channel_alias_") {
					ch.ModelMapping = map[string]map[string]string{service.PlatformAnthropic: {tc.model: "gpt-channel-target"}}
					repo.accounts[1].Credentials["model_mapping"] = map[string]any{"gpt-channel-target": "gpt-5.4"}
					if tc.name == "channel_alias_ignores_unused_account_public_mapping_cooldown" {
						repo.accounts[1].Credentials["model_mapping"].(map[string]any)[tc.model] = "gpt-6.2-sol"
						repo.accounts[1].Extra["model_rate_limits"] = map[string]any{
							"gpt-6.2-sol": map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
						}
					}
				}
				channel = service.NewChannelService(&attemptPolicyChannelRepo{channels: []service.Channel{ch}, platforms: map[int64]string{groupID: service.PlatformAnthropic}}, nil, nil, nil, nil)
			}
			upstream := &v028AnthropicBridgeUpstream{responseModel: wantOpenAIModel}
			billing := service.NewBillingService(cfg, nil)
			cache := service.NewBillingCacheService(nil, users, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(cache.Stop)
			conc := service.NewConcurrencyService(&compositeDispatchConcurrencyCache{})
			deferred := &service.DeferredService{}
			usage := &v028BridgeUsage{}
			gateway := service.NewGatewayService(repo, groups, usage, nil, nil, nil, nil, nil, cfg, nil,
				conc, billing, nil, cache, nil, upstream, deferred, nil, nil, nil, nil, nil, nil, channel, nil, nil, nil, nil)
			openai := service.NewOpenAIGatewayService(repo, usage, usage, users, nil, nil, nil, cfg, nil, nil,
				billing, nil, cache, upstream, deferred, nil, nil, nil, channel, nil, nil, nil)
			router := gin.New()
			RegisterGatewayRoutes(router, &handler.Handlers{
				Gateway:       handler.NewGatewayHandler(gateway, openai, nil, nil, nil, conc, cache, nil, &service.APIKeyService{}, nil, nil, nil, nil, cfg, nil),
				OpenAIGateway: handler.NewOpenAIGatewayHandler(openai, conc, cache, &service.APIKeyService{}, nil, nil, nil, nil, cfg),
				AsyncImage:    handler.NewAsyncImageHandler(nil, nil),
			}, servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
				c.Set(string(servermiddleware.ContextKeyAPIKey), key)
				c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: user.ID, Concurrency: user.Concurrency})
				c.Next()
			}), nil, nil, nil, nil, nil, cfg)
			stream := "false"
			if tc.stream {
				stream = "true"
			}
			// Use a multi-block user message so this ordinary bridge test exercises
			// business forwarding directly without triggering S2A-020 single-block
			// identity pre-classification on the shared Codex upstream stub.
			requestBody := `{"model":"` + tc.model + `","max_tokens":64,"messages":[{"role":"user","content":[{"type":"text","text":"hello"},{"type":"text","text":"world"}]}],"stream":` + stream + `}`
			if tc.name == "unsupported_field_rejected" {
				requestBody = requestBody[:len(requestBody)-1] + `,"unsupported_example_parameter":{"required":true}}`
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(requestBody))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			got := upstream.snapshot()
			if tc.wantAccount == 0 {
				require.Empty(t, got)
				require.Empty(t, usage.logs)
				if tc.name == "stale_binding_not_sent" {
					require.True(t, repo.revokedRead, "dispatcher did not check current account state")
					require.GreaterOrEqual(t, rec.Code, http.StatusBadRequest, rec.Body.String())
				} else if tc.name == "unsupported_field_rejected" {
					require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
					require.Contains(t, rec.Body.String(), "unsupported_example_parameter")
				} else {
					require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
				}
				return
			}
			require.Len(t, got, 1, "HTTP %d: %s", rec.Code, rec.Body.String())
			require.Equal(t, tc.wantAccount, got[0].accountID)
			if tc.wantAccount == 6202 || tc.wantAccount == 6206 {
				wantPath := "/v1/responses"
				if tc.typ == service.AccountTypeOAuth {
					wantPath = "/backend-api/codex/responses"
				}
				require.Equal(t, wantPath, got[0].path)
				require.Equal(t, wantOpenAIModel, got[0].model)
				require.Len(t, usage.logs, 1)
				require.Equal(t, tc.wantAccount, usage.logs[0].AccountID)
				if productionAlias || channel != nil {
					require.Contains(t, rec.Body.String(), `"model":"`+tc.model+`"`)
					require.Equal(t, tc.model, usage.logs[0].RequestedModel)
					require.NotNil(t, usage.logs[0].UpstreamModel)
					require.Equal(t, wantOpenAIModel, *usage.logs[0].UpstreamModel)
				}
				require.Equal(t, 11, usage.logs[0].InputTokens)
				require.Equal(t, 5, usage.logs[0].OutputTokens)
				if cfg.RunMode == config.RunModeStandard {
					require.Len(t, usage.commands, 1)
					require.Equal(t, key.ID, usage.commands[0].APIKeyID)
					require.Equal(t, int64(6202), usage.commands[0].AccountID)
					require.Positive(t, usage.commands[0].BalanceCost)
				}
				if tc.stream {
					require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop"))
				} else {
					require.Contains(t, rec.Body.String(), "from OpenAI")
				}
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		})
	}
}
