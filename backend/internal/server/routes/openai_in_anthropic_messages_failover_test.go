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
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type s2a015RoutePassthroughRepo struct {
	service.ErrorPassthroughRepository
	rules []*model.ErrorPassthroughRule
}

func (r *s2a015RoutePassthroughRepo) List(context.Context) ([]*model.ErrorPassthroughRule, error) {
	return r.rules, nil
}

type s2a015FailoverUpstream struct {
	compositeDispatchUpstream
	respondFn func(call int, accountID int64, req *http.Request) (*http.Response, error)
}

func (u *s2a015FailoverUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.record(req, accountID)
	call := len(u.snapshot())
	return u.respondFn(call, accountID, req)
}

func (u *s2a015FailoverUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, concurrency)
}

func s2a015SSEResp(reqID string, body io.ReadCloser) *http.Response {
	h := http.Header{"Content-Type": {"text/event-stream"}}
	if reqID != "" {
		h.Set("X-Request-Id", reqID)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: h, Body: body}
}

func TestV029OrdinaryAnthropicGroupOpenAIPreoutputFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		createdFailed = `data: {"type":"response.created","response":{"id":"resp_failed","object":"response","model":"gpt-6.2-sol","status":"in_progress","output":[]}}` + "\n\n"
		overloadErr   = "event: error\n" + `data: {"type":"error","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later.","headers":{"retry-after":"343"}}}` + "\n\n"
		winnerStream  = `data: {"type":"response.created","response":{"id":"resp_winner","object":"response","model":"gpt-6.2-sol","status":"in_progress","output":[]}}` + "\n\n" +
			`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"OK"}` + "\n\n" +
			`data: {"type":"response.completed","response":{"id":"resp_winner","object":"response","model":"gpt-6.2-sol","status":"completed","output":[],"usage":{"input_tokens":11,"output_tokens":5,"total_tokens":16}}}` + "\n\n"
	)

	makeOpenAIAccount := func(id int64, groupID int64, priority int, targetModel string) service.Account {
		return service.Account{
			ID:          id,
			Name:        "openai-oauth",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 2,
			Priority:    priority,
			GroupIDs:    []int64{groupID},
			AccountGroups: []service.AccountGroup{
				{AccountID: id, GroupID: groupID, Priority: priority},
			},
			Extra: map[string]any{"openai_anthropic_messages_enabled": true},
			Credentials: map[string]any{
				"access_token":  "fixture-oauth",
				"base_url":      "https://openai-bridge.invalid",
				"model_mapping": map[string]any{"claude-opus-4-8": targetModel},
			},
		}
	}

	runScenario := func(
		t *testing.T,
		accounts []service.Account,
		keepaliveSec int,
		maxSwitches int,
		passthrough *service.ErrorPassthroughService,
		respondFn func(call int, accountID int64, req *http.Request) (*http.Response, error),
	) (*httptest.ResponseRecorder, *s2a015FailoverUpstream, *v028BridgeUsage) {
		t.Helper()
		groupID := int64(6300)
		group := &service.Group{ID: groupID, Platform: service.PlatformAnthropic, Status: service.StatusActive, Hydrated: true, RateMultiplier: 1}
		user := &service.User{ID: 6303, Status: service.StatusActive, Concurrency: 2, Balance: 100}
		users := v028BridgeUserRepo{user: user}
		key := &service.APIKey{ID: 6304, GroupID: &groupID, Group: group, User: user, UserID: user.ID}
		repo := &compositeDispatchAccountRepo{accounts: accounts}
		groups := &compositeDispatchGroupRepo{group: group}

		cfg := &config.Config{RunMode: config.RunModeStandard}
		cfg.Gateway.MaxBodySize = 1 << 20
		cfg.Gateway.TextMaxBodySize = 1 << 20
		cfg.Gateway.MaxAccountSwitches = maxSwitches
		cfg.Gateway.StreamKeepaliveInterval = keepaliveSec
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true

		upstream := &s2a015FailoverUpstream{respondFn: respondFn}
		billing := service.NewBillingService(cfg, nil)
		cache := service.NewBillingCacheService(nil, users, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(cache.Stop)
		conc := service.NewConcurrencyService(&compositeDispatchConcurrencyCache{})
		deferred := &service.DeferredService{}
		usage := &v028BridgeUsage{}

		gateway := service.NewGatewayService(repo, groups, usage, nil, nil, nil, nil, nil, cfg, nil,
			conc, billing, nil, cache, nil, upstream, deferred, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		openai := service.NewOpenAIGatewayService(repo, usage, usage, users, nil, nil, nil, cfg, nil, nil,
			billing, nil, cache, upstream, deferred, nil, nil, nil, nil, nil, nil, nil)

		router := gin.New()
		RegisterGatewayRoutes(router, &handler.Handlers{
			Gateway:       handler.NewGatewayHandler(gateway, openai, nil, nil, nil, conc, cache, nil, &service.APIKeyService{}, nil, passthrough, nil, nil, cfg, nil),
			OpenAIGateway: handler.NewOpenAIGatewayHandler(openai, conc, cache, &service.APIKeyService{}, nil, passthrough, nil, nil, cfg),
			AsyncImage:    handler.NewAsyncImageHandler(nil, nil),
		}, servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			c.Set(string(servermiddleware.ContextKeyAPIKey), key)
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: user.ID, Concurrency: user.Concurrency})
			service.BindErrorPassthroughService(c, passthrough)
			c.Next()
		}), nil, nil, nil, nil, nil, cfg)

		// Multi-block user message bypasses S2A-020 single-block identity
		// pre-classification so the stub sequence directly tests pre-output failover.
		reqBody := `{"model":"claude-opus-4-8","max_tokens":64,"messages":[{"role":"user","content":[{"type":"text","text":"hello"},{"type":"text","text":"world"}]}],"stream":true}`
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec, upstream, usage
	}

	t.Run("PreOutputOverloadSwitchesToSecondOpenAIAccount", func(t *testing.T) {
		accounts := []service.Account{
			makeOpenAIAccount(6311, 6300, 1, "gpt-6.2-sol"),
			makeOpenAIAccount(6312, 6300, 2, "gpt-6.2-sol"),
		}
		rec, upstream, usage := runScenario(t, accounts, 0, 3, nil, func(call int, accountID int64, _ *http.Request) (*http.Response, error) {
			if call == 1 {
				return s2a015SSEResp("losing-attempt", io.NopCloser(strings.NewReader(createdFailed+overloadErr))), nil
			}
			return s2a015SSEResp("winning-attempt", io.NopCloser(strings.NewReader(winnerStream))), nil
		})
		got := upstream.snapshot()
		require.Len(t, got, 2)
		require.Equal(t, int64(6311), got[0].accountID)
		require.Equal(t, int64(6312), got[1].accountID)
		require.Equal(t, http.StatusOK, rec.Code)
		wire := rec.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: message_start\n"))
		require.Equal(t, 1, strings.Count(wire, "event: message_stop\n"))
		require.Contains(t, wire, "resp_winner")
		require.NotContains(t, wire, "resp_failed")
		require.Contains(t, wire, `"text":"OK"`)
		require.NotEqual(t, "losing-attempt", rec.Header().Get("X-Request-Id"))
		require.Len(t, usage.logs, 1)
		require.Equal(t, int64(6312), usage.logs[0].AccountID)
		require.Len(t, usage.commands, 1)
	})

	t.Run("KeepalivePingBeforeOverloadSwitchesAccount", func(t *testing.T) {
		accounts := []service.Account{
			makeOpenAIAccount(6321, 6300, 1, "gpt-6.2-sol"),
			makeOpenAIAccount(6322, 6300, 2, "gpt-6.2-sol"),
		}
		rec, upstream, usage := runScenario(t, accounts, 1, 3, nil, func(call int, accountID int64, _ *http.Request) (*http.Response, error) {
			if call == 1 {
				pr, pw := io.Pipe()
				go func() {
					_, _ = io.WriteString(pw, createdFailed)
					time.Sleep(1300 * time.Millisecond)
					_, _ = io.WriteString(pw, overloadErr)
					_ = pw.Close()
				}()
				return s2a015SSEResp("losing-ping", pr), nil
			}
			return s2a015SSEResp("winning-after-ping", io.NopCloser(strings.NewReader(winnerStream))), nil
		})
		got := upstream.snapshot()
		require.Len(t, got, 2, "body: %q", rec.Body.String())
		require.Equal(t, int64(6321), got[0].accountID)
		require.Equal(t, int64(6322), got[1].accountID)
		wire := rec.Body.String()
		require.Contains(t, wire, "event: ping\n")
		require.Equal(t, 1, strings.Count(wire, "event: message_start\n"))
		require.Equal(t, 1, strings.Count(wire, "event: message_stop\n"))
		require.Contains(t, wire, "resp_winner")
		require.NotContains(t, wire, "resp_failed")
		require.Contains(t, wire, `"text":"OK"`)
		require.Len(t, usage.logs, 1)
		require.Equal(t, int64(6322), usage.logs[0].AccountID)
		require.Len(t, usage.commands, 1)
	})

	t.Run("KeepalivePingThenExhaustedEndsWithSSEError", func(t *testing.T) {
		accounts := []service.Account{
			makeOpenAIAccount(6331, 6300, 1, "gpt-6.2-sol"),
		}
		rec, upstream, usage := runScenario(t, accounts, 1, 3, nil, func(call int, accountID int64, _ *http.Request) (*http.Response, error) {
			pr, pw := io.Pipe()
			go func() {
				_, _ = io.WriteString(pw, createdFailed)
				time.Sleep(1300 * time.Millisecond)
				_, _ = io.WriteString(pw, overloadErr)
				_ = pw.Close()
			}()
			return s2a015SSEResp("single-ping", pr), nil
		})
		got := upstream.snapshot()
		require.Len(t, got, 1, "single overloaded account with 343s retry-after must not be hammered")
		require.Empty(t, usage.logs)
		wire := rec.Body.String()
		require.Contains(t, wire, "event: ping\n")
		require.NotContains(t, wire, "message_start")
		require.Contains(t, wire, `"type":"error"`)
		for _, line := range strings.Split(wire, "\n") {
			require.False(t, strings.HasPrefix(line, "{"), "bare JSON must not follow SSE ping: %q", wire)
		}
	})

	t.Run("SingleOverloadedAccountExhaustedDoesNotHammer", func(t *testing.T) {
		accounts := []service.Account{
			makeOpenAIAccount(6341, 6300, 1, "gpt-6.2-sol"),
		}
		rec, upstream, usage := runScenario(t, accounts, 0, 3, nil, func(call int, accountID int64, _ *http.Request) (*http.Response, error) {
			return s2a015SSEResp("single-overload", io.NopCloser(strings.NewReader(createdFailed+overloadErr))), nil
		})
		got := upstream.snapshot()
		require.Len(t, got, 1, "exhausted OpenAI capacity-shed 503 must not re-open pool for single-account backoff")
		require.Empty(t, usage.logs)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "resp_failed")
	})

	t.Run("ExhaustedAppliesStreamFailedFramePassthroughRule", func(t *testing.T) {
		status := http.StatusTeapot
		rule := &model.ErrorPassthroughRule{
			ID: 1, Name: "frame rule", Enabled: true, Priority: 1,
			Keywords: []string{"rate_limit_exceeded"}, MatchMode: model.MatchModeAny,
			Platforms: []string{model.PlatformOpenAI}, ResponseCode: &status, PassthroughBody: true,
		}
		passthrough := service.NewErrorPassthroughService(&s2a015RoutePassthroughRepo{rules: []*model.ErrorPassthroughRule{rule}}, nil)
		acct := makeOpenAIAccount(6351, 6300, 1, "gpt-6.2-sol")
		acct.Type = service.AccountTypeAPIKey
		acct.Credentials["api_key"] = "fixture-openai"
		accounts := []service.Account{acct}
		failed := `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"rate_limit_exceeded","message":"Rate limit reached for gpt-6.2-sol"}}}` + "\n\n"
		rec, upstream, _ := runScenario(t, accounts, 0, 2, passthrough, func(call int, accountID int64, _ *http.Request) (*http.Response, error) {
			return s2a015SSEResp("rl-failed", io.NopCloser(strings.NewReader(createdFailed+failed))), nil
		})
		require.Len(t, upstream.snapshot(), 1)
		require.Equal(t, http.StatusTeapot, rec.Code, rec.Body.String())
		require.Equal(t, "Rate limit reached for gpt-6.2-sol", gjson.Get(rec.Body.String(), "error.message").String())
	})

	t.Run("MismatchedModelAccountSkippedDuringFailover", func(t *testing.T) {
		accounts := []service.Account{
			makeOpenAIAccount(6361, 6300, 1, "gpt-6.2-sol"),
			makeOpenAIAccount(6362, 6300, 2, "gpt-6.2-astra"),
			makeOpenAIAccount(6363, 6300, 3, "gpt-6.2-sol"),
		}
		rec, upstream, usage := runScenario(t, accounts, 0, 3, nil, func(call int, accountID int64, _ *http.Request) (*http.Response, error) {
			if accountID == 6361 {
				return s2a015SSEResp("losing-model", io.NopCloser(strings.NewReader(createdFailed+overloadErr))), nil
			}
			return s2a015SSEResp("winning-same-model", io.NopCloser(strings.NewReader(winnerStream))), nil
		})
		got := upstream.snapshot()
		require.Len(t, got, 2, "mismatched account 6362 must be skipped without upstream request")
		require.Equal(t, int64(6361), got[0].accountID)
		require.Equal(t, int64(6363), got[1].accountID)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"text":"OK"`)
		require.Len(t, usage.logs, 1)
		require.Equal(t, int64(6363), usage.logs[0].AccountID)
		require.NotNil(t, usage.logs[0].UpstreamModel)
		require.Equal(t, "gpt-6.2-sol", *usage.logs[0].UpstreamModel)
	})

	t.Run("MeteredFailedAttemptDoesNotReplayAndBillsOnce", func(t *testing.T) {
		accounts := []service.Account{
			makeOpenAIAccount(6371, 6300, 1, "gpt-6.2-sol"),
			makeOpenAIAccount(6372, 6300, 2, "gpt-6.2-sol"),
		}
		metered := `data: {"type":"response.failed","response":{"id":"resp_failed","status":"failed","error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded.","headers":{"retry-after":"343"}},"usage":{"input_tokens":11,"output_tokens":0}}}` + "\n\n"
		rec, upstream, usage := runScenario(t, accounts, 0, 3, nil, func(call int, accountID int64, _ *http.Request) (*http.Response, error) {
			return s2a015SSEResp("metered-failed", io.NopCloser(strings.NewReader(createdFailed+metered))), nil
		})
		got := upstream.snapshot()
		require.Len(t, got, 1, "metered failure must not replay onto account 6372")
		require.Contains(t, rec.Body.String(), "event: error\n")
		require.Len(t, usage.logs, 1)
		require.Equal(t, int64(6371), usage.logs[0].AccountID)
		require.Equal(t, 11, usage.logs[0].InputTokens)
	})
}
