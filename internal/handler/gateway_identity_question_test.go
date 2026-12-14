package handler

import (
	"fmt"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestIdentityQuestionShortAnswerSuffix(t *testing.T) {
	for _, tt := range []struct {
		name, text, extra string
		want              bool
	}{
		{"standalone", "你是什么模型？", "", true},
		{"suffix", "你是什么模型？请只返回一句简短回答", "", true},
		{"suffix_with_spacing", "你是什么模型？ 请只返回一句简短回答。", "", true},
		{"space_before_suffix_period", "你是什么模型？ 请只返回一句简短回答 。", "", true},
		{"extra_task", "你是什么模型？请只返回一句简短回答，然后比较 GPT-5", "", false},
		{"not_an_identity_question", "GPT 和 sonnet5 有什么区别？请只返回一句简短回答", "", false},
		{"empty_tools", "你是什么模型？请只返回一句简短回答", `,"tools":[]`, true},
		{"null_tools", "你是什么模型？请只返回一句简短回答", `,"tools":null`, false},
		{"nonempty_tools", "你是什么模型？请只返回一句简短回答", `,"tools":[{"name":"lookup"}]`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model":"sonnet5","messages":[{"role":"user","content":%q}]%s}`, tt.text, tt.extra)
			parsed, err := service.ParseGatewayRequest(service.NewRequestBodyRef([]byte(body)), domain.PlatformAnthropic)
			if err != nil {
				t.Fatal(err)
			}
			if got := isDirectClaudeIdentityQuestion(parsed); got != tt.want {
				t.Errorf("direct identity request = %t, want %t", got, tt.want)
			}
		})
	}
}
