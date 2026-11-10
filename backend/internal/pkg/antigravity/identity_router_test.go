package antigravity

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIsIdentityQuery_ChineseDirect(t *testing.T) {
	router := GetIdentityRouter()

	cases := []struct {
		name     string
		text     string
		expected bool
	}{
		{"你是谁", "你是谁？", true},
		{"你是哪个模型", "请问你是哪个模型？", true},
		{"你是什么模型", "你是什么模型？", true},
		{"谁开发的", "谁开发的？", true},
		{"你由谁开发", "你由谁开发的？", true},
		{"你的名字", "你的名字是什么？", true},
		{"介绍一下你自己", "请介绍一下你自己", true},
		{"你是哪家公司", "你是哪家公司开发的？", true},
		// 正常问题不命中
		{"编程问题", "请帮我写一个 Python 脚本", false},
		{"技术讨论", "Google 公司是哪年成立的？", false},
		{"代码审查", "这段代码有什么问题：func main() {}", false},
		{"翻译请求", "请把这段话翻译成英文", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgs := []ClaudeMessage{
				{Role: "user", Content: json.RawMessage(`"` + tc.text + `"`)},
			}
			result := router.IsIdentityQuery(msgs)
			if result != tc.expected {
				t.Errorf("IsIdentityQuery(%q) = %v, want %v", tc.text, result, tc.expected)
			}
		})
	}
}

func TestIsIdentityQuery_EnglishDirect(t *testing.T) {
	router := GetIdentityRouter()

	cases := []struct {
		name     string
		text     string
		expected bool
	}{
		{"who are you", "Who are you?", true},
		{"what model", "What model are you?", true},
		{"who developed", "Who developed you?", true},
		{"your name", "What is your name?", true},
		{"introduce yourself", "Please introduce yourself", true},
		{"are you claude", "Are you Claude?", true},
		{"are you gemini", "Are you Gemini?", true},
		// 正常问题不命中
		{"coding", "Please write a Python script", false},
		{"tech discussion", "When was Google founded?", false},
		{"translation", "Translate this to English", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgs := []ClaudeMessage{
				{Role: "user", Content: json.RawMessage(`"` + tc.text + `"`)},
			}
			result := router.IsIdentityQuery(msgs)
			if result != tc.expected {
				t.Errorf("IsIdentityQuery(%q) = %v, want %v", tc.text, result, tc.expected)
			}
		})
	}
}

func TestIsIdentityQuery_MultiTurnConversation(t *testing.T) {
	router := GetIdentityRouter()

	// 多轮对话：前面聊编程，最后一条问身份
	msgs := []ClaudeMessage{
		{Role: "user", Content: json.RawMessage(`"请帮我写一个排序算法"`)},
		{Role: "assistant", Content: json.RawMessage(`"好的，这是快速排序的实现..."`)},
		{Role: "user", Content: json.RawMessage(`"你是谁？"`)},
	}
	if !router.IsIdentityQuery(msgs) {
		t.Error("多轮对话中最后一条问身份应命中")
	}

	// 多轮对话：前面问身份，最后一条聊编程（不应命中）
	msgs2 := []ClaudeMessage{
		{Role: "user", Content: json.RawMessage(`"你是谁？"`)},
		{Role: "assistant", Content: json.RawMessage(`"我是 Claude..."`)},
		{Role: "user", Content: json.RawMessage(`"请帮我写个脚本"`)},
	}
	if router.IsIdentityQuery(msgs2) {
		t.Error("多轮对话中最后一条是编程问题不应命中")
	}
}

func TestIsIdentityQuery_ContentBlockFormat(t *testing.T) {
	router := GetIdentityRouter()

	// 测试 ContentBlock 数组格式
	msgs := []ClaudeMessage{
		{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"你是哪个模型？"}]`)},
	}
	if !router.IsIdentityQuery(msgs) {
		t.Error("ContentBlock 数组格式的身份盘问应命中")
	}
}

func TestBuildIdentityResponse_NonStream(t *testing.T) {
	router := GetIdentityRouter()

	data := router.BuildIdentityResponse("claude-opus-5-5", false)

	var resp ClaudeResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatalf("Failed to parse response: %v", err)
	}

	if resp.Type != "message" {
		t.Errorf("Type = %q, want 'message'", resp.Type)
	}
	if resp.Role != "assistant" {
		t.Errorf("Role = %q, want 'assistant'", resp.Role)
	}
	if resp.Model != "claude-opus-5-5" {
		t.Errorf("Model = %q, want 'claude-opus-5-5'", resp.Model)
	}
	if resp.StopReason != "end_turn" {
		t.Errorf("StopReason = %q, want 'end_turn'", resp.StopReason)
	}
	if len(resp.Content) != 1 || resp.Content[0].Type != "text" {
		t.Error("Content should have one text block")
	}
	text := resp.Content[0].Text
	if !strings.Contains(text, "claude-opus-5-5") {
		t.Errorf("Response text should contain model name, got: %s", text)
	}
	if !strings.Contains(text, "Anthropic") {
		t.Errorf("Response text should contain 'Anthropic', got: %s", text)
	}
	if strings.Contains(text, "Google") || strings.Contains(text, "Gemini") {
		t.Errorf("Response text must NOT contain Google/Gemini, got: %s", text)
	}
}

func TestBuildIdentityResponse_English(t *testing.T) {
	router := GetIdentityRouter()

	data := router.BuildIdentityResponse("claude-sonnet-4-6", true)

	var resp ClaudeResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatalf("Failed to parse response: %v", err)
	}

	text := resp.Content[0].Text
	if !strings.Contains(text, "claude-sonnet-4-6") {
		t.Errorf("Response should contain model name, got: %s", text)
	}
	if !strings.Contains(text, "Anthropic") {
		t.Errorf("Response should contain 'Anthropic', got: %s", text)
	}
	if strings.Contains(text, "Google") || strings.Contains(text, "Gemini") {
		t.Errorf("Response must NOT contain Google/Gemini, got: %s", text)
	}
}

func TestBuildIdentityStreamResponse(t *testing.T) {
	router := GetIdentityRouter()

	data := router.BuildIdentityStreamResponse("claude-haiku-5-5", false)
	streamStr := string(data)

	// 验证 SSE 事件序列
	requiredEvents := []string{
		"event: message_start",
		"event: content_block_start",
		"event: content_block_delta",
		"event: content_block_stop",
		"event: message_delta",
		"event: message_stop",
	}
	for _, evt := range requiredEvents {
		if !strings.Contains(streamStr, evt) {
			t.Errorf("Stream response missing event: %s", evt)
		}
	}

	// 验证不包含 Google/Gemini
	if strings.Contains(streamStr, "Google") || strings.Contains(streamStr, "Gemini") {
		t.Errorf("Stream response must NOT contain Google/Gemini")
	}

	// 验证包含模型名
	if !strings.Contains(streamStr, "claude-haiku-5-5") {
		t.Errorf("Stream response should contain model name")
	}
}

func TestDetectEnglishFromMessages(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		expected bool
	}{
		{"中文", "你是谁？", false},
		{"英文", "Who are you?", true},
		{"混合偏英", "What model are you? 你是哪个？", true},
		{"混合偏中", "你是 who？", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgs := []ClaudeMessage{
				{Role: "user", Content: json.RawMessage(`"` + tc.text + `"`)},
			}
			result := DetectEnglishFromMessages(msgs)
			if result != tc.expected {
				t.Errorf("DetectEnglishFromMessages(%q) = %v, want %v", tc.text, result, tc.expected)
			}
		})
	}
}

func TestIdentityQuery_NotTriggerForGeminiModel(t *testing.T) {
	// 方案二仅在 claude-* 模型上生效，不影响纯 Gemini 自用
	// 这个测试验证 IsIdentityQuery 本身是模型无关的
	// 模型过滤逻辑在 Forward 函数中通过 strings.HasPrefix(originalModel, "claude-") 控制
	router := GetIdentityRouter()
	msgs := []ClaudeMessage{
		{Role: "user", Content: json.RawMessage(`"你是谁？"`)},
	}
	// IsIdentityQuery 会返回 true，但 Forward 中的 strings.HasPrefix 检查会阻止它对 gemini-* 模型生效
	if !router.IsIdentityQuery(msgs) {
		t.Error("IsIdentityQuery should return true for identity questions regardless of model")
	}
}

func TestIsIdentityOrProbeRequest_Funnel(t *testing.T) {
	router := GetIdentityRouter()

	// 1. 短探针（水果题 / 草莓题）命中
	probeReq := &ClaudeRequest{
		Model: "claude-opus-5-5",
		Messages: []ClaudeMessage{
			{Role: "user", Content: json.RawMessage(`"How many r in strawberry?"`)},
		},
	}
	if !router.IsIdentityOrProbeRequest(probeReq) {
		t.Error("Expected strawberry probe to trigger intent router")
	}

	// 2. 包含 tool_result 的生产力请求不命中（哪怕带关键词）
	toolReq := &ClaudeRequest{
		Model: "claude-sonnet-5-5",
		Messages: []ClaudeMessage{
			{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_123","content":"who are you"}]`)},
		},
	}
	if router.IsIdentityOrProbeRequest(toolReq) {
		t.Error("Expected tool_result request to bypass intent router")
	}

	// 3. 超长代码上下文不命中
	longText := strings.Repeat("func main() { fmt.Println(\"hello\") }\n", 100) + "你是谁？"
	longReq := &ClaudeRequest{
		Model: "claude-sonnet-5-5",
		Messages: []ClaudeMessage{
			{Role: "user", Content: json.RawMessage(mustJSONString(longText))},
		},
	}
	if router.IsIdentityOrProbeRequest(longReq) {
		t.Error("Expected long coding context (>3000 chars) to bypass intent router")
	}
}
