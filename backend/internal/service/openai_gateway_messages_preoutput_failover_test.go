//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	s2a015MessagesBody     = `{"model":"gpt-6.2-sol","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":true}`
	s2a015OverloadEvent    = "event: error\n" + `data: {"type":"error","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later.","headers":{"retry-after":"343"}}}` + "\n\n"
	s2a015MessageOnlyEvent = `data: {"type":"response.failed","response":{"id":"resp_failed","status":"failed","error":{"message":"Selected model is at capacity","headers":{"retry-after":"343"}}}}` + "\n\n"
)

func s2a015Created(id string) string {
	return fmt.Sprintf("data: {\"type\":\"response.created\",\"response\":{\"id\":%q,\"object\":\"response\",\"model\":\"gpt-6.2-sol\",\"status\":\"in_progress\",\"output\":[]}}\n\n", id)
}

func s2a015Completed(id string, output int) string {
	return fmt.Sprintf("data: {\"type\":\"response.completed\",\"response\":{\"id\":%q,\"model\":\"gpt-6.2-sol\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":8,\"output_tokens\":%d}}}\n\n", id, output)
}

func TestOpenAIMessagesPreoutputOverload_S2A015Contract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	create := s2a015Created("resp_failed")
	textDelta := `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"OK"}` + "\n\n"

	newWriter := func() (*gin.Context, *httptest.ResponseRecorder) {
		r := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(r)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(s2a015MessagesBody))
		c.Request.Header.Set("Content-Type", "application/json")
		return c, r
	}
	upstreamResp := func(id string, body io.ReadCloser) *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {id}},
			Body:       body,
		}
	}
	cfg := &config.Config{
		Gateway:   config.GatewayConfig{MaxLineSize: defaultMaxLineSize},
		RateLimit: config.RateLimitConfig{OverloadCooldownMinutes: 1},
	}
	account := &Account{
		ID:          701,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "fixture-only"},
	}

	t.Run("Handoff", func(t *testing.T) {
		transport := &httpUpstreamRecorder{resp: upstreamResp("losing-attempt", io.NopCloser(strings.NewReader(create+s2a015OverloadEvent)))}
		s := &OpenAIGatewayService{cfg: cfg, httpUpstream: transport, responseHeaderFilter: compileResponseHeaderFilter(cfg)}
		c, r := newWriter()
		size := c.Writer.Size()

		_, err := s.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(s2a015MessagesBody), "", "")
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover, "creation metadata alone must not close the retry window")
		require.Equal(t, http.StatusServiceUnavailable, failover.StatusCode)
		require.True(t, failover.ShouldRetryNextAccount())
		require.False(t, failover.RetryableOnSameAccount, "343s retry-after exceeds same-account retry cap")
		require.True(t, failover.IsOpenAICapacityShed())
		require.Equal(t, size, c.Writer.Size())
		require.Empty(t, r.Body.String())
		require.Empty(t, r.Header().Get("X-Request-Id"))

		winner := &Account{ID: 702, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-winner"}}
		transport.resp = upstreamResp("winning-attempt", io.NopCloser(strings.NewReader(s2a015Created("resp_winner")+textDelta+s2a015Completed("resp_winner", 1))))
		result, err := s.ForwardAsAnthropic(c.Request.Context(), c, winner, []byte(s2a015MessagesBody), "", "")
		require.NoError(t, err)
		wire := r.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: message_start\n"))
		require.Equal(t, 1, strings.Count(wire, "event: message_stop\n"))
		require.Contains(t, wire, "resp_winner")
		require.NotContains(t, wire, "resp_failed")
		require.NotEqual(t, "losing-attempt", r.Header().Get("X-Request-Id"))
		require.Less(t, strings.Index(wire, "event: message_start\n"), strings.Index(wire, `"text":"OK"`))
		require.Less(t, strings.Index(wire, `"text":"OK"`), strings.Index(wire, "event: message_stop\n"))
		require.Equal(t, 8, result.Usage.InputTokens)
		require.Equal(t, 1, result.Usage.OutputTokens)
	})

	t.Run("MessageOnlyOverloadFailsOver", func(t *testing.T) {
		c, r := newWriter()
		s := &OpenAIGatewayService{
			cfg:                  cfg,
			httpUpstream:         &httpUpstreamRecorder{resp: upstreamResp("msg-only", io.NopCloser(strings.NewReader(create+s2a015MessageOnlyEvent)))},
			responseHeaderFilter: compileResponseHeaderFilter(cfg),
		}
		_, err := s.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(s2a015MessagesBody), "", "")
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.True(t, failover.ShouldRetryNextAccount())
		require.Empty(t, r.Body.String())
	})

	t.Run("MeteredNoReplay", func(t *testing.T) {
		metered := `data: {"type":"response.failed","response":{"id":"resp_failed","status":"failed","error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded.","headers":{"retry-after":"343"}},"usage":{"input_tokens":8,"output_tokens":0}}}` + "\n\n"
		c, r := newWriter()
		s := &OpenAIGatewayService{
			cfg:                  cfg,
			httpUpstream:         &httpUpstreamRecorder{resp: upstreamResp("metered", io.NopCloser(strings.NewReader(create+metered)))},
			responseHeaderFilter: compileResponseHeaderFilter(cfg),
		}
		result, err := s.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(s2a015MessagesBody), "", "")
		require.Error(t, err)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover, "metered failed response must not transparently replay")
		require.NotNil(t, result)
		require.Equal(t, 8, result.Usage.InputTokens)
		require.Contains(t, r.Body.String(), "event: error\n")
	})

	t.Run("CancelledNoReplay", func(t *testing.T) {
		c, r := newWriter()
		ctx, cancel := context.WithCancel(c.Request.Context())
		cancel()
		c.Request = c.Request.WithContext(ctx)

		repo := &s2a015AccountRepoStub{}
		s := &OpenAIGatewayService{
			cfg:                  cfg,
			httpUpstream:         &httpUpstreamRecorder{resp: upstreamResp("cancelled", io.NopCloser(strings.NewReader(create+s2a015OverloadEvent)))},
			responseHeaderFilter: compileResponseHeaderFilter(cfg),
			rateLimitService:     NewRateLimitService(repo, nil, cfg, nil, nil),
		}
		_, err := s.ForwardAsAnthropic(ctx, c, account, []byte(s2a015MessagesBody), "", "")
		require.Error(t, err)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover, "cancelled client must not receive a retryable failover error")
		require.Empty(t, r.Body.String())
	})

	t.Run("PostContentNoReplay", func(t *testing.T) {
		for _, tc := range []struct {
			name, content string
		}{
			{"text", textDelta},
			{
				"tool",
				`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"inspect"}}` + "\n\n" +
					`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{\"a\":1}"}` + "\n\n",
			},
			{
				"thinking",
				`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning"}}` + "\n\n" +
					`data: {"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"thinking..."}` + "\n\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, r := newWriter()
				s := &OpenAIGatewayService{
					cfg:                  cfg,
					httpUpstream:         &httpUpstreamRecorder{resp: upstreamResp("committed", io.NopCloser(strings.NewReader(create+tc.content+s2a015OverloadEvent)))},
					responseHeaderFilter: compileResponseHeaderFilter(cfg),
				}
				_, err := s.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(s2a015MessagesBody), "", "")
				require.Error(t, err)
				var failover *UpstreamFailoverError
				require.NotErrorAs(t, err, &failover)
				wire := r.Body.String()
				require.Equal(t, 1, strings.Count(wire, "event: message_start\n"))
				require.Equal(t, 1, strings.Count(wire, "event: error\n"))
				require.Less(t, strings.Index(wire, "event: message_start\n"), strings.Index(wire, "event: content_block_start\n"))
				require.Less(t, strings.Index(wire, "event: content_block_start\n"), strings.Index(wire, "event: error\n"))
			})
		}
	})

	t.Run("EmptyCompletion", func(t *testing.T) {
		c, r := newWriter()
		s := &OpenAIGatewayService{
			cfg:                  cfg,
			httpUpstream:         &httpUpstreamRecorder{resp: upstreamResp("empty", io.NopCloser(strings.NewReader(create+s2a015Completed("resp_failed", 0))))},
			responseHeaderFilter: compileResponseHeaderFilter(cfg),
		}
		result, err := s.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(s2a015MessagesBody), "", "")
		require.NoError(t, err)
		wire := r.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: message_start\n"))
		require.Equal(t, 1, strings.Count(wire, "event: message_stop\n"))
		require.Less(t, strings.Index(wire, "event: message_start\n"), strings.Index(wire, "event: message_stop\n"))
		require.Equal(t, 8, result.Usage.InputTokens)
		require.Zero(t, result.Usage.OutputTokens)
	})

	t.Run("NonRetryableUnchanged", func(t *testing.T) {
		invalid := `data: {"type":"error","error":{"type":"invalid_request_error","message":"Invalid fixture input"}}` + "\n\n"
		c, r := newWriter()
		s := &OpenAIGatewayService{cfg: cfg}
		resp := upstreamResp("control", io.NopCloser(strings.NewReader(create+invalid)))
		_, err := s.handleAnthropicStreamingResponse(resp, c, account, "gpt-6.2-sol", "gpt-6.2-sol", "gpt-6.2-sol", time.Now())
		require.Error(t, err)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover)
		require.Contains(t, r.Body.String(), "event: message_start\n")
		require.Contains(t, r.Body.String(), "event: error\n")
	})
}

type s2a015AccountRepoStub struct {
	AccountRepository
}

func (*s2a015AccountRepoStub) SetOverloaded(context.Context, int64, time.Time) error {
	return nil
}
