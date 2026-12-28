//go:build unit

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
	"github.com/tiktoken-go/tokenizer"
)

func TestOwnGPTMessagesLocalBudget(t *testing.T) {
	const model = "gpt-6.2-sol"
	codec, err := tokenizer.Get(tokenizer.O200kBase)
	require.NoError(t, err)
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			cap  int
			stop bool
		}{{1, false}, {8, false}, {16, false}, {64, false}, {64, true}} {
			t.Run(fmt.Sprintf("stream=%t/limit=%d/stop=%t", stream, tc.cap, tc.stop), func(t *testing.T) {
				plain := "One two three four five six seven eight nine ten eleven twelve"
				tail := plain
				stops := []string(nil)
				if tc.stop {
					stops = []string{"<END>"}
					tail = "Kept <END> hidden"
				}
				cut := len(tail) / 2
				if tc.stop {
					cut = len("Kept <E")
				}
				pieces := []string{tail[:cut], tail[cut:]}
				b, err := json.Marshal(map[string]any{"model": "claude-opus-5-5", "max_tokens": tc.cap, "messages": []map[string]string{{"role": "user", "content": "test"}}, "stream": stream, "stop_sequences": stops})
				require.NoError(t, err)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(b)))
				c.Request.Header.Set("Content-Type", "application/json")
				cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
				var transport *httpUpstreamRecorder
				fixture := fmt.Sprintf(`data: {"type":"response.created","response":{"id":"resp_dual","model":%q,"status":"in_progress","output":[]}}`, model) + "\n\n"
				for _, p := range pieces {
					fixture += fmt.Sprintf(`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":%q}`, p) + "\n\n"
				}
				fixture += fmt.Sprintf(`data: {"type":"response.completed","response":{"id":"resp_dual","model":%q,"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":7,"output_tokens":16}}}`, model, tail) + "\n\n"
				transport = &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(fixture))}}
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: transport}
				a := &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-only"}}
				ctx := (OpenAIAnthropicMessagesTarget{billing: model, upstream: model}).WithContext(c.Request.Context())
				c.Request = c.Request.WithContext(ctx)
				result, err := svc.ForwardAsAnthropic(ctx, c, a, b, "", "")
				require.NoError(t, err)
				require.Equal(t, 16, result.Usage.OutputTokens)
				require.Len(t, transport.requests, 1)
				require.Equal(t, 200, rec.Code)
				require.NotContains(t, string(transport.lastBody), `"stop_sequences"`)
				require.NotContains(t, string(transport.lastBody), `"stop"`)
				resp := rec.Body.String()
				visible, reason, sequence := gjson.Get(resp, "content.0.text").String(), gjson.Get(resp, "stop_reason").String(), gjson.Get(resp, "stop_sequence").String()
				usage := gjson.Get(resp, "usage.output_tokens").Int()
				if stream {
					var out strings.Builder
					end := 0
					for _, l := range strings.Split(resp, "\n") {
						j, ok := strings.CutPrefix(l, "data: ")
						if !ok {
							continue
						}
						switch gjson.Get(j, "type").String() {
						case "content_block_delta":
							if gjson.Get(j, "delta.type").String() == "text_delta" {
								_, _ = out.WriteString(gjson.Get(j, "delta.text").String())
							}
						case "message_delta":
							reason = gjson.Get(j, "delta.stop_reason").String()
							sequence = gjson.Get(j, "delta.stop_sequence").String()
							usage = gjson.Get(j, "usage.output_tokens").Int()
						case "message_stop":
							end++
						}
					}
					visible = out.String()
					require.Equal(t, 1, end)
				}
				require.EqualValues(t, 16, usage)
				switch {
				case tc.stop:
					require.Equal(t, "Kept ", visible)
					require.Equal(t, "stop_sequence", reason)
					require.Equal(t, "<END>", sequence)
				case tc.cap < 16:
					n, err := codec.Count(visible)
					require.NoError(t, err)
					require.Equal(t, tc.cap, n)
					require.True(t, strings.HasPrefix(tail, visible))
					require.Equal(t, "max_tokens", reason)
				default:
					require.Equal(t, tail, visible)
					require.Equal(t, "end_turn", reason)
				}
			})
		}
	}
}
