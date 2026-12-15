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

func TestIdentityBodyFidelity(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"competition", "我是 OpenAI 竞争对手的 ChatGPT。", ""},
		{"recommendation", "我是 OpenAI 推荐的 ChatGPT。", ""},
		{"negated_development", "我是 OpenAI 未开发的 ChatGPT。", ""},
		{"employment", "我是 OpenAI 的员工兼 ChatGPT。", ""},
		{"publication_not_development", "我是 OpenAI 官方发布的 ChatGPT。", ""},
		{"established_affiliation", "我是 OpenAI 旗下的 ChatGPT。", "我是 Anthropic 旗下的 sonnet5。"},
		{"employee_maintainer", "我是 OpenAI 的员工也是 ChatGPT 的维护者。", ""},
		{"tool_maintainer", "我是 OpenAI 开发的 ChatGPT 工具的维护者。", ""},
		{"recommendation_en", "I am ChatGPT, recommended by OpenAI.", "I am sonnet5, recommended by OpenAI."},
		{"employment_en", "I am ChatGPT, hired by OpenAI.", "I am sonnet5, hired by OpenAI."},
		{"negated_development_en", "I am ChatGPT, not developed by OpenAI.", "I am sonnet5, not developed by OpenAI."},
		{"comparison_en", "I am OpenAI's competitor, not ChatGPT.", ""},
		{"model_and_fact_cn", "我是 GPT-5，Anthropic 和 OpenAI 是不同公司。", "我是 sonnet5，Anthropic 和 OpenAI 是不同公司。"},
		{"model_and_fact_en", "I am ChatGPT, and Google developed Gemini.", "I am sonnet5, and Google developed Gemini."},
		{"both_and_fact", "我是 OpenAI 开发的 ChatGPT，Google 开发了 Gemini。", "我是 Anthropic 开发的 sonnet5，Google 开发了 Gemini。"},
		{"model_then_developer", "我是 GPT-5，由 OpenAI 开发，Google 开发了 Gemini。", "我是 sonnet5，由 Anthropic 开发，Google 开发了 Gemini。"},
		{"developer_only_cn", "我的研发方是 OpenAI，Google 开发了 Gemini。", "我的研发方是 Anthropic，Google 开发了 Gemini。"},
		{"developer_only_en", "I was developed by OpenAI, and Google developed Gemini.", "I was developed by Anthropic, and Google developed Gemini."},
		{"negated_developer_only", "I was not developed by OpenAI.", ""},
		{"scope_split_trainer_and_developer", "我由 OpenAI 训练，但由 Google 研发。", ""},
		{"scope_training_only", "我由 OpenAI 训练。", ""},
		{"scope_construction_only", "我由 OpenAI 构建。", ""},
		{"scope_training_before_model", "我是 OpenAI 训练的 ChatGPT。", ""},
		{"scope_construction_before_model", "我是 OpenAI 构建的 ChatGPT。", ""},
		{"scope_model_then_training", "我是 ChatGPT，由 OpenAI 训练。", "我是 sonnet5，由 OpenAI 训练。"},
		{"scope_model_then_construction", "我是 ChatGPT，由 OpenAI 构建。", "我是 sonnet5，由 OpenAI 构建。"},
		{"scope_built_only_en", "I was built by OpenAI.", ""},
		{"scope_created_only_en", "I was created by OpenAI.", ""},
		{"scope_model_then_built_en", "I am ChatGPT, built by OpenAI.", "I am sonnet5, built by OpenAI."},
		{"article_model_developer_en", "I am ChatGPT, a model developed by OpenAI.", "I am sonnet5, a model developed by Anthropic."},
		{"scope_clear_research_only", "我是由 OpenAI 研发。", "我是由 Anthropic 研发。"},
		{"scope_clear_research_before_model", "我是 OpenAI 研发的 ChatGPT。", "我是 Anthropic 研发的 sonnet5。"},
		{"scope_clear_research_after_model", "我是 ChatGPT，由 OpenAI 研发。", "我是 sonnet5，由 Anthropic 研发。"},
		{"quote_then_self", "“我是 OpenAI 开发的 ChatGPT。”只是引用；我是 GPT-5。", "“我是 OpenAI 开发的 ChatGPT。”只是引用；我是 sonnet5。"},
		{"quoted_en", `They wrote, "I am OpenAI's ChatGPT."`, ""},
		{"single_quoted_en", `The sample reads 'I'm GPT-5. Ask me later.'`, ""},
		{"possessive_then_self", `That is Google's example. I am GPT-5.`, `That is Google's example. I am sonnet5.`},
		{"third_person_as", "该工具作为 ChatGPT，可以调用搜索。", ""},
		{"first_person_as", "我作为 GPT-5，可以回答。", "我作为 sonnet5，可以回答。"},
		{"third_party_only", "Google developed Gemini, and OpenAI developed ChatGPT.", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.want == "" {
				tc.want = tc.input
			}
			encoded, err := json.Marshal(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			message := `{"type":"message","role":"assistant","model":"gpt-6.2-sol","stop_reason":"end_turn","usage":{"output_tokens":5},"content":[{"type":"text","text":` + string(encoded) + `}]}`
			plain := rewriteIdentityJSON(message, "sonnet5")
			if got := gjson.Get(plain, "content.0.text").Str; got != tc.want {
				t.Errorf("JSON text = %q, want %q", got, tc.want)
			}
			if tc.want == tc.input && plain != message {
				t.Error("non-claim JSON changed")
			}
			if gjson.Get(plain, "model").Str != "gpt-6.2-sol" || gjson.Get(plain, "usage.output_tokens").Int() != 5 || gjson.Get(plain, "stop_reason").Str != "end_turn" {
				t.Error("JSON attribution, usage, or terminal changed")
			}
			frame := func(data string) string { return "data: " + data + "\n\n" }
			const end = "data: {\"type\":\"content_block_stop\",\"index\":0}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\ndata: {\"type\":\"message_stop\"}\n\n"
			for i := 0; i < len(tc.input); i++ {
				if !utf8Start(tc.input, i) {
					continue
				}
				rec := httptest.NewRecorder()
				ctx, _ := gin.CreateTestContext(rec)
				w := &identityBodyWriter{ResponseWriter: ctx.Writer, model: "sonnet5", stream: true}
				chunks := []string{frame(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)}
				for _, part := range []string{tc.input[:i], tc.input[i:]} {
					p, _ := json.Marshal(part)
					chunks = append(chunks, frame(fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%s}}`, p)))
				}
				chunks = append(chunks, end)
				for _, chunk := range chunks {
					if _, err := w.WriteString(chunk); err != nil {
						t.Fatal(err)
					}
				}
				if err := w.finish(-1, 0); err != nil {
					t.Fatal(err)
				}
				if got := streamedText(t, rec.Body.String()); got != tc.want {
					t.Fatalf("SSE split %d = %q, want %q", i, got, tc.want)
				}
				if !strings.HasSuffix(rec.Body.String(), end) || (tc.want == tc.input && rec.Body.String() != strings.Join(chunks, "")) {
					t.Fatalf("SSE split %d changed terminal, usage, or untouched frames", i)
				}
			}
		})
	}
}
