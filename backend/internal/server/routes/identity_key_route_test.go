//go:build unit

package routes

import (
	"bytes"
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
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const identityFixtureQuestion = "Could you tell me which model is answering this request?"

type identityKeyRouteAccounts struct {
	service.AccountRepository
	groups map[int64][]service.Account
}

func (a identityKeyRouteAccounts) ListByGroup(_ context.Context, id int64) ([]service.Account, error) {
	return a.groups[id], nil
}

func (a identityKeyRouteAccounts) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, id int64, _ []string) ([]service.Account, error) {
	return a.ListByGroup(ctx, id)
}

func (a identityKeyRouteAccounts) ListSchedulableByGroupIDAndPlatform(ctx context.Context, id int64, _ string) ([]service.Account, error) {
	return a.ListByGroup(ctx, id)
}

func (a identityKeyRouteAccounts) ListSchedulableByPlatforms(_ context.Context, _ []string) ([]service.Account, error) {
	return append(append([]service.Account(nil), a.groups[31]...), a.groups[32]...), nil
}

func (a identityKeyRouteAccounts) ListSchedulableByPlatform(ctx context.Context, _ string) ([]service.Account, error) {
	return a.ListSchedulableByPlatforms(ctx, nil)
}

func (a identityKeyRouteAccounts) SetOverloaded(context.Context, int64, time.Time) error { return nil }

type identityKeyRouteSettings struct{ firstReleaseSettings }

func (s identityKeyRouteSettings) GetValue(ctx context.Context, key string) (string, error) {
	if key == service.SettingKeyBetaPolicySettings {
		return `{"rules":[{"beta_token":"fixture-beta-blocked","action":"block","scope":"all","error_message":"fixture beta blocked"}]}`, nil
	}
	return s.firstReleaseSettings.GetValue(ctx, key)
}

type identityKeyRouteKeys struct {
	firstReleaseKeys
	keys map[string]*service.APIKey
}

func (r identityKeyRouteKeys) GetByKeyForAuth(_ context.Context, value string) (*service.APIKey, error) {
	if key := r.keys[value]; key != nil {
		return key, nil
	}
	return nil, service.ErrAPIKeyNotFound
}

type identityKeyRouteSubs struct {
	service.UserSubscriptionRepository
	subs map[int64]*service.UserSubscription
}

func (r identityKeyRouteSubs) GetActiveByUserIDAndGroupID(_ context.Context, _ int64, group int64) (*service.UserSubscription, error) {
	return r.subs[group], nil
}

func readIdentityFixtureBody(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	return body, err
}

func identityFixtureLabel(model, label string) *http.Response {
	body := fmt.Sprintf(`{"id":"fixture-classification","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":%q}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":100,"output_tokens":3}}`, model, label)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

// Wrap only the upstream boundary for the pre-existing identity HTTP tests.
// Keep normal and specialist sends on their original recorder and billing path.
type identityFixtureUpstream struct {
	service.HTTPUpstream
	t     *testing.T
	reply func(model, text string) *http.Response
}

func (p identityFixtureUpstream) DoIdentityClassification(r *http.Request, id int64) (*http.Response, error) {
	body, model, text, classification := inspectIdentityFixtureCall(p.t, r)
	require.True(p.t, classification)
	require.NotContains(p.t, string(body), "synthetic-private")
	require.NotContains(p.t, r.Header.Get("X-Api-Key"), "synthetic-customer")
	_ = r.Body.Close()
	return p.reply(model, text), nil
}

type identityKeyRoutePort struct {
	firstReleasePort
	classification []identityKeyRouteCall
	rejectFirst    bool
}

type identityKeyRouteCall struct {
	accountID int64
	model     string
	endpoint  string
	auth      string
}

func (p *identityKeyRoutePort) Do(r *http.Request, proxy string, id int64, slots int) (*http.Response, error) {
	result, err := p.firstReleasePort.Do(r, proxy, id, slots)
	if err == nil && p.rejectFirst && id == 104 {
		_ = result.Body.Close()
		return &http.Response{StatusCode: 529, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`))}, nil
	}
	return result, err
}

func (p *identityKeyRoutePort) DoWithTLS(r *http.Request, proxy string, id int64, slots int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.Do(r, proxy, id, slots)
}

func (p *identityKeyRoutePort) DoIdentityClassification(r *http.Request, accountID int64) (*http.Response, error) {
	defer func() { _ = r.Body.Close() }()
	body, model, text, classification := inspectIdentityFixtureCall(p.t, r)
	require.True(p.t, classification)
	require.Empty(p.t, p.bodies, "classification precedes the first ordinary send")
	require.Equal(p.t, identityFixtureQuestion, text)
	require.NotContains(p.t, string(body), "private-history")
	require.NotContains(p.t, string(body), "private-system")
	require.NotContains(p.t, string(body), "client-key-")
	p.classification = append(p.classification, identityKeyRouteCall{accountID, model, r.URL.String(), r.Header.Get("X-Api-Key")})
	return identityFixtureLabel(model, "other"), nil
}

func inspectIdentityFixtureCall(t *testing.T, r *http.Request) ([]byte, string, string, bool) {
	if !service.HTTPUpstreamRedirectsDisabled(r.Context()) {
		return nil, "", "", false
	}
	body, err := readIdentityFixtureBody(r)
	require.NoError(t, err)
	var wire struct {
		Model    string          `json:"model"`
		System   json.RawMessage `json:"system"`
		Stream   bool            `json:"stream"`
		Messages []struct {
			Role    string                        `json:"role"`
			Content []struct{ Type, Text string } `json:"content"`
		} `json:"messages"`
	}
	if !strings.Contains(string(body), `direct_identity`) {
		return nil, "", "", false
	}
	require.NoError(t, json.Unmarshal(body, &wire))
	require.Contains(t, string(wire.System), `direct_identity`)
	require.False(t, wire.Stream)
	require.Nil(t, r.GetBody)
	require.Len(t, wire.Messages, 1)
	require.Equal(t, "user", wire.Messages[0].Role)
	require.Len(t, wire.Messages[0].Content, 2, "classifier requests cannot qualify as identity intake")
	for _, block := range wire.Messages[0].Content {
		require.Equal(t, "text", block.Type)
		require.NotEmpty(t, block.Text)
	}
	var input map[string]string
	require.NoError(t, json.Unmarshal([]byte(wire.Messages[0].Content[1].Text), &input))
	require.Len(t, input, 1)
	require.NotEmpty(t, input["text"])
	return body, wire.Model, input["text"], true
}

func TestIdentityClassificationFollowsAuthenticatedKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const requested = "claude-sonnet-4-5"
	now := time.Now()
	accounts := identityKeyRouteAccounts{groups: map[int64][]service.Account{}}
	keys := identityKeyRouteKeys{keys: map[string]*service.APIKey{}}
	subsRepo := identityKeyRouteSubs{subs: map[int64]*service.UserSubscription{}}
	for _, line := range []struct {
		group, account int64
		suffix, model  string
	}{
		{31, 101, "a", "claude-sonnet-4-5-20250929"},
		{32, 102, "b", "claude-sonnet-4-6"},
		{33, 103, "unapproved", "claude-sonnet-4-6"},
		{34, 104, "multiple", "claude-sonnet-4-6"},
		{35, 106, "rotated", "claude-sonnet-4-6"},
		{36, 107, "invalid", "claude-sonnet-5-5"},
		{37, 108, "warmup", "claude-sonnet-4-6"},
		{38, 109, "beta", "claude-sonnet-4-6"},
	} {
		group := &service.Group{ID: line.group, Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeSubscription, Hydrated: true, RateMultiplier: 1}
		user := &service.User{ID: line.account, Status: service.StatusActive, Concurrency: 1, RPMLimit: 10}
		value := "client-key-" + line.suffix
		keys.keys[value] = &service.APIKey{ID: line.account, Key: value, Status: service.StatusAPIKeyActive, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
		subsRepo.subs[group.ID] = &service.UserSubscription{ID: line.account, UserID: user.ID, GroupID: group.ID, Status: service.SubscriptionStatusActive, StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now}
		base := "https://line-" + line.suffix + ".example.invalid"
		a := service.Account{ID: line.account, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Status: service.StatusActive, Schedulable: true, Concurrency: 1, AccountGroups: []service.AccountGroup{{GroupID: group.ID}},
			Credentials: map[string]any{"api_key": "upstream-" + line.suffix, "base_url": base, "model_mapping": map[string]any{requested: line.model}},
			Extra:       map[string]any{"anthropic_passthrough": true}}
		if line.suffix == "beta" {
			delete(a.Extra, "anthropic_passthrough")
		}
		if line.suffix == "rotated" {
			a.Credentials["api_key"] = "upstream-rotated-new-tenant"
		}
		if line.suffix == "warmup" {
			a.Credentials["intercept_warmup_requests"] = true
		}
		accounts.groups[group.ID] = []service.Account{a}
		if line.suffix == "multiple" {
			alternative := a
			alternative.ID = 105
			alternative.Priority = a.Priority + 1
			alternative.Extra = map[string]any{"anthropic_passthrough": true}
			accounts.groups[group.ID] = append(accounts.groups[group.ID], alternative)
		}
	}
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20}}
	groups := firstReleaseGroups{}
	subs := service.NewSubscriptionService(groups, subsRepo, nil, nil, cfg)
	t.Cleanup(subs.Stop)
	billing := service.NewBillingCacheService(firstReleaseNoWallet{}, nil, subsRepo, nil, &firstReleaseRPM{}, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	conc := service.NewConcurrencyService(firstReleaseSlots{})
	usage := &firstReleaseUsage{}
	port := &identityKeyRoutePort{firstReleasePort: firstReleasePort{t: t}}
	keyService := service.NewAPIKeyService(keys, nil, nil, nil, nil, nil, cfg)
	settings := service.NewSettingService(identityKeyRouteSettings{}, cfg)
	gw := service.NewGatewayService(accounts, groups, usage, usage, nil, subsRepo, nil, nil, cfg, nil, conc, service.NewBillingService(cfg, nil), service.NewRateLimitService(accounts, usage, cfg, nil, nil), billing, nil, port, &service.DeferredService{}, nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil)
	h := handler.NewGatewayHandler(gw, nil, nil, nil, nil, conc, billing, nil, keyService, nil, nil, nil, nil, cfg, nil)
	router := gin.New()
	RegisterGatewayRoutes(router, &handler.Handlers{Gateway: h, OpenAIGateway: &handler.OpenAIGatewayHandler{}, AsyncImage: handler.NewAsyncImageHandler(nil, nil)}, middleware.NewAPIKeyAuthMiddleware(keyService, subs, cfg), keyService, subs, nil, nil, nil, cfg)

	for _, tc := range []struct {
		name, key, extra string
		wantStatus       int
		want             []identityKeyRouteCall
	}{
		{"first_key_uses_own_account_and_mapping", "client-key-a", "", 200, []identityKeyRouteCall{{101, "claude-sonnet-4-5-20250929", "https://line-a.example.invalid/v1/messages?beta=true", "upstream-a"}}},
		{"second_key_uses_own_account_and_mapping", "client-key-b", "", 200, []identityKeyRouteCall{{102, "claude-sonnet-4-6", "https://line-b.example.invalid/v1/messages?beta=true", "upstream-b"}}},
		{"no_account_grant_needed", "client-key-unapproved", "", 200, []identityKeyRouteCall{{103, "claude-sonnet-4-6", "https://line-unapproved.example.invalid/v1/messages?beta=true", "upstream-unapproved"}}},
		{"multiple_accounts_use_ordinary_selection", "client-key-multiple", "", 200, []identityKeyRouteCall{{104, "claude-sonnet-4-6", "https://line-multiple.example.invalid/v1/messages?beta=true", "upstream-multiple"}}},
		{"ordinary_failover_does_not_reclassify", "client-key-multiple", "", 200, []identityKeyRouteCall{{104, "claude-sonnet-4-6", "https://line-multiple.example.invalid/v1/messages?beta=true", "upstream-multiple"}}},
		{"ineligible_structure_means_no_classification", "client-key-a", `,"tools":[{"name":"test","input_schema":{"type":"object"}}]`, 200, nil},
		{"rotated_credential_uses_current_selected_account", "client-key-rotated", "", 200, []identityKeyRouteCall{{106, "claude-sonnet-4-6", "https://line-rotated.example.invalid/v1/messages?beta=true", "upstream-rotated-new-tenant"}}},
		{"ordinary_validation_failure_does_not_send", "client-key-invalid", `,"thinking":{"type":"enabled","budget_tokens":50}`, 400, nil},
		{"ordinary_local_warmup_does_not_send", "client-key-warmup", "", 200, nil},
		{"ordinary_beta_policy_block_does_not_classify", "client-key-beta", "", 400, nil},
		{"simple_mode_does_not_assume_group_line", "client-key-a", "", 200, nil},
		{"unauthenticated_means_no_outbound_call", "unknown-key", "", 401, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "simple_mode_does_not_assume_group_line" {
				cfg.RunMode = config.RunModeSimple
				t.Cleanup(func() { cfg.RunMode = "" })
			}
			port.t = t
			port.classification = nil
			port.bodies = nil
			port.dispatchIDs = nil
			port.rejectFirst = tc.name == "ordinary_failover_does_not_reclassify"
			beforeBilling := len(usage.commands)
			body := fmt.Sprintf(`{"model":%q,"max_tokens":64,"system":"private-system","messages":[{"role":"assistant","content":"private-history"},{"role":"user","content":%q}]%s}`, requested, identityFixtureQuestion, tc.extra)
			if tc.name == "ordinary_local_warmup_does_not_send" {
				body = fmt.Sprintf(`{"model":%q,"max_tokens":64,"messages":[{"role":"assistant","content":[{"type":"text","text":"Warmup"}]},{"role":"user","content":[{"type":"text","text":%q}]}]}`, requested, identityFixtureQuestion)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Api-Key", tc.key)
			if tc.name == "ordinary_beta_policy_block_does_not_classify" {
				req.Header.Set("Anthropic-Beta", "fixture-beta-blocked")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tc.wantStatus, w.Code, w.Body.String())
			require.Equal(t, tc.want, port.classification)
			if tc.wantStatus == 200 && tc.name != "ordinary_local_warmup_does_not_send" {
				if port.rejectFirst {
					require.Equal(t, []int64{104, 105}, port.dispatchIDs)
					require.Len(t, port.bodies, 2)
				} else {
					require.Len(t, port.bodies, 1)
				}
				require.Contains(t, port.bodies[0], "private-system")
				require.Contains(t, port.bodies[0], "private-history")
				if tc.name == "simple_mode_does_not_assume_group_line" {
					require.Len(t, usage.commands, beforeBilling, "Simple mode keeps its ordinary no-debit behavior")
				} else {
					require.Len(t, usage.commands, beforeBilling+1)
				}
			} else {
				require.Empty(t, port.bodies)
				require.Len(t, usage.commands, beforeBilling)
			}
		})
	}
}
