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

func TestOwnCodexNativeMessagesOutputBudget(t *testing.T) {
	codec, err := tokenizer.Get(tokenizer.O200kBase)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, model, typ             string
		cap, wire, words, used, want int
		limited                      bool
		reason                       string
	}{
		{"one", "gpt-6.2-sol", AccountTypeOAuth, 1, 16, 12, 16, 1, true, "max_tokens"},
		{"eight-local-cut", "gpt-6.2-sol", AccountTypeOAuth, 8, 16, 11, 11, 8, false, "max_tokens"},
		{"eight-natural", "gpt-6.2-sol", AccountTypeOAuth, 8, 16, 5, 8, 5, false, "end_turn"},
		{"fifteen", "gpt-6.2-sol", AccountTypeOAuth, 15, 16, 16, 16, 15, true, "max_tokens"},
		{"sixteen", "gpt-6.2-sol", AccountTypeOAuth, 16, 16, 16, 16, 16, true, "max_tokens"},
		{"thirty-two", "gpt-6.2-sol", AccountTypeOAuth, 32, 32, 16, 32, 16, true, "max_tokens"},
		{"one-twenty-eight", "gpt-6.2-sol", AccountTypeOAuth, 128, 128, 111, 128, 111, true, "max_tokens"},
		{"thinking-exhausts-small-budget", "gpt-6.2-sol", AccountTypeOAuth, 8, 16, 0, 16, 0, true, "max_tokens"},
		{"large-natural-no-byte-cut", "gpt-6.2-sol", AccountTypeOAuth, 2000, 2000, 1500, 1500, 1500, false, "end_turn"},
		{"zero-unchanged", "gpt-6.2-sol", AccountTypeOAuth, 0, 0, 11, 11, 11, false, "end_turn"},
		// In v0.2.32 upstream preserves positive max_output_tokens on Codex OAuth
		// (default min 128 from AnthropicToResponses); only standard OAuth gpt-6.2-sol
		// uses our exact max(16, cap) native budget override.
		{"other-oauth-model-unchanged", "gpt-6.2-astra", AccountTypeOAuth, 64, 128, 11, 11, 11, false, "end_turn"},
		{"official-api-key-unchanged", "gpt-6.2-sol", AccountTypeAPIKey, 64, 128, 11, 11, 11, false, "end_turn"},
		{"pat-unchanged", "gpt-6.2-sol", AccountTypeOAuth, 64, 128, 11, 11, 11, false, "end_turn"},
		{"cancelled", "gpt-6.2-sol", AccountTypeOAuth, 8, 16, 11, 11, 8, false, "error"},
		{"canceled", "gpt-6.2-sol", AccountTypeOAuth, 8, 16, 11, 11, 8, false, "error"},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				text := strings.Repeat(" One", tc.words)
				fixture := `data: {"type":"response.created","response":{"id":"resp_cap","model":` + fmt.Sprintf("%q", tc.model) + `,"output":[]}}` + "\n\n"
				split := len(text) / 2
				for _, piece := range []string{text[:split], text[split:]} {
					if piece != "" {
						fixture += fmt.Sprintf(`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":%q}`+"\n\n", piece)
					}
				}
				terminalType, status, detail := "completed", "completed", ""
				if tc.limited {
					terminalType, status, detail = "incomplete", "incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`
				}
				if tc.reason == "error" {
					// Apply the authoritative event even if the snapshot is stale.
					terminalType, status = tc.name, "in_progress"
				}
				output := "[]"
				if tc.words > 0 {
					output = fmt.Sprintf(`[{"type":"message","content":[{"type":"output_text","text":%q}]}]`, text)
				}
				meter := fmt.Sprintf(`{"input_tokens":7,"output_tokens":%d,"output_tokens_details":{"reasoning_tokens":%d}}`, tc.used, tc.used-tc.words)
				ending := "\n\n"
				if tc.reason == "error" {
					fixture += `data: {"type":"response.in_progress","response":{"id":"resp_cap","usage":{"input_tokens":55,"input_tokens_details":{"cached_tokens":10,"cache_write_tokens":4}}}}` + "\n\n"
					meter = fmt.Sprintf(`{"output_tokens":%d}`, tc.used)
					if tc.name == "canceled" {
						ending = "" // exercise the unflushed termination frame at EOF
					}
				}
				fixture += fmt.Sprintf(`data: {"type":"response.%s","response":{"id":"resp_cap","model":%q,"status":%q,"output":%s,"usage":%s%s}}`+ending, terminalType, tc.model, status, output, meter, detail)
				tr := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(fixture))}}
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}, httpUpstream: tr}
				a := &Account{ID: 701, Platform: PlatformOpenAI, Type: tc.typ, Credentials: map[string]any{"access_token": "fixture-only", "api_key": "fixture-only"}}
				if tc.name == "pat-unchanged" {
					a.Credentials["auth_mode"] = OpenAIAuthModePersonalAccessToken
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				c.Request.Header.Set("Content-Type", "application/json")
				ctx := (OpenAIAnthropicMessagesTarget{billing: tc.model, upstream: tc.model}).WithContext(c.Request.Context())
				c.Request = c.Request.WithContext(ctx)
				b, err := json.Marshal(map[string]any{"model": "claude-opus-5-5", "max_tokens": tc.cap, "stream": stream, "messages": []map[string]string{{"role": "user", "content": "fixture"}}})
				require.NoError(t, err)
				result, err := svc.ForwardAsAnthropic(ctx, c, a, b, "", "")
				if tc.reason == "error" {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				require.Len(t, tr.requests, 1)
				require.NotNil(t, result)
				require.Equal(t, tc.used, result.Usage.OutputTokens)
				sent := gjson.GetBytes(tr.lastBody, "max_output_tokens")
				if tc.wire == 0 {
					require.False(t, sent.Exists())
				} else {
					require.True(t, sent.Exists())
					require.EqualValues(t, tc.wire, sent.Int())
				}
				require.False(t, gjson.GetBytes(tr.lastBody, "max_tokens").Exists())
				require.False(t, gjson.GetBytes(tr.lastBody, "max_completion_tokens").Exists())
				if tc.typ == AccountTypeOAuth {
					require.Contains(t, tr.lastReq.URL.Path, "/backend-api/codex/responses")
				} else {
					require.Equal(t, "api.openai.com", tr.lastReq.URL.Hostname())
				}
				raw := rec.Body.String()
				if tc.reason == "error" {
					require.Equal(t, 55, result.Usage.InputTokens)
					require.Equal(t, 10, result.Usage.CacheReadInputTokens)
					require.Equal(t, 4, result.Usage.CacheCreationInputTokens)
					if stream {
						require.Equal(t, 200, rec.Code)
						require.Equal(t, 1, strings.Count(raw, "event: error"))
						require.True(t, GatewayStreamTerminalErrorSent(c))
					} else {
						require.Equal(t, 502, rec.Code)
						require.Equal(t, "error", gjson.Get(raw, "type").String())
					}
					require.NotContains(t, raw, "max_tokens")
					require.NotContains(t, raw, "end_turn")
					require.NotContains(t, raw, "message_stop")
					return
				}
				require.Equal(t, 200, rec.Code)
				visible, reason, used := gjson.Get(raw, "content.0.text").String(), gjson.Get(raw, "stop_reason").String(), gjson.Get(raw, "usage.output_tokens").Int()
				if stream {
					var text strings.Builder
					ends := 0
					for _, line := range strings.Split(raw, "\n") {
						j, ok := strings.CutPrefix(line, "data: ")
						if !ok {
							continue
						}
						switch gjson.Get(j, "type").String() {
						case "content_block_delta":
							_, _ = text.WriteString(gjson.Get(j, "delta.text").String())
						case "message_delta":
							reason = gjson.Get(j, "delta.stop_reason").String()
							used = gjson.Get(j, "usage.output_tokens").Int()
						case "message_stop":
							ends++
						}
					}
					visible = text.String()
					require.Equal(t, 1, ends)
				}
				count, err := codec.Count(visible)
				require.NoError(t, err)
				require.Equal(t, tc.want, count)
				require.Equal(t, tc.reason, reason)
				require.EqualValues(t, tc.used, used)
			})
		}
	}
}

func TestOwnCodexNativeMessagesBudgetCredentialIsolation(t *testing.T) {
	parent := int64(1)
	for _, a := range []*Account{
		{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"auth_mode": OpenAIAuthModeAgentIdentity}},
		{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"auth_mode": OpenAIAuthModePersonalAccessToken}},
		{Platform: PlatformOpenAI, Type: AccountTypeOAuth, ParentAccountID: &parent},
		{Platform: PlatformOpenAI, Type: AccountTypeSetupToken},
	} {
		require.False(t, supportsNativeCodexMessagesBudget(a, "gpt-6.2-sol"))
	}
}
