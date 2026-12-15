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
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const messagesPreoutputBody = `{"model":"gpt-6.2-astra","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":true}`
const messagesPreoutputOverload = "event: error\n" + `data: {"type":"error","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later.","headers":{"retry-after":"343"}}}` + "\n\n"

func messagesPreoutputCreated(id string) string {
	return fmt.Sprintf("data: {\"type\":\"response.created\",\"response\":{\"id\":%q,\"object\":\"response\",\"model\":\"gpt-6.2-astra\",\"status\":\"in_progress\",\"output\":[]}}\n\n", id)
}

func messagesPreoutputCompleted(id string, output int) string {
	return fmt.Sprintf("data: {\"type\":\"response.completed\",\"response\":{\"id\":%q,\"model\":\"gpt-6.2-astra\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":8,\"output_tokens\":%d}}}\n\n", id, output)
}

func TestOpenAIMessagesPreoutputOverload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	create := messagesPreoutputCreated("resp_failed")
	text := `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"OK"}` + "\n\n"
	newWriter := func() (*gin.Context, *httptest.ResponseRecorder) {
		r := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(r)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(messagesPreoutputBody))
		c.Request.Header.Set("Content-Type", "application/json")
		return c, r
	}
	upstream := func(id string, body io.ReadCloser) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {id}}, Body: body}
	}
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, RateLimit: config.RateLimitConfig{OverloadCooldownMinutes: 1}}
	account := &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-only"}}
	forward := func(c *gin.Context, service *OpenAIGatewayService, a *Account) (*OpenAIForwardResult, error) {
		return service.ForwardAsAnthropic(c.Request.Context(), c, a, []byte(messagesPreoutputBody), "", "")
	}

	t.Run("Handoff", func(t *testing.T) {
		repo := &messagesPreoutputCooldownRepo{}
		transport := &httpUpstreamRecorder{resp: upstream("losing-attempt", io.NopCloser(strings.NewReader(create+messagesPreoutputOverload)))}
		s := &OpenAIGatewayService{cfg: cfg, httpUpstream: transport, responseHeaderFilter: compileResponseHeaderFilter(cfg), rateLimitService: NewRateLimitService(repo, nil, cfg, nil, nil)}
		c, r := newWriter()
		size, before := c.Writer.Size(), time.Now()
		_, err := forward(c, s, account)
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover, "creation metadata alone must not close the retry window")
		require.Equal(t, http.StatusServiceUnavailable, failover.StatusCode)
		require.True(t, failover.ShouldRetryNextAccount())
		require.False(t, failover.RetryableOnSameAccount)
		require.Equal(t, size, c.Writer.Size())
		require.Empty(t, r.Body.String())
		require.Empty(t, r.Header().Get("X-Request-Id"))
		require.Equal(t, 1, repo.overloadCalls)
		require.InDelta(t, 343, repo.lastOverloadEnd.Sub(before).Seconds(), 2)

		mismatch := &Account{ID: 704, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-mismatch", "model_mapping": map[string]any{"gpt-6.2-astra": "gpt-6.2-sol"}}}
		transport.resp = upstream("mismatched-attempt", io.NopCloser(strings.NewReader(messagesPreoutputCreated("resp_mismatch")+text+messagesPreoutputCompleted("resp_mismatch", 1))))
		_, err = forward(c, s, mismatch)
		require.ErrorContains(t, err, "different upstream model")
		require.Empty(t, r.Body.String())

		winner := &Account{ID: 702, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-winner"}}
		transport.resp = upstream("winning-attempt", io.NopCloser(strings.NewReader(messagesPreoutputCreated("resp_winner")+text+messagesPreoutputCompleted("resp_winner", 1))))
		result, err := forward(c, s, winner)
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

	t.Run("Commits", func(t *testing.T) {
		for _, tc := range []struct{ name, content string }{
			{"text", text},
			{"tool", `data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"inspect"}}` + "\n\n"},
			{"thinking", `data: {"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning"}}` + "\n\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, r := newWriter()
				s := &OpenAIGatewayService{cfg: cfg, httpUpstream: &httpUpstreamRecorder{resp: upstream("committed", io.NopCloser(strings.NewReader(create+tc.content+messagesPreoutputOverload)))}}
				_, err := forward(c, s, account)
				require.Error(t, err)
				var failover *UpstreamFailoverError
				require.NotErrorAs(t, err, &failover)
				wire := r.Body.String()
				require.Equal(t, 1, strings.Count(wire, "event: message_start\n"))
				require.Equal(t, 1, strings.Count(wire, "event: error\n"))
				require.Contains(t, wire, "event: content_block_start\n")
				require.Less(t, strings.Index(wire, "event: message_start\n"), strings.Index(wire, "event: content_block_start\n"))
				require.Less(t, strings.Index(wire, "event: content_block_start\n"), strings.Index(wire, "event: error\n"))
			})
		}
	})

	t.Run("EmptyCompletion", func(t *testing.T) {
		c, r := newWriter()
		s := &OpenAIGatewayService{cfg: cfg, httpUpstream: &httpUpstreamRecorder{resp: upstream("empty", io.NopCloser(strings.NewReader(create+messagesPreoutputCompleted("resp_failed", 0))))}}
		result, err := forward(c, s, account)
		require.NoError(t, err)
		wire := r.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: message_start\n"))
		require.Equal(t, 1, strings.Count(wire, "event: message_stop\n"))
		require.Less(t, strings.Index(wire, "event: message_start\n"), strings.Index(wire, "event: message_stop\n"))
		require.NotContains(t, wire, "text_delta")
		require.Equal(t, 8, result.Usage.InputTokens)
		require.Zero(t, result.Usage.OutputTokens)
	})

	t.Run("ReviewBoundaries", func(t *testing.T) {
		messageOnly := `data: {"type":"response.failed","response":{"id":"resp_failed","status":"failed","error":{"message":"Selected model is at capacity","headers":{"retry-after":"343"}}}}` + "\n\n"
		metered := `data: {"type":"response.failed","response":{"id":"resp_failed","status":"failed","error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded.","headers":{"retry-after":"343"}},"usage":{"input_tokens":8,"output_tokens":0}}}` + "\n\n"
		for _, tc := range []struct {
			name, tail string
			switchable bool
		}{
			{"message-only-cooldown", messageOnly, true},
			{"metered-no-replay", metered, false},
			{"cancelled-still-cools", messagesPreoutputOverload, false},
			{"passthrough-rule", messagesPreoutputOverload, false},
			{"mixed-bridge-unchanged", messagesPreoutputOverload, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, r := newWriter()
				ctx := c.Request.Context()
				if tc.name == "cancelled-still-cools" {
					cancelled, cancel := context.WithCancel(ctx)
					cancel()
					ctx = cancelled
					c.Request = c.Request.WithContext(ctx)
				}
				if tc.name == "mixed-bridge-unchanged" {
					ctx = (OpenAIAnthropicMessagesTarget{billing: "gpt-6.2-astra", upstream: "gpt-6.2-astra"}).WithContext(ctx)
				}
				if tc.name == "passthrough-rule" {
					msg := "Configured overload response"
					BindErrorPassthroughService(c, &ErrorPassthroughService{localCache: []*cachedPassthroughRule{{
						ErrorPassthroughRule: &model.ErrorPassthroughRule{Enabled: true, MatchMode: model.MatchModeAny, Keywords: []string{"overloaded"}, CustomMessage: &msg, SkipMonitoring: true},
						lowerKeywords:        []string{"overloaded"},
					}}})
				}
				repo := &messagesPreoutputCooldownRepo{}
				s := &OpenAIGatewayService{cfg: cfg, httpUpstream: &httpUpstreamRecorder{resp: upstream("review", io.NopCloser(strings.NewReader(create+tc.tail)))}, rateLimitService: NewRateLimitService(repo, nil, cfg, nil, nil)}
				before := time.Now()
				result, err := s.ForwardAsAnthropic(ctx, c, account, []byte(messagesPreoutputBody), "", "")
				require.Error(t, err)
				var failover *UpstreamFailoverError
				if tc.switchable {
					require.ErrorAs(t, err, &failover)
					require.Empty(t, r.Body.String())
				} else {
					require.NotErrorAs(t, err, &failover)
				}
				require.Equal(t, 1, repo.overloadCalls)
				require.InDelta(t, 343, repo.lastOverloadEnd.Sub(before).Seconds(), 2)
				switch tc.name {
				case "metered-no-replay":
					require.Equal(t, 8, result.Usage.InputTokens)
				case "passthrough-rule":
					require.Contains(t, r.Body.String(), "Configured overload response")
					require.True(t, c.GetBool(OpsSkipPassthroughKey))
				case "cancelled-still-cools":
					require.Empty(t, r.Body.String())
				}
			})
		}
	})

	t.Run("LatePing", func(t *testing.T) {
		c, r := newWriter()
		ping := make(chan struct{}, 1)
		c.Writer = &messagesPreoutputPingWriter{ResponseWriter: c.Writer, recorder: r, ping: ping}
		pr, pw := io.Pipe()
		defer pr.Close()
		defer pw.Close()
		// A short fixture interval exercises the same branch without waiting two production ticks.
		keepaliveCfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize, StreamKeepaliveInterval: 1}}
		s := &OpenAIGatewayService{cfg: keepaliveCfg, httpUpstream: &httpUpstreamRecorder{resp: upstream("ping", pr)}}
		fixtureDone := make(chan error, 1)
		go func() {
			defer pw.Close()
			if _, err := io.WriteString(pw, create); err != nil {
				fixtureDone <- err
				return
			}
			tick := time.NewTicker(100 * time.Millisecond)
			defer tick.Stop()
			deadline := time.NewTimer(4 * time.Second)
			defer deadline.Stop()
			for {
				select {
				case <-ping:
					_, err := io.WriteString(pw, messagesPreoutputOverload)
					fixtureDone <- err
					return
				case <-tick.C:
					if _, err := io.WriteString(pw, ": upstream heartbeat\n\n"); err != nil {
						fixtureDone <- err
						return
					}
				case <-deadline.C:
					fixtureDone <- fmt.Errorf("upstream chatter suppressed the committed ping")
					return
				}
			}
		}()
		_, err := forward(c, s, account)
		require.NoError(t, <-fixtureDone)
		require.Error(t, err)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover)
		wire := r.Body.String()
		require.Contains(t, wire, "event: message_start\n")
		require.Equal(t, 1, strings.Count(wire, "event: ping\n"))
		require.Equal(t, 1, strings.Count(wire, "event: error\n"))
		require.Less(t, strings.Index(wire, "event: message_start\n"), strings.Index(wire, "event: ping\n"))
	})

	t.Run("UnchangedErrors", func(t *testing.T) {
		invalid := `data: {"type":"error","error":{"type":"invalid_request_error","message":"Invalid fixture input"}}` + "\n\n"
		for _, tc := range []struct {
			name, tail, platform string
			cancelled            bool
		}{
			{"nonretryable", invalid, PlatformOpenAI, false},
			{"missing-terminal", "", PlatformOpenAI, false},
			{"other-platform", messagesPreoutputOverload, PlatformDeepseek, false},
			{"cancelled", messagesPreoutputOverload, PlatformOpenAI, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, r := newWriter()
				if tc.cancelled {
					ctx, cancel := context.WithCancel(c.Request.Context())
					cancel()
					c.Request = c.Request.WithContext(ctx)
				}
				s := &OpenAIGatewayService{cfg: cfg}
				a := &Account{ID: 703, Type: AccountTypeAPIKey, Platform: tc.platform}
				resp := upstream("control", io.NopCloser(strings.NewReader(create+tc.tail)))
				_, err := s.handleAnthropicStreamingResponse(resp, c, a, "gpt-6.2-astra", "gpt-6.2-astra", "gpt-6.2-astra", time.Now(), true)
				require.Error(t, err)
				var failover *UpstreamFailoverError
				require.NotErrorAs(t, err, &failover)
				if !tc.cancelled {
					require.Contains(t, r.Body.String(), "event: message_start\n")
				}
			})
		}
	})
}

type messagesPreoutputCooldownRepo struct {
	AccountRepository
	overloadCalls   int
	lastOverloadEnd time.Time
}

func (r *messagesPreoutputCooldownRepo) SetOverloaded(_ context.Context, _ int64, until time.Time) error {
	r.overloadCalls++
	r.lastOverloadEnd = until
	return nil
}

type messagesPreoutputPingWriter struct {
	gin.ResponseWriter
	recorder *httptest.ResponseRecorder
	ping     chan struct{}
}

func (w *messagesPreoutputPingWriter) Flush() {
	w.ResponseWriter.Flush()
	if strings.Contains(w.recorder.Body.String(), "event: ping\n") {
		select {
		case w.ping <- struct{}{}:
		default:
		}
	}
}
