package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOwnGPTMessagesLocalStop(t *testing.T) {
	const model = "gpt-6.2-sol"
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name                  string
			stops                 []string
			chunks                []string
			text, reason, matched string
			invalid               bool
		}{
			{"literal across deltas", []string{"<END>"}, []string{"Hello <E", "ND>", "private tail"}, "Hello ", "stop_sequence", "<END>", false},
			{"partial suffix flush", []string{"<END>"}, []string{"Hello <E", "X <EN"}, "Hello <EX <EN", "end_turn", "", false},
			{"unicode", []string{"停🙂"}, []string{"保留停", "🙂隐藏"}, "保留", "stop_sequence", "停🙂", false},
			{"no stops", nil, []string{"Hello <END> tail"}, "Hello <END> tail", "end_turn", "", false},
			{"invalid", []string{""}, nil, "", "", "", true},
		} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, tc.name), func(t *testing.T) {
				b, err := json.Marshal(map[string]any{"model": "claude-opus-5-5", "max_tokens": 32, "messages": []map[string]string{{"role": "user", "content": "test"}}, "stream": stream, "stop_sequences": tc.stops})
				require.NoError(t, err)
				upstreamSSE := `data: {"type":"response.created","response":{"id":"resp_local_stop","model":"gpt-6.2-sol","status":"in_progress","output":[]}}` + "\n\n"
				for _, part := range tc.chunks {
					p, _ := json.Marshal(part)
					upstreamSSE += fmt.Sprintf(`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":%s}`, p) + "\n\n"
				}
				text, _ := json.Marshal(strings.Join(tc.chunks, ""))
				upstreamSSE += fmt.Sprintf(`data: {"type":"response.completed","response":{"id":"resp_local_stop","model":"gpt-6.2-sol","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%s}]}],"usage":{"input_tokens":7,"output_tokens":21}}}`, text) + "\n\n"
				transport := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(upstreamSSE))}}
				cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
				s := &OpenAIGatewayService{cfg: cfg, httpUpstream: transport}
				a := &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-only"}}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				c.Request.Header.Set("Content-Type", "application/json")
				ctx := (OpenAIAnthropicMessagesTarget{billing: model, upstream: model}).WithContext(c.Request.Context())
				c.Request = c.Request.WithContext(ctx)
				result, err := s.ForwardAsAnthropic(ctx, c, a, b, "", "")
				if tc.invalid {
					require.Error(t, err)
					require.Equal(t, 400, rec.Code)
					require.Nil(t, transport.lastReq)
					return
				}
				require.NoError(t, err)
				require.NotNil(t, transport.lastReq)
				require.Equal(t, 200, rec.Code)
				require.Equal(t, model, result.UpstreamModel)
				require.Equal(t, 21, result.Usage.OutputTokens)
				require.NotContains(t, string(transport.lastBody), `"stop"`)
				require.NotContains(t, string(transport.lastBody), `"stop_sequences"`)
				r := rec.Body.String()
				if !stream {
					require.Equal(t, tc.text, gjson.Get(r, "content.0.text").String())
					require.Equal(t, tc.reason, gjson.Get(r, "stop_reason").String())
					require.Equal(t, tc.matched, gjson.Get(r, "stop_sequence").String())
					require.EqualValues(t, 21, gjson.Get(r, "usage.output_tokens").Int())
					return
				}
				var out strings.Builder
				var reason, matched string
				var usage int64
				stops := 0
				for _, line := range strings.Split(r, "\n") {
					v, ok := strings.CutPrefix(line, "data: ")
					if !ok {
						continue
					}
					switch gjson.Get(v, "type").String() {
					case "content_block_delta":
						if gjson.Get(v, "delta.type").String() == "text_delta" {
							_, _ = out.WriteString(gjson.Get(v, "delta.text").String())
						}
					case "message_delta":
						reason = gjson.Get(v, "delta.stop_reason").String()
						matched = gjson.Get(v, "delta.stop_sequence").String()
						usage = gjson.Get(v, "usage.output_tokens").Int()
					case "message_stop":
						stops++
					}
				}
				require.Equal(t, tc.text, out.String())
				require.Equal(t, tc.reason, reason)
				require.Equal(t, tc.matched, matched)
				require.EqualValues(t, 21, usage)
				require.Equal(t, 1, stops)
			})
		}
	}
}
