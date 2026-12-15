package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const malformedP0Frame = `data: {"response":{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL","content":{"parts":[{"functionCall":{"name":"write","args":{"path":"must-not-escape"}}}]}}]}}` + "\n\n"
const malformedP0ToolFrame = `data: {"response":{"candidates":[{"finishReason":"STOP","content":{"parts":[{"functionCall":{"name":"read","args":{"path":"safe.txt","nested":{"enabled":true},"limit":7}}}]}}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":4}}}` + "\n\n"
const malformedP0PartialFrame = `data: {"response":{"candidates":[{"content":{"parts":[{"functionCall":{"name":"read","args":{"path":"safe.txt"}}}]}}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":4}}}` + "\n\n"

func malformedP0Response(frames string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(frames))}
}

func TestMalformedP0StreamingOutputBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"claude", "chat", "responses"} {
		for _, prior := range []string{"none", "tool", "headers"} {
			t.Run(protocol+"/"+prior, func(t *testing.T) {
				svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, nil)
				c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", nil)
				frames := malformedP0Frame
				if prior == "tool" {
					frames = malformedP0PartialFrame + frames
				}
				if prior == "headers" {
					c.Writer.WriteHeaderNow()
				}
				var err error
				switch protocol {
				case "claude":
					_, err = svc.handleClaudeStreamingResponse(c, malformedP0Response(frames), time.Now(), "test-model")
				case "chat":
					_, err = svc.handleChatCompletionsStreamingFromAntigravity(c, malformedP0Response(frames), time.Now(), "test-model", true)
				case "responses":
					_, err = svc.handleResponsesStreamingFromAntigravity(c, malformedP0Response(frames), time.Now(), "test-model")
				}
				require.Error(t, err)
				var failover *UpstreamFailoverError
				if prior == "none" {
					require.ErrorAs(t, err, &failover)
					require.Equal(t, 1, failover.SameAccountRetryMax)
					require.True(t, failover.RequestScopedTransient)
					require.False(t, c.Writer.Written())
					require.Empty(t, rec.Body.String())
				} else {
					require.ErrorIs(t, err, antigravity.ErrMalformedFunctionCall)
					require.NotErrorAs(t, err, &failover)
					require.Contains(t, rec.Body.String(), "malformed_function_call")
					require.NotContains(t, rec.Body.String(), "must-not-escape")
					require.NotContains(t, rec.Body.String(), "message_stop")
					require.NotContains(t, rec.Body.String(), "response.completed")
					require.NotContains(t, rec.Body.String(), "[DONE]")
				}
			})
		}
	}
}

func TestMalformedP0ForwardRetryPreservesTools(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "nonstream", true: "stream"}[stream], func(t *testing.T) {
			up := &queuedHTTPUpstreamStub{responses: []*http.Response{malformedP0Response(malformedP0Frame), malformedP0Response(malformedP0ToolFrame)}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, up)
			acc := newAntigravityCompatAccount(AccountTypeOAuth)
			body := []byte(`{"model":"claude-sonnet-4-6","max_tokens":512,"stream":` + map[bool]string{false: "false", true: "true"}[stream] + `,"tools":[{"name":"read","description":"Read file","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"messages":[{"role":"user","content":"Use read on safe.txt"}]}`)
			c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
			result, err := svc.Forward(context.Background(), c, acc, body, false)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Nil(t, result)
			require.False(t, c.Writer.Written())
			// This second call represents the existing handler's single authorized retry.
			result, err = svc.Forward(context.Background(), c, acc, body, false)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 2, up.callCount)
			require.JSONEq(t, gjson.GetBytes(up.requestBodies[0], "request").Raw, gjson.GetBytes(up.requestBodies[1], "request").Raw)
			require.Equal(t, gjson.GetBytes(up.requestBodies[0], "model").String(), gjson.GetBytes(up.requestBodies[1], "model").String())
			require.Contains(t, string(up.requestBodies[1]), "functionDeclarations")
			require.NotContains(t, rec.Body.String(), "must-not-escape")
			if !stream {
				require.Equal(t, "tool_use", gjson.Get(rec.Body.String(), "stop_reason").String())
				require.Equal(t, "read", gjson.Get(rec.Body.String(), "content.0.name").String())
				require.Equal(t, "safe.txt", gjson.Get(rec.Body.String(), "content.0.input.path").String())
				require.Equal(t, int64(7), gjson.Get(rec.Body.String(), "content.0.input.limit").Int())
				require.True(t, gjson.Get(rec.Body.String(), "content.0.input.nested.enabled").Bool())
			} else {
				require.Contains(t, rec.Body.String(), "input_json_delta")
			}
		})
	}
}

func TestMalformedP0TerminalUsageAfterCommit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"claude", "responses", "chat"} {
		t.Run(protocol, func(t *testing.T) {
			terminal := strings.TrimSuffix(strings.TrimSpace(malformedP0Frame), `]}}`) + `],"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":40}}}` + "\n\n"
			up := &queuedHTTPUpstreamStub{responses: []*http.Response{malformedP0Response(malformedP0PartialFrame + terminal)}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, up)
			acc := newAntigravityCompatAccount(AccountTypeOAuth)
			body := []byte(`{"model":"claude-sonnet-4-6","stream":true,"max_tokens":512,"messages":[{"role":"user","content":"read safe.txt"}]}`)
			if protocol == "responses" {
				body = []byte(`{"model":"claude-sonnet-4-6","stream":true,"input":"read safe.txt"}`)
			}
			c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
			var result *ForwardResult
			var err error
			switch protocol {
			case "claude":
				result, err = svc.Forward(context.Background(), c, acc, body, false)
			case "responses":
				result, err = svc.ForwardAsResponses(context.Background(), c, acc, body, nil)
			case "chat":
				result, err = svc.ForwardAsChatCompletions(context.Background(), c, acc, body, nil)
			}
			require.ErrorIs(t, err, antigravity.ErrMalformedFunctionCall)
			var failover *UpstreamFailoverError
			require.NotErrorAs(t, err, &failover)
			require.NotNil(t, result)
			require.Equal(t, 120, result.Usage.InputTokens)
			require.Equal(t, 40, result.Usage.OutputTokens)
			require.Equal(t, 1, up.callCount)
			require.True(t, c.Writer.Written())
			require.Contains(t, rec.Body.String(), "malformed_function_call")
			require.NotContains(t, rec.Body.String(), "must-not-escape")
			require.NotContains(t, rec.Body.String(), "message_stop")
			require.NotContains(t, rec.Body.String(), "response.completed")
			require.NotContains(t, rec.Body.String(), "[DONE]")
		})
	}
}

func TestMalformedP0NoRecoveryAfterCommitOrCancellation(t *testing.T) {
	for _, boundary := range []string{"committed", "canceled", "headers"} {
		t.Run(boundary, func(t *testing.T) {
			c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/messages", nil)
			switch boundary {
			case "committed":
				MarkResponseCommitted(c)
			case "headers":
				c.Writer.WriteHeaderNow()
			case "canceled":
				ctx, cancel := context.WithCancel(c.Request.Context())
				cancel()
				c.Request = c.Request.WithContext(ctx)
			}
			err := antigravityMalformedRecoveryError(c)
			require.ErrorIs(t, err, antigravity.ErrMalformedFunctionCall)
			var failover *UpstreamFailoverError
			require.NotErrorAs(t, err, &failover)
		})
	}
}
