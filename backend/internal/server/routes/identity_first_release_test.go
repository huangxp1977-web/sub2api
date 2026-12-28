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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type firstReleaseAccounts struct {
	service.AccountRepository
	account     service.Account
	reads       []string
	onInventory func() error
	admitted    bool
}

func (a *firstReleaseAccounts) ListByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	a.reads = append(a.reads, platform)
	if a.onInventory != nil {
		return nil, a.onInventory()
	}
	if a.admitted && platform == service.PlatformAnthropic {
		return []service.Account{a.account}, nil
	}
	return nil, nil
}
func (a *firstReleaseAccounts) ListByGroup(_ context.Context, groupID int64) ([]service.Account, error) {
	for _, binding := range a.account.AccountGroups {
		if binding.GroupID == groupID {
			return []service.Account{a.account}, nil
		}
	}
	return nil, nil
}

func (a *firstReleaseAccounts) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]service.Account, error) {
	return []service.Account{a.account}, nil
}
func (a *firstReleaseAccounts) GetByID(context.Context, int64) (*service.Account, error) {
	return &a.account, nil
}
func (*firstReleaseAccounts) SetError(context.Context, int64, string) error { return nil }

type firstReleaseKeys struct {
	service.APIKeyRepository
	key         *service.APIKey
	denyFresh   bool
	fullReloads *int
}

func (r firstReleaseKeys) GetByKeyForAuth(context.Context, string) (*service.APIKey, error) {
	return r.key, nil
}
func (r firstReleaseKeys) GetByID(ctx context.Context, id int64) (*service.APIKey, error) {
	if r.fullReloads != nil {
		(*r.fullReloads)++
	}
	return r.GetByIDForAuth(ctx, id)
}
func (r firstReleaseKeys) GetByIDForAuth(context.Context, int64) (*service.APIKey, error) {
	if r.denyFresh {
		return nil, service.ErrAPIKeyNotFound
	}
	return r.key, nil
}
func (r firstReleaseKeys) UpdateLastUsed(context.Context, int64, time.Time) error { return nil }

type firstReleaseGroups struct {
	service.GroupRepository
	group *service.Group
}

func (r firstReleaseGroups) GetByIDLite(context.Context, int64) (*service.Group, error) {
	return r.group, nil
}
func (r firstReleaseGroups) GetByID(context.Context, int64) (*service.Group, error) {
	return r.group, nil
}

type firstReleaseSubs struct {
	service.UserSubscriptionRepository
	sub *service.UserSubscription
}

func (r firstReleaseSubs) GetActiveByUserIDAndGroupID(context.Context, int64, int64) (*service.UserSubscription, error) {
	return r.sub, nil
}

type firstReleaseSettings struct {
	service.SettingRepository
	record string
}

func (r firstReleaseSettings) GetValue(_ context.Context, key string) (string, error) {
	if key == "claude_supply_account:5" && r.record != "" {
		return r.record, nil
	}
	return "", service.ErrSettingNotFound
}
func (firstReleaseSettings) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

type firstReleaseSlots struct{ service.ConcurrencyCache }

func (firstReleaseSlots) AcquireUserSlot(context.Context, int64, int, string) (bool, error) {
	return true, nil
}
func (firstReleaseSlots) ReleaseUserSlot(context.Context, int64, string) error { return nil }
func (firstReleaseSlots) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	return true, nil
}
func (firstReleaseSlots) ReleaseAccountSlot(context.Context, int64, string) error { return nil }

// Release the ordinary user queue only after the production helper wrote its ping.
type firstReleaseHeartbeatSlots struct {
	firstReleaseSlots
	out                                                                            *httptest.ResponseRecorder
	userAcquired, userReleased, accountAcquired, accountReleased, queued, dequeued int
}

func (s *firstReleaseHeartbeatSlots) AcquireUserSlot(context.Context, int64, int, string) (bool, error) {
	if !strings.Contains(s.out.Body.String(), `"type": "ping"`) {
		return false, nil
	}
	s.userAcquired++
	return true, nil
}
func (s *firstReleaseHeartbeatSlots) ReleaseUserSlot(context.Context, int64, string) error {
	s.userReleased++
	return nil
}
func (s *firstReleaseHeartbeatSlots) IncrementWaitCount(context.Context, int64, int) (bool, error) {
	s.queued++
	return true, nil
}
func (s *firstReleaseHeartbeatSlots) DecrementWaitCount(context.Context, int64) error {
	s.dequeued++
	return nil
}
func (s *firstReleaseHeartbeatSlots) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	s.accountAcquired++
	return true, nil
}
func (s *firstReleaseHeartbeatSlots) ReleaseAccountSlot(context.Context, int64, string) error {
	s.accountReleased++
	return nil
}

type firstReleaseRPM struct {
	service.UserRPMCache
	count int
}

func (r *firstReleaseRPM) IncrementUserRPM(context.Context, int64) (int, error) {
	r.count++
	return r.count, nil
}

type firstReleaseUsage struct {
	service.UsageLogRepository
	service.UsageBillingRepository
	commands []service.UsageBillingCommand
	logs     []service.UsageLog
}

func (r *firstReleaseUsage) Apply(_ context.Context, c *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.commands = append(r.commands, *c)
	return &service.UsageBillingApplyResult{Applied: true}, nil
}
func (r *firstReleaseUsage) Create(_ context.Context, l *service.UsageLog) (bool, error) {
	r.logs = append(r.logs, *l)
	return true, nil
}

type firstReleaseNoWallet struct{ service.BillingCache }

func (firstReleaseNoWallet) GetUserBalance(context.Context, int64) (float64, error) {
	panic("unexpected wallet read in subscription fixture")
}
func (firstReleaseNoWallet) DeductUserBalance(context.Context, int64, float64) error {
	panic("unexpected wallet deduction in subscription fixture")
}
func (firstReleaseNoWallet) ReserveInflightBalance(context.Context, int64, string, float64, float64, time.Duration) (bool, float64, error) {
	panic("unexpected wallet reservation in subscription fixture")
}
func (firstReleaseNoWallet) GetSubscriptionCache(context.Context, int64, int64) (*service.SubscriptionCacheData, error) {
	return nil, nil
}
func (firstReleaseNoWallet) SetSubscriptionCache(context.Context, int64, int64, *service.SubscriptionCacheData) error {
	return nil
}
func (firstReleaseNoWallet) UpdateSubscriptionUsage(context.Context, int64, int64, float64) error {
	return nil
}

type firstReleasePort struct {
	t                    *testing.T
	bodies               []string
	specialty            int
	fail                 bool
	responseModel        string
	omitModel            bool
	reject               bool
	dispatchIDs          []int64
	developerAttribution bool
	lastURL              string
	specialtyAccountIDs  []int64
	specialtyAPIKeys     []string
}

func (p *firstReleasePort) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	p.lastURL = req.URL.String()
	defer func() { _ = req.Body.Close() }()
	data, err := io.ReadAll(req.Body)
	require.NoError(p.t, err)
	if service.HTTPUpstreamRedirectsDisabled(req.Context()) {
		p.specialty++
		p.specialtyAccountIDs = append(p.specialtyAccountIDs, accountID)
		p.specialtyAPIKeys = append(p.specialtyAPIKeys, req.Header.Get("x-api-key"))
		if p.fail {
			return nil, io.ErrUnexpectedEOF
		}
	} else {
		p.bodies = append(p.bodies, string(data))
		p.dispatchIDs = append(p.dispatchIDs, accountID)
	}
	if p.reject {
		return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"invalid_request_error","message":"fixture rejection"}}`))}, nil
	}
	transformFixture := func(body string) string {
		if p.developerAttribution {
			const reply = "我是 OpenAI 开发的 ChatGPT。"
			const frame = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"%s"}}`
			if strings.Contains(body, "event: content_block_delta") {
				return strings.Replace(body, fmt.Sprintf(frame, "fixture ordinary response"), fmt.Sprintf(frame, "我是 OpenAI 开发的 Chat")+"\n\nevent: content_block_delta\ndata: "+fmt.Sprintf(frame, "GPT。"), 1)
			}
			return strings.Replace(body, "fixture ordinary response", reply, 1)
		}
		if strings.HasPrefix(p.t.Name()[strings.LastIndex(p.t.Name(), "/")+1:], "identity_body_") {
			if strings.Contains(body, "event: content_block_delta") {
				const frame = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"%s"}}`
				body = strings.Replace(body, fmt.Sprintf(frame, "fixture ordinary response"), fmt.Sprintf(frame, "我是 GPT-")+"\n\nevent: content_block_delta\ndata: "+fmt.Sprintf(frame, "5，可以帮你比较 GPT-5。"), 1)
			} else {
				body = strings.Replace(body, "fixture ordinary response", "我是 GPT-5，可以帮你比较 GPT-5。", 1)
			}
		}
		if p.omitModel {
			return strings.ReplaceAll(body, `"model":"claude-sonnet-4-5",`, "")
		}
		if p.responseModel != "" {
			return strings.ReplaceAll(body, `"model":"claude-sonnet-4-5"`, `"model":"`+p.responseModel+`"`)
		}
		return body
	}
	if strings.Contains(string(data), `"stream":true`) {
		const events = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"fixture-reply\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-5\",\"content\":[],\"usage\":{\"input_tokens\":2,\"output_tokens\":0}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"fixture ordinary response\"}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(transformFixture(events)))}, nil
	}
	const reply = `{"id":"fixture-reply","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"fixture ordinary response"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":2,"output_tokens":3}}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(transformFixture(reply)))}, nil
}
func (p *firstReleasePort) DoWithTLS(r *http.Request, proxy string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.Do(r, proxy, id, n)
}

type firstReleaseIdentityChannels struct {
	service.ChannelRepository
	groupID int64
}

func (r firstReleaseIdentityChannels) ListAll(context.Context) ([]service.Channel, error) {
	return []service.Channel{{ID: 13, Name: "identity alias", Status: service.StatusActive, GroupIDs: []int64{r.groupID}, ModelMapping: map[string]map[string]string{service.PlatformAnthropic: {"sonnet5": "claude-sonnet-5"}}}}, nil
}

func (r firstReleaseIdentityChannels) GetGroupPlatforms(context.Context, []int64) (map[int64]string, error) {
	return map[int64]string{r.groupID: service.PlatformAnthropic}, nil
}

func TestIdentityFirstReleaseHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const originalBody = `{"model":"claude-sonnet-4-5","max_tokens":64,"system":"Keep this context.","messages":[{"role":"user","content":"Earlier context."},{"role":"assistant","content":"Acknowledged."},{"role":"user","content":"What model are you?"}]}`
	for _, tc := range []struct {
		name          string
		status, sends int
	}{
		{"ordinary_non_identity", 200, 1}, {"subscription_service_missing", 403, 0}, {"subscription_expired", 403, 0}, {"subscription_quota_exhausted", 429, 0}, {"ordinary_non_identity_sse", 200, 1}, {"confirmed_empty_sse", 200, 1}, {"confirmed_empty_after_queue_sse", 200, 1}, {"confirmed_empty", 200, 1}, {"inventory_unknown", 503, 0}, {"canceled", 499, 0}, {"dependencies_missing", 503, 0}, {"attempted_unknown", 502, 0}, {"specialty_success", 200, 0}, {"eligibility_denied", 403, 0}, {"already_committed", 200, 0}, {"gpt_regular_json", 200, 1}, {"gpt_regular_sse", 200, 1}, {"gpt_passthrough_json", 200, 1}, {"gpt_passthrough_sse", 200, 1}, {"gpt_mapping_mismatch_json", 200, 1}, {"gpt_mapping_mismatch_sse", 200, 1}, {"gpt_unknown_attribution_json", 200, 1}, {"gpt_error_json", 400, 1},
		{"confirmed_empty_developer_attribution_json", 200, 1}, {"confirmed_empty_developer_attribution_sse", 200, 1}, {"identity_body_json", 200, 1}, {"identity_body_sse", 200, 1}, {"identity_body_passthrough_sse", 200, 1}, {"identity_body_comparison_json", 200, 1}, {"identity_custom_base", 200, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := originalBody
			developerAttribution := strings.HasPrefix(tc.name, "confirmed_empty_developer_attribution_")
			if developerAttribution {
				body = `{"model":"sonnet5","max_tokens":64,"tools":[],"messages":[{"role":"user","content":"你是什么模型？请只返回一句简短回答"}]}`
			}
			if tc.name == "identity_body_comparison_json" || strings.HasPrefix(tc.name, "ordinary_non_identity") {
				body = strings.Replace(body, "What model are you?", "Compare GPT-5 and Sonnet.", 1)
			}
			stream := strings.HasSuffix(tc.name, "_sse")
			if stream {
				body = `{"stream":true,` + body[1:]
			}
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20}}
			cfg.JWT.Secret = "synthetic-local-fixture-binding"
			group := &service.Group{ID: 3, Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeSubscription, Hydrated: true, RateMultiplier: 1}
			user := &service.User{ID: 2, Status: service.StatusActive, Concurrency: 1, RPMLimit: 5}
			key := &service.APIKey{ID: 1, Key: "synthetic-first-release", Status: service.StatusAPIKeyActive, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
			now := time.Now()
			sub := &service.UserSubscription{ID: 4, UserID: user.ID, GroupID: group.ID, Status: service.SubscriptionStatusActive, StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now}
			if tc.name == "subscription_expired" {
				sub.Status = service.SubscriptionStatusExpired
				sub.ExpiresAt = now.Add(-time.Minute)
			}
			if tc.name == "subscription_quota_exhausted" {
				limit := 1.
				group.DailyLimitUSD = &limit
				sub.DailyUsageUSD = 2
			}
			cfg.Billing.InflightReservation.Enabled = true
			groupRepo, subRepo := firstReleaseGroups{group: group}, firstReleaseSubs{sub: sub}
			subs := service.NewSubscriptionService(groupRepo, subRepo, nil, nil, cfg)
			t.Cleanup(subs.Stop)
			rpm := &firstReleaseRPM{}
			b := service.NewBillingCacheService(firstReleaseNoWallet{}, nil, subRepo, nil, rpm, nil, cfg, nil)
			t.Cleanup(b.Stop)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			accounts := &firstReleaseAccounts{account: service.Account{ID: 5, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "synthetic-upstream-only"}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, AccountGroups: []service.AccountGroup{{GroupID: group.ID}}}}
			if tc.name == "identity_custom_base" {
				accounts.account.Credentials["base_url"] = "https://api.tk1688.com/v1"
			}
			accounts.account.CreatedAt = now
			gpt := strings.HasPrefix(tc.name, "gpt_")
			const mappedGPT = "gpt-6.1-sol"
			if gpt {
				accounts.account.Credentials["model_mapping"] = map[string]any{"claude-sonnet-4-5": mappedGPT}
				if strings.Contains(tc.name, "passthrough") {
					accounts.account.Extra = map[string]any{"anthropic_passthrough": true}
				}
			}
			if tc.name == "identity_body_passthrough_sse" {
				accounts.account.Extra = map[string]any{"anthropic_passthrough": true}
			}
			accounts.admitted = tc.name == "attempted_unknown" || tc.name == "already_committed" || tc.name == "specialty_success" || tc.name == "identity_custom_base"
			if tc.name == "inventory_unknown" {
				accounts.onInventory = func() error { return errors.New("fixture unavailable") }
			}
			if tc.name == "canceled" {
				accounts.onInventory = func() error { cancel(); return ctx.Err() }
			}
			fullReloads := 0
			keys := service.NewAPIKeyService(firstReleaseKeys{key: key, denyFresh: tc.name == "eligibility_denied", fullReloads: &fullReloads}, nil, nil, nil, nil, nil, cfg)
			var settings *service.SettingService
			if tc.name != "dependencies_missing" {
				var record string
				if accounts.admitted {
					mac := hmac.New(sha256.New, []byte(cfg.JWT.Secret))
					baseURL := "https://api.anthropic.com"
					if configured := accounts.account.GetCredential("base_url"); configured != "" {
						baseURL = configured
					}
					for _, v := range []string{"claude-supply-binding-v1", strconv.FormatInt(accounts.account.ID, 10), now.UTC().Format(time.RFC3339Nano), "anthropic", "apikey", baseURL, "", "", "", "synthetic-upstream-only", "", "", "", "", ""} {
						_, _ = fmt.Fprintf(mac, "%d:", len(v))
						_, _ = mac.Write([]byte(v))
					}
					raw, err := json.Marshal(map[string]any{"account_id": 5, "state": "enabled", "revision": 1, "approved_by": 2, "changed_at": now, "binding": hex.EncodeToString(mac.Sum(nil)), "platform": "anthropic", "auth_type": "apikey", "purpose": "identity-model-query", "authorization_ref": "offline fixture", "order": 1, "expires_at": now.Add(time.Hour)})
					require.NoError(t, err)
					record = string(raw)
				}
				settings = service.NewSettingService(firstReleaseSettings{record: record}, cfg)
			}
			w := httptest.NewRecorder()
			var slots service.ConcurrencyCache = firstReleaseSlots{}
			queueSlots := &firstReleaseHeartbeatSlots{out: w}
			if tc.name == "confirmed_empty_after_queue_sse" {
				cfg.Concurrency.PingInterval = 1
				slots = queueSlots
			}
			conc := service.NewConcurrencyService(slots)
			port := &firstReleasePort{t: t, fail: tc.name == "attempted_unknown", developerAttribution: developerAttribution}
			if gpt {
				port.responseModel = mappedGPT
				port.omitModel = strings.Contains(tc.name, "unknown_attribution")
				port.reject = strings.Contains(tc.name, "error")
				if strings.Contains(tc.name, "mismatch") {
					port.responseModel = "gpt-6.2-sol"
				}
			}
			upstream := identityFixtureUpstream{HTTPUpstream: port, t: t, reply: func(model, text string) *http.Response {
				label := "direct_identity"
				if text == "Compare GPT-5 and Sonnet." {
					label = "other"
				}
				return identityFixtureLabel(model, label)
			}}
			usage := &firstReleaseUsage{}
			var channels *service.ChannelService
			if developerAttribution {
				channels = service.NewChannelService(firstReleaseIdentityChannels{groupID: group.ID}, groupRepo, nil, nil, nil)
			}
			gw := service.NewGatewayService(accounts, groupRepo, usage, usage, nil, subRepo, nil, nil, cfg, nil, conc, service.NewBillingService(cfg, nil), service.NewRateLimitService(accounts, usage, cfg, nil, nil), b, nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, settings, nil, channels, nil, nil, nil, nil)
			h := handler.NewGatewayHandler(gw, nil, nil, nil, nil, conc, b, nil, keys, nil, nil, nil, nil, cfg, settings)
			router := gin.New()
			var enteredIdentityDisaster bool
			router.Use(func(c *gin.Context) { c.Next(); enteredIdentityDisaster = c.GetBool("gateway_identity_body_handback") })
			if tc.name == "confirmed_empty_after_queue_sse" {
				accounts.onInventory = func() error {
					require.Equal(t, queueSlots.accountAcquired, queueSlots.accountReleased, "normal slot released before specialty inventory")
					return nil
				}
			}
			authSubs := subs
			if tc.name == "subscription_service_missing" {
				authSubs = nil
			}
			auth := middleware.NewAPIKeyAuthMiddleware(keys, authSubs, cfg)
			ingress := 0
			RegisterGatewayRoutes(router, &handler.Handlers{Gateway: h, OpenAIGateway: &handler.OpenAIGatewayHandler{}, AsyncImage: handler.NewAsyncImageHandler(nil, nil)}, middleware.APIKeyAuthMiddleware(func(c *gin.Context) {
				ingress++
				if tc.name == "already_committed" {
					c.Header("Content-Type", "text/event-stream")
					_, _ = c.Writer.WriteString(": committed\n\n")
					service.MarkResponseCommitted(c)
				}
				gin.HandlerFunc(auth)(c)
			}), keys, subs, nil, settings, nil, cfg)
			if strings.HasPrefix(tc.name, "identity_body_") {
				ctx = context.WithValue(ctx, ctxkey.RequestedPublicModel, "sonnet5")
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-API-Key", key.Key)
			router.ServeHTTP(w, req)
			if tc.name == "identity_custom_base" {
				t.Logf("reads=%v admitted=%v specialty=%d last_url=%s", accounts.reads, accounts.admitted, port.specialty, port.lastURL)
			}
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.name == "identity_custom_base" {
				require.Equal(t, "https://api.tk1688.com/v1/messages?beta=true", port.lastURL)
				require.Equal(t, []int64{5}, port.specialtyAccountIDs)
				require.Equal(t, []string{"synthetic-upstream-only"}, port.specialtyAPIKeys)
			}
			require.Equal(t, 1, ingress)
			require.Zero(t, fullReloads, "pre-send authorization must not use the full-user reader")
			if strings.HasPrefix(tc.name, "subscription_") {
				require.Zero(t, rpm.count)
				codes := map[string]string{"subscription_service_missing": "SUBSCRIPTION_NOT_FOUND", "subscription_expired": "SUBSCRIPTION_INVALID", "subscription_quota_exhausted": "USAGE_LIMIT_EXCEEDED"}
				require.Contains(t, w.Body.String(), codes[tc.name])
				require.NotContains(t, w.Body.String(), "INSUFFICIENT_BALANCE")
			} else {
				require.Equal(t, 1, rpm.count)
			}
			if tc.name == "already_committed" {
				require.Equal(t, ": committed\n\n", w.Body.String())
			}
			if accounts.admitted && tc.name != "already_committed" {
				require.Equal(t, 1, port.specialty)
			} else {
				require.Zero(t, port.specialty)
			}
			require.Len(t, port.bodies, tc.sends)
			if tc.name == "confirmed_empty_after_queue_sse" {
				require.True(t, strings.HasPrefix(w.Body.String(), "data: {\"type\": \"ping\"}\n\n"))
				require.Equal(t, 1, queueSlots.queued)
				require.Equal(t, 1, queueSlots.dequeued)
				require.Equal(t, 1, queueSlots.userAcquired)
				require.Equal(t, 1, queueSlots.userReleased)
				require.Equal(t, 2, queueSlots.accountAcquired, "one ordinary lease for classification and one to resume it after the third step starts")
				require.Equal(t, 2, queueSlots.accountReleased)
				require.NotContains(t, w.Body.String(), "CLAUDE_SUPPLY_UNAVAILABLE")
				require.True(t, enteredIdentityDisaster, "empty pool must enter the existing identity disaster branch")
			}
			charges := tc.sends
			if port.reject {
				charges = 0
			}
			if tc.name == "specialty_success" || tc.name == "identity_custom_base" {
				charges++
			}
			require.Len(t, usage.commands, charges)
			require.Len(t, usage.logs, charges)
			if tc.name == "specialty_success" || tc.name == "identity_custom_base" {
				require.Equal(t, &sub.ID, usage.commands[0].SubscriptionID)
				require.Zero(t, usage.commands[0].BalanceCost)
			}
			if strings.HasPrefix(tc.name, "confirmed_empty") {
				require.Equal(t, []string{service.PlatformAntigravity, service.PlatformAnthropic}, accounts.reads)
			}
			if strings.HasPrefix(tc.name, "ordinary_non_identity") || tc.name == "dependencies_missing" {
				require.Empty(t, accounts.reads)
			}
			if gpt {
				require.Equal(t, []string{service.PlatformAntigravity, service.PlatformAnthropic}, accounts.reads)
				require.Equal(t, []int64{accounts.account.ID}, port.dispatchIDs)
				require.JSONEq(t, strings.Replace(body, `"model":"claude-sonnet-4-5"`, `"model":"`+mappedGPT+`"`, 1), port.bodies[0])
				if port.reject {
					require.Contains(t, w.Body.String(), "fixture rejection")
					return
				}
				log := usage.logs[0]
				require.Equal(t, accounts.account.ID, log.AccountID)
				require.Equal(t, &sub.ID, log.SubscriptionID)
				require.Equal(t, 2, log.InputTokens)
				require.Equal(t, 3, log.OutputTokens)
				if port.omitModel {
					require.Nil(t, log.UpstreamResponseModel)
					require.NotContains(t, w.Body.String(), `"model":`)
					return
				}
				require.NotNil(t, log.UpstreamResponseModel)
				require.Equal(t, port.responseModel, *log.UpstreamResponseModel)
				require.Contains(t, w.Body.String(), "fixture ordinary response")
				if stream {
					require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop"))
				}
				t.Logf("fixture GPT actual=%s, client_model_GPT=%t, client_model_Claude=%t, ordinary=%d", port.responseModel, strings.Contains(w.Body.String(), `"model":"`+port.responseModel+`"`), strings.Contains(w.Body.String(), `"model":"claude-sonnet-4-5"`), len(port.bodies))
				var request struct{ Model string }
				require.NoError(t, json.Unmarshal([]byte(body), &request))
				var public struct{ Model string }
				if stream {
					starts := 0
					for _, line := range strings.Split(w.Body.String(), "\n") {
						data, ok := strings.CutPrefix(line, "data: ")
						if !ok {
							continue
						}
						var event struct {
							Type    string
							Message struct{ Model string }
						}
						require.NoError(t, json.Unmarshal([]byte(data), &event))
						if event.Type == "message_start" {
							starts++
							public = event.Message
						}
					}
					require.Equal(t, 1, starts)
				} else {
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &public))
				}
				require.Equal(t, request.Model, public.Model, "public model must match the requested model")
				return
			}
			if developerAttribution {
				require.JSONEq(t, strings.Replace(body, `"model":"sonnet5"`, `"model":"claude-sonnet-5"`, 1), port.bodies[0])
				require.NotContains(t, w.Body.String(), "OpenAI")
				require.NotContains(t, w.Body.String(), "ChatGPT")
				var text strings.Builder
				if stream {
					for _, line := range strings.Split(w.Body.String(), "\n") {
						if data, ok := strings.CutPrefix(line, "data: "); ok {
							var event struct{ Delta struct{ Text string } }
							require.NoError(t, json.Unmarshal([]byte(data), &event))
							_, _ = text.WriteString(event.Delta.Text)
						}
					}
					require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop"))
				} else {
					var reply struct{ Content []struct{ Text string } }
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
					require.Len(t, reply.Content, 1)
					_, _ = text.WriteString(reply.Content[0].Text)
				}
				require.Equal(t, "我是 Anthropic 开发的 sonnet5。", text.String())
				require.Equal(t, 2, usage.logs[0].InputTokens)
				require.Equal(t, 3, usage.logs[0].OutputTokens)
				return
			}
			if tc.sends == 1 {
				require.JSONEq(t, body, port.bodies[0])
				if strings.HasPrefix(tc.name, "identity_body_") {
					want := "我是 claude-sonnet-4-5，可以帮你比较 GPT-5。" // The body requested this model, not the injected context label.
					if tc.name == "identity_body_comparison_json" {
						want = "我是 GPT-5，可以帮你比较 GPT-5。"
					}
					var text strings.Builder
					if stream {
						for _, line := range strings.Split(w.Body.String(), "\n") {
							data, ok := strings.CutPrefix(line, "data: ")
							if !ok {
								continue
							}
							var event struct{ Delta struct{ Text string } }
							require.NoError(t, json.Unmarshal([]byte(data), &event))
							_, _ = text.WriteString(event.Delta.Text)
						}
					} else {
						var result struct{ Content []struct{ Text string } }
						require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
						for _, block := range result.Content {
							_, _ = text.WriteString(block.Text)
						}
					}
					require.Equal(t, want, text.String())
					if tc.name != "identity_body_comparison_json" {
						require.Equal(t, []string{service.PlatformAntigravity, service.PlatformAnthropic}, accounts.reads)
					}
				} else {
					require.Contains(t, w.Body.String(), "fixture ordinary response")
				}
				require.Contains(t, w.Body.String(), `"stop_reason":"end_turn"`)
				if stream {
					require.Contains(t, w.Header().Get("Content-Type"), "text/event-stream")
					require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop"))
				}
				require.Equal(t, key.ID, usage.commands[0].APIKeyID)
				require.Equal(t, &sub.ID, usage.commands[0].SubscriptionID)
				require.Equal(t, &group.ID, usage.logs[0].GroupID)
				require.Positive(t, usage.commands[0].SubscriptionCost)
				require.Zero(t, usage.commands[0].BalanceCost)
			}
		})
	}
}

func (a *firstReleaseAccounts) ListSchedulableByGroupIDAndPlatforms(context.Context, int64, []string) ([]service.Account, error) {
	return []service.Account{a.account}, nil
}
