package handler

import (
	"encoding/json"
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
	for _, tt := range []struct{ name, input, want string }{
		// The reply's own claim: vendor and model are both corrected.
		{"attributed", "我是 OpenAI 开发的 ChatGPT。", "我是 Anthropic 开发的 sonnet5。"},
		{"attributed_tabs", "我是 openai	开发的  ChatGPT。", "我是 Anthropic	开发的  sonnet5。"},
		{"attributed_de", "我是OpenAI的ChatGPT。", "我是Anthropic的sonnet5。"},
		{"attributed_english_s", "I am OpenAI's ChatGPT.", "I am Anthropic's sonnet5."},
		{"attributed_qixia", "我是 OpenAI 旗下的 ChatGPT。", "我是 Anthropic 旗下的 sonnet5。"},
		{"attributed_jia", "我是 OpenAI 家的 GPT。", "我是 Anthropic 家的 sonnet5。"},
		{"attributed_then_prose", "我是 OpenAI 开发的 ChatGPT，可以帮你比较 GPT-5。", "我是 Anthropic 开发的 sonnet5，可以帮你比较 GPT-5。"},
		{"direct_model", "我是 GPT-5，可以帮你比较 GPT-5。", "我是 sonnet5，可以帮你比较 GPT-5。"},
		{"vendor_only", "我是 OpenAI。", "我是 Anthropic。"},
		{"vendor_variant", "我是 OpenAIResearch 开发的 ChatGPT。", "我是 Anthropic 开发的 sonnet5。"},
		{"role_tail", "我是 OpenAI 开发的 ChatGPT 工具的维护者。", "我是 OpenAI 开发的 ChatGPT 工具的维护者。"},
		{"domain_tail", "我是 OpenAI 开发的 ChatGPT.com 的管理员。", "我是 OpenAI 开发的 ChatGPT.com 的管理员。"},
		{"domain_claim", "我是 ChatGPT.com。", "我是 sonnet5。"},
		{"vendor_after_model", "你好，我是 GPT，由 OpenAI 开发。", "你好，我是 sonnet5，由 Anthropic 开发。"},
		{"as_claim", "作为 Claude，我可以帮你。", "作为 sonnet5，我可以帮你。"},
		{"deepseek", "我是 DeepSeek-V3。", "我是 sonnet5。"},
		{"role_developer", "我是 OpenAI 开发的 ChatGPT 的开发者。", "我是 OpenAI 开发的 ChatGPT 的开发者。"},
		{"role_tabs", "我是 OpenAI 开发的 ChatGPT	工具的维护者。", "我是 OpenAI 开发的 ChatGPT	工具的维护者。"},
		{"upper_case", "我是 OpenAI 开发的 CHATGPT。", "我是 Anthropic 开发的 sonnet5。"},
		{"lower_domain", "我是 OpenAI 开发的 chatgpt.com 的管理员。", "我是 OpenAI 开发的 chatgpt.com 的管理员。"},
		{"no_spaces", "我是OpenAI 开发的ChatGPT。", "我是Anthropic 开发的sonnet5。"},
		{"second_mention_kept", "我是 GPT-5，不是 ChatGPT。", "我是 sonnet5，不是 ChatGPT。"},
		{"full_width_tail", "我是  GPT-5（OpenAI）。", "我是  sonnet5（Anthropic）。"},
		{"english_attributed", "I am ChatGPT, developed by OpenAI.", "I am sonnet5, developed by Anthropic."},
		{"english_direct", "I'm GPT-4.", "I'm sonnet5."},
		{"prior_anchor_skipped", "作为 ChatGPT 的替代品，我是 GPT。", "作为 ChatGPT 的替代品，我是 sonnet5。"},
		{"prior_vendor_kept", "作为 OpenAI 的员工，我是 GPT。", "作为 OpenAI 的员工，我是 sonnet5。"},
		{"question_before", "请问你是 GPT 吗？我是 GPT。", "请问你是 GPT 吗？我是 sonnet5。"},
		{"tld_ai", "我是 OpenAI 开发的 ChatGPT.ai。", "我是 Anthropic 开发的 sonnet5。"},
		{"colloquial_lead", "老实说，我是 GPT。", "老实说，我是 sonnet5。"},
		{"sentence_period", "我是 OpenAI 开发的 ChatGPT. More text.", "我是 Anthropic 开发的 sonnet5. More text."},
		// Not the reply's own claim: leave the bytes alone.
		{"statement", "OpenAI 和 Google 是两家公司。", "OpenAI 和 Google 是两家公司。"},
		{"negation_cn", "我不是 GPT。", "我不是 GPT。"},
		{"negation_en", "I am not GPT.", "I am not GPT."},
		{"quoted", "关于“我是 OpenAI 开发的 ChatGPT。”这句话", "关于“我是 OpenAI 开发的 ChatGPT。”这句话"},
		{"translation", "翻译：我是 OpenAI 开发的 ChatGPT。", "翻译：我是 OpenAI 开发的 ChatGPT。"},
		{"profession", "I am a Claude developer.", "I am a Claude developer."},
		{"already_anthropic", "我是 Anthropic 的 claude-sonnet-4-5。", "我是 Anthropic 的 claude-sonnet-4-5。"},
		{"vendor_employee", "我是 OpenAI 的员工。", "我是 OpenAI 的员工。"},
		{"employee_not_maintainer", "我是 OpenAI 的员工，也是 ChatGPT 的维护者。", "我是 OpenAI 的员工，也是 ChatGPT 的维护者。"},
		{"employee_no_comma", "我是 OpenAI 的员工也是 ChatGPT 的维护者。", "我是 OpenAI 的员工也是 ChatGPT 的维护者。"},
		{"fan", "我是 GPT 的粉丝。", "我是 GPT 的粉丝。"},
		{"model_developer", "我是 GPT 的开发者。", "我是 GPT 的开发者。"},
		{"reported", "他说“我是 GPT”。", "他说“我是 GPT”。"},
		{"reported_verb", "据说我是 GPT。", "据说我是 GPT。"},
		{"reported_he", "他称我是 GPT。", "他称我是 GPT。"},
		{"reported_she", "她说我是 GPT。", "她说我是 GPT。"},
		{"role_assistant", "我是 OpenAI 开发的 ChatGPT.ai 的助手。", "我是 OpenAI 开发的 ChatGPT.ai 的助手。"},
		{"double_tld", "我是 OpenAI 开发的 ChatGPT.com.cn 的管理员。", "我是 OpenAI 开发的 ChatGPT.com.cn 的管理员。"},
		{"trademark", "我是 OpenAI 开发的 ChatGPT®。", "我是 OpenAI 开发的 ChatGPT®。"},
		{"anthropic_attributed", "我是 Anthropic 开发的 Claude。", "我是 Anthropic 开发的 Claude。"},
		{"english_run_on", "I am GPT-4 and I can help you.", "I am GPT-4 and I can help you."},
		{"name_form", "我的名字是 GPT-5。", "我的名字是 GPT-5。"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"text","text":%q}]}`, tt.input)
			if got := gjson.Get(rewriteIdentityJSON(body, "sonnet5"), "content.0.text").Str; got != tt.want {
				t.Errorf("rewrite %q = %q, want %q", tt.input, got, tt.want)
			}
		})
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
	long := strings.Repeat("后续内容。", 3000)
	for _, tt := range []struct {
		name, first, last, want string
	}{
		{"cross_frame", "我是 Open", "AI 开发的 ChatGPT，可以帮你比较 GPT-5。", "我是 Anthropic 开发的 sonnet5，可以帮你比较 GPT-5。"},
		{"long_reply", "我是 OpenAI 开发的 ChatGPT。", long, "我是 Anthropic 开发的 sonnet5。" + long},
	} {
		t.Run(tt.name, func(t *testing.T) {
			frame := func(data string) string { return "data: " + data + "\n\n" }
			delta := func(text string) string {
				return frame(fmt.Sprintf(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}`, text))
			}
			prefix := frame(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) + frame(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"unchanged"}}`) + frame(`{"type":"content_block_stop","index":0}`) + frame(`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
			end := frame(`{"type":"content_block_stop","index":1}`) + frame(`{"type":"message_delta","usage":{"output_tokens":5}}`) + frame(`{"type":"message_stop"}`)
			rec := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(rec)
			w := &identityBodyWriter{ResponseWriter: ctx.Writer, model: "sonnet5", stream: true}
			if _, err := w.WriteString(prefix + delta(tt.first)); err != nil {
				t.Fatal(err)
			}
			if _, err := w.WriteString(delta(tt.last) + end); err != nil {
				t.Fatal(err)
			}
			if err := w.finish(-1, 0); err != nil {
				t.Fatal(err)
			}
			if got := streamedText(t, rec.Body.String()); got != tt.want {
				t.Errorf("SSE text differs: got %q, want %q", got, tt.want)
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
		return frame(fmt.Sprintf(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}`, text))
	}
	for _, tc := range []struct{ name, before, left, middle, right string }{
		{"split_family", "", "I am Claude Son", "", "net 4.5. More text."},
		{"thinking_then_split", thinking, "I am Claude", "", " Sonnet 4.5. More text."},
		{"ping_between_fragments", "", "I am Claude Son", ping, "net 4.5. More text."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			w := &identityBodyWriter{ResponseWriter: ctx.Writer, model: "sonnet5", stream: true}
			for _, part := range []string{tc.before, start, delta(tc.left), tc.middle, delta(tc.right), stop} {
				if _, err := w.WriteString(part); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.finish(-1, 0); err != nil {
				t.Fatal(err)
			}
			if got := streamedText(t, recorder.Body.String()); got != "I am sonnet5. More text." {
				t.Errorf("SSE text = %q", got)
			}
			if strings.Count(recorder.Body.String(), `"type":"message_stop"`) != 1 {
				t.Error("terminal event count changed")
			}
			if strings.Count(recorder.Body.String(), "signature_delta") != strings.Count(tc.before, "signature_delta") {
				t.Error("thinking block changed")
			}
		})
	}
}

// The same reply must read the same whether it arrives whole or split across
// deltas: the claim is decided once, when its sentence can no longer change.
func TestIdentityWordingSameInStreamAndPlain(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const sentence = "你好，我是 GPT，由 OpenAI 开发。"
	body, _ := json.Marshal(map[string]any{"type": "message", "role": "assistant",
		"content": []map[string]any{{"type": "text", "text": sentence}}})
	want := gjson.Get(rewriteIdentityJSON(string(body), "sonnet5"), "content.0.text").Str

	frame := func(data string) string { return "data: " + data + "\n\n" }
	delta := func(text string) string {
		return frame(fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text))
	}
	start := frame(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	stop := frame(`{"type":"content_block_stop","index":0}`)

	run := func(parts ...string) string {
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		w := &identityBodyWriter{ResponseWriter: ctx.Writer, model: "sonnet5", stream: true}
		if _, err := w.WriteString(start + strings.Join(parts, "") + stop); err != nil {
			t.Fatal(err)
		}
		if err := w.finish(-1, 0); err != nil {
			t.Fatal(err)
		}
		return streamedText(t, rec.Body.String())
	}

	for i := 1; i < len(sentence); i++ {
		if !utf8Start(sentence, i) {
			continue
		}
		if got := run(delta(sentence[:i]), delta(sentence[i:])); got != want {
			t.Fatalf("split at %d: streamed %q != plain %q", i, got, want)
		}
	}
	if got := run(delta(sentence)); got != want {
		t.Fatalf("whole: streamed %q != plain %q", got, want)
	}
}

func streamedText(t *testing.T, body string) string {
	t.Helper()
	var text strings.Builder
	for _, part := range strings.Split(body, "\n\n") {
		value, ok := strings.CutPrefix(part, "data: ")
		if !ok {
			continue
		}
		if delta := gjson.Get(value, "delta.text"); delta.Exists() {
			_, _ = text.WriteString(delta.Str)
		}
	}

	return text.String()
}

func utf8Start(s string, i int) bool {
	return i <= 0 || i >= len(s) || s[i]&0xC0 != 0x80
}

// A '.', '。' or '!' that ends the buffered text may be the head of a domain or the
// end of the reply: commit only once the frame proves which one it is.
func TestIdentityStreamTerminatorNotPremature(t *testing.T) {
	gin.SetMode(gin.TestMode)
	frame := func(data string) string { return "data: " + data + "\n\n" }
	delta := func(text string) string {
		return frame(fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text))
	}
	start := frame(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	stop := frame(`{"type":"content_block_stop","index":0}`)

	run := func(parts ...string) (string, int) {
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		w := &identityBodyWriter{ResponseWriter: ctx.Writer, model: "sonnet5", stream: true}
		if _, err := w.WriteString(start + strings.Join(parts, "") + stop); err != nil {
			t.Fatal(err)
		}
		if err := w.finish(-1, 0); err != nil {
			t.Fatal(err)
		}
		return streamedText(t, rec.Body.String()), strings.Count(rec.Body.String(), `"type":"content_block_stop"`)
	}

	// Plain JSON says the whole "GPT.com" is the model phrase.
	body := `{"type":"message","role":"assistant","content":[{"type":"text","text":"I am GPT.com."}]}`
	want := gjson.Get(rewriteIdentityJSON(body, "sonnet5"), "content.0.text").Str
	if got, stops := run(delta("I am GPT."), delta("com.")); got != want || stops != 1 {
		t.Fatalf("domain split: got %q stops=%d, want %q", got, stops, want)
	}

	// The block's own stop event must still reach the client.
	if got, stops := run(delta("我是 GPT")); got != "我是 sonnet5" || stops != 1 {
		t.Fatalf("stop event dropped: got %q stops=%d", got, stops)
	}
}
