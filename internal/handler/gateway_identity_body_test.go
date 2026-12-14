package handler

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestIdentityBodyOutputBoundaries(t *testing.T) {
	const prose = `{"type":"message","role":"assistant","content":[{"type":"text","text":"I am a Claude developer."}]}`
	if got := rewriteIdentityJSON(prose, "sonnet5"); got != prose {
		t.Errorf("unrelated prose changed: %s", got)
	}
	const gemini = `{"type":"message","role":"assistant","content":[{"type":"text","text":"我是 Gemini 2.5 Pro。这个例子提到 GPT-5。"}]}`
	if got := gjson.Get(rewriteIdentityJSON(gemini, "sonnet5"), "content.0.text").Str; got != "我是 sonnet5。这个例子提到 GPT-5。" {
		t.Errorf("explicit non-GPT model name not replaced: %q", got)
	}
}

func TestIdentityBodyDeveloperAttribution(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"我是 OpenAI 开发的 ChatGPT。", "我是 Anthropic 开发的 sonnet5。"},
		{"我是 openai\t开发的  ChatGPT。", "我是 Anthropic\t开发的  sonnet5。"},
		{"我是 OpenAI 开发的 ChatGPT，可以帮你比较 GPT-5。", "我是 Anthropic 开发的 sonnet5，可以帮你比较 GPT-5。"},
		{"我是 GPT-5，可以帮你比较 GPT-5。", "我是 sonnet5，可以帮你比较 GPT-5。"},
		{"关于“我是 OpenAI 开发的 ChatGPT。”这句话", "关于“我是 OpenAI 开发的 ChatGPT。”这句话"},
		{"我是 OpenAI。", "我是 OpenAI。"},
		{"我是 OpenAIResearch 开发的 ChatGPT。", "我是 OpenAIResearch 开发的 ChatGPT。"},
		{"我是 OpenAI 开发的 ChatGPT.com 的管理员。", "我是 OpenAI 开发的 ChatGPT.com 的管理员。"},
		{"我是 OpenAI 开发的 ChatGPT. More text.", "我是 Anthropic 开发的 sonnet5. More text."},
		{"我是 OpenAI 开发的 ChatGPT 工具的维护者。", "我是 OpenAI 开发的 ChatGPT 工具的维护者。"},
	} {
		body := fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"text","text":%q}]}`, tt.input)
		if got := gjson.Get(rewriteIdentityJSON(body, "sonnet5"), "content.0.text").Str; got != tt.want {
			t.Errorf("rewrite %q = %q, want %q", tt.input, got, tt.want)
		}
	}
	for _, body := range []string{
		`{"type":"message","role":"assistant","content":[{"type":"tool_use","input":{"text":"我是 OpenAI 开发的 ChatGPT。"}}]}`,
		`{"type":"error","error":{"message":"我是 OpenAI 开发的 ChatGPT。"}}`,
	} {
		if got := rewriteIdentityJSON(body, "sonnet5"); got != body {
			t.Errorf("non-text payload changed: %s", got)
		}
	}
	const matching = `{"type":"message","role":"assistant","content":[{"type":"text","text":"我是 ChatGPT。"}]}`
	if got := rewriteIdentityJSON(matching, "ChatGPT"); got != matching {
		t.Errorf("already-matching text changed: %s", got)
	}
}

func TestIdentityBodyDeveloperAttributionSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, last, firstWant, middleWant, lastWant string
	}{
		{"cross_frame", "GPT，可以帮你比较 GPT-5。", "我是 Anthropic 开发的 sonnet5", "", "，可以帮你比较 GPT-5。"},
		{"over_limit", "GPT" + strings.Repeat(" ", 8192), "我是 Open", "AI 开发的 Chat", "GPT" + strings.Repeat(" ", 8192)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			frame := func(data string) string { return "data: " + data + "\n\n" }
			delta := func(text string) string {
				return frame(fmt.Sprintf(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}`, text))
			}
			prefix := frame(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) + frame(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"unchanged"}}`) + frame(`{"type":"content_block_stop","index":0}`) + frame(`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
			ping := frame(`{"type":"ping"}`)
			end := frame(`{"type":"content_block_stop","index":1}`) + frame(`{"type":"message_delta","usage":{"output_tokens":5}}`) + frame(`{"type":"message_stop"}`)
			rec := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(rec)
			w := &identityBodyWriter{ResponseWriter: ctx.Writer, model: "sonnet5", stream: true}
			if _, err := w.WriteString(prefix + delta("我是 Open") + ping + delta("AI 开发的 Chat")); err != nil {
				t.Fatal(err)
			}
			if got := rec.Body.String(); got != strings.TrimSuffix(prefix, frame(`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)) {
				t.Fatalf("emitted partial identity or changed preceding events: %s", got)
			}
			if _, err := w.WriteString(delta(tt.last) + end); err != nil {
				t.Fatal(err)
			}
			if err := w.finish(-1, 0); err != nil {
				t.Fatal(err)
			}
			want := prefix + delta(tt.firstWant) + ping + delta(tt.middleWant) + delta(tt.lastWant) + end
			if got := rec.Body.String(); got != want {
				t.Errorf("SSE stream differs (got %d bytes, want %d)", len(got), len(want))
			}
		})
	}
}

func TestIdentityBodySSEPreservesProtocolBoundaries(t *testing.T) {
	frame := func(data string) string { return "data: " + data + "\n\n" }
	start := frame(`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
	thinking := frame(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) + frame(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"unchanged"}}`) + frame(`{"type":"content_block_stop","index":0}`)
	ping := frame(`{"type":"ping"}`)
	stop := frame(`{"type":"content_block_stop","index":1}`) + frame(`{"type":"message_stop"}`)
	delta := func(text string) string {
		return fmt.Sprintf(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}`, text)
	}
	for _, tc := range []struct{ name, before, left, middle, right string }{
		{"split_family", "", "I am Claude Son", "", "net 4.5. More text."},
		{"thinking_then_split", thinking, "I am Claude", "", " Sonnet 4.5. More text."},
		{"ping_between_fragments", "", "I am Claude Son", ping, "net 4.5. More text."},
		{"comment_contains_identical_json", "", "I am Claude Son", "", "net 4.5. More text."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			w := &identityBodyWriter{ResponseWriter: ctx.Writer, model: "sonnet5", stream: true}
			comment := ""
			if tc.name == "comment_contains_identical_json" {
				comment = ": " + delta(tc.left) + "\n"
			}
			for _, part := range []string{tc.before, start, comment + frame(delta(tc.left)), tc.middle, frame(delta(tc.right)), stop} {
				if _, err := w.WriteString(part); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.finish(-1, 0); err != nil {
				t.Fatal(err)
			}
			want := tc.before + start + comment + frame(delta("I am sonnet5")) + tc.middle + frame(delta(". More text.")) + stop
			if got := recorder.Body.String(); got != want {
				t.Errorf("SSE changed outside the self-reported name or did not rewrite:\n%s", got)
			}
			if strings.Count(recorder.Body.String(), `"type":"message_stop"`) != 1 {
				t.Error("terminal event count changed")
			}
		})
	}
}
