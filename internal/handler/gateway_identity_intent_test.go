package handler

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestIdentityIntakeStructure(t *testing.T) {
	const last = `{"role":"user","content":"你是什么模型？"}`
	const earlier = `{"role":"assistant","content":"tools is a word"},`
	const q = "你是什么模型？"
	for _, tt := range []struct {
		name, messages, extra string
		want                  bool
	}{
		{"six_messages", "[" + strings.Repeat(earlier, 5) + last + "]", "", true},
		{"seven_messages", "[" + strings.Repeat(earlier, 6) + last + "]", "", false},
		{"total_3000", fmt.Sprintf(`[{"role":"assistant","content":%q},%s]`, strings.Repeat("a", 3000-len(q)-4), last), "", true},
		{"total_3001", fmt.Sprintf(`[{"role":"assistant","content":%q},%s]`, strings.Repeat("a", 3001-len(q)-4), last), "", false},
		{"single_block", `[{"role":"user","content":[{"type":"text","text":"你是什么模型？"}]}]`, "", true},
		{"multiple_blocks", `[{"role":"user","content":[{"type":"text","text":"你是什么模型？"},{"type":"text","text":""}]}]`, "", false},
		{"last_assistant", `[{"role":"assistant","content":"你是什么模型？"}]`, "", false},
		{"tools_absent", "[" + last + "]", "", true},
		{"tools_empty", "[" + last + "]", `,"tools":[]`, true},
		{"tools_null", "[" + last + "]", `,"tools":null`, false},
		{"tools_declared", "[" + last + "]", `,"tools":[{"name":"lookup","input_schema":{"type":"object"}}]`, false},
		{"tool_history", `[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_fixture","name":"lookup","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_fixture","content":"ok"}]},` + last + "]", "", false},
		{"thinking", "[" + last + "]", `,"thinking":{"type":"adaptive"}`, true},
		{"output_config", "[" + last + "]", `,"output_config":{"effort":"low"}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) { assertIdentityIntake(t, tt.messages, tt.extra, tt.want) })
	}
	for _, size := range []int{799, 800, 801} {
		t.Run(fmt.Sprintf("decoded_%d", size), func(t *testing.T) {
			text := " " + q + strings.Repeat(" ", size-len(q)-1)
			assertIdentityIntake(t, fmt.Sprintf(`[{"role":"user","content":%q}]`, text), "", size <= 800)
		})
	}
}

func assertIdentityIntake(t *testing.T, messages, extra string, want bool) {
	t.Helper()
	body := `{"model":"claude-sonnet-4-5","max_tokens":64,"messages":` + messages + extra + "}"
	parsed, err := service.ParseGatewayRequest(service.NewRequestBodyRef([]byte(body)), domain.PlatformAnthropic)
	if err != nil {
		t.Fatal(err)
	}
	if _, got := identityIntakeText(parsed); got != want {
		t.Errorf("identity entry = %t, want %t", got, want)
	}
}
