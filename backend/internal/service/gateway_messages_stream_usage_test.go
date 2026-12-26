//go:build unit

package service

import (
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

func TestMessagesStreamUsageSources(t *testing.T) {
	const gpt = "gpt-6.2-sol"
	const request = `{"model":"claude-opus-5-5","max_tokens":64,"messages":[{"role":"user","content":"fixture"}],"stream":true}`
	for _, tc := range []struct {
		ending                                                string
		wantStart, wantInput, wantRead, wantWrite, wantOutput int
		wantErr                                               bool
	}{
		{"metered", 0, 41, 10, 4, 16, false},
		{"progressive", 0, 41, 10, 4, 16, false},
		{"partial", 0, 41, 10, 4, 19, false},
		{"missing-output", 0, 41, 10, 4, 16, false},
		{"missing-cache", 0, 41, 10, 4, 19, false},
		{"reported-zero", 0, 0, 0, 0, 0, false},
		{"reasoning-already-in-output", 0, 41, 10, 4, 19, false},
		{"missing", 0, 0, 0, 0, 0, false},
		{"interrupt", 0, 0, 0, 0, 0, true},
		{"cancelled", 0, 41, 10, 4, 16, true},
		{"canceled", 0, 41, 10, 4, 16, true},
	} {
		t.Run(tc.ending, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(request))
			c.Request.Header.Set("Content-Type", "application/json")
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
			emit := func(data string) string {
				return "data: " + data + "\n\n"
			}
			var fixture string
			fixture = emit(`{"type":"response.created","response":{"id":"resp_usage","model":"gpt-6.2-sol","status":"in_progress","output":[]}}`)
			fixture += emit(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"Hello"}`)
			upstreamUsage := `{"input_tokens":55,"output_tokens":16,"input_tokens_details":{"cached_tokens":10,"cache_write_tokens":4}}`
			if tc.ending != "metered" && tc.ending != "missing" && tc.ending != "interrupt" {
				fixture += emit(`{"type":"response.in_progress","response":{"id":"resp_usage","usage":` + upstreamUsage + `}}`)
			}
			if tc.ending != "interrupt" {
				extra := ""
				switch tc.ending {
				case "metered":
					extra = `,"usage":` + upstreamUsage
				case "partial":
					extra = `,"usage":{"output_tokens":19}`
				case "missing-output":
					extra = `,"usage":{"input_tokens":55,"input_tokens_details":{"cached_tokens":10,"cache_write_tokens":4}}`
				case "missing-cache":
					extra = `,"usage":{"input_tokens":55,"output_tokens":19}`
				case "reported-zero":
					extra = `,"usage":{"input_tokens":0,"output_tokens":0,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}`
				case "reasoning-already-in-output":
					extra = `,"usage":{"output_tokens":19,"total_tokens":74,"output_tokens_details":{"reasoning_tokens":7}}`
				}
				if tc.ending == "cancelled" || tc.ending == "canceled" {
					fixture += emit(`{"type":"response.` + tc.ending + `","response":{"id":"resp_usage","model":"gpt-6.2-sol","status":"cancelled","usage":` + upstreamUsage + `}}`)
				} else {
					fixture += emit(`{"type":"response.completed","response":{"id":"resp_usage","model":"gpt-6.2-sol","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Hello"}]}]` + extra + `}}`)
				}
			}
			transport := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(fixture))}}
			gotInput, gotRead, gotWrite, gotOutput := 0, 0, 0, 0
			var err error
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: transport}
			a := &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-only"}}
			ctx := (OpenAIAnthropicMessagesTarget{billing: gpt, upstream: gpt}).WithContext(c.Request.Context())
			result, e := svc.ForwardAsAnthropic(ctx, c, a, []byte(request), "", "")
			err = e
			if result != nil {
				u := result.Usage
				gotInput, gotRead, gotWrite, gotOutput = u.InputTokens-u.CacheReadInputTokens-u.CacheCreationInputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens, u.OutputTokens
			}
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, transport.requests, 1)
			var start, end gjson.Result
			stopped := 0
			text := ""
			for _, line := range strings.Split(rec.Body.String(), "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				event := gjson.Parse(data)
				switch event.Get("type").String() {
				case "message_start":
					start = event.Get("message.usage")
				case "message_delta":
					end = event.Get("usage")
				case "message_stop":
					stopped++
				case "content_block_delta":
					text += event.Get("delta.text").String()
				}
			}
			require.Equal(t, "Hello", text)
			require.True(t, start.Get("input_tokens").Exists())
			require.EqualValues(t, tc.wantStart, start.Get("input_tokens").Int())
			require.Equal(t, []int{tc.wantInput, tc.wantRead, tc.wantWrite, tc.wantOutput}, []int{gotInput, gotRead, gotWrite, gotOutput}, "metered hand-off")
			if tc.wantErr {
				require.Zero(t, stopped)
				require.False(t, end.Exists())
				if tc.ending == "cancelled" || tc.ending == "canceled" {
					require.Equal(t, 1, strings.Count(rec.Body.String(), "event: error"))
					require.NotContains(t, rec.Body.String(), "end_turn")
				}
				return
			}
			require.Equal(t, 1, stopped)
			if tc.ending == "missing" {
				require.JSONEq(t, `{"output_tokens":0}`, end.Raw, "keep the required SDK placeholder, without unknown input fields")
				return
			}
			require.EqualValues(t, tc.wantOutput, end.Get("output_tokens").Int())
			require.EqualValues(t, tc.wantRead, end.Get("cache_read_input_tokens").Int())
			require.EqualValues(t, tc.wantWrite, end.Get("cache_creation_input_tokens").Int())
			if tc.ending != "missing" {
				require.EqualValues(t, tc.wantInput, end.Get("input_tokens").Int())
			} else {
				require.False(t, end.Get("input_tokens").Exists())
			}
		})
	}
}
