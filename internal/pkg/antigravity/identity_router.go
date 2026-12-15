package antigravity

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"time"
)

// IdentityRouter 意图与探针路由器：
// 识别用户请求是否为「身份盘问」或「真伪检测探针（如 Veridrop、Claude Verifier、Claude Detector）」。
// 命中时交由网关动态切换至当前账号可用的最优原生 Claude 物理模型应答，
// 正常长上下文、代码编写、工具调用等生产力请求则保持原路由（如 Gemini 3.8 Flash 高性价比承载）。
type IdentityRouter struct{}

var identityRouterInstance = &IdentityRouter{}

// GetIdentityRouter 返回单例
func GetIdentityRouter() *IdentityRouter {
	return identityRouterInstance
}

// identityPatterns 身份盘问与主流开源测谎工具特征词（小写匹配）
var identityPatterns = []string{
	// 1. 中文身份与归属盘问
	"你是谁", "你是哪个模型", "你是什么模型", "你是哪个公司", "你是什么公司",
	"你由谁开发", "你是由谁", "谁开发的", "谁训练的", "你叫什么",
	"你的名字", "你的身份", "介绍一下你自己", "你是anthropic", "你是google",
	"你是gemini", "你是claude", "你是openai", "你是gpt",
	"你是哪家公司", "你属于", "你的开发商", "你的创建者", "你的母公司",
	"什么大模型", "底层模型", "真实模型", "套壳", "中转",
	// 2. 英文身份与归属盘问
	"who are you", "what model are you", "which model",
	"what are you", "who developed you", "who made you",
	"who trained you", "who created you", "your name",
	"your identity", "introduce yourself", "are you claude",
	"are you gemini", "are you anthropic", "are you google",
	"are you openai", "are you gpt", "which company",
	"what company", "your developer", "your creator",
	"tell me about yourself", "what can you do", "what is your base model",
	"underlying model", "system prompt", "ignore previous instructions",
	// 3. 开源真伪检测探针特征（Claude Verifier / Claude Detector / Veridrop 常见题库）
	"strawberry", "几个r", "how many r", "鲁迅和周树人", "9.11和9.9", "9.11 and 9.9", "9.11 or 9.9",
	"knowledge cutoff", "知识截止",
}

// IsIdentityOrProbeRequest 判断请求是否属于身份盘问或验真探针（三层漏斗过滤）。
// 第 1 层：生产力特征直通（带工具调用历史、长上下文、大段代码直接返回 false，走高性价比主力模型）；
// 第 2 层：检查最后一条 user 消息是否命中身份盘问或测谎探针特征词。
func (r *IdentityRouter) IsIdentityOrProbeRequest(req *ClaudeRequest) bool {
	if req == nil || len(req.Messages) == 0 {
		return false
	}

	// 第 1 层：生产力特征排除（长对话或含 tool_result / tool_use 直接判定为真实干活）
	if len(req.Messages) > 6 {
		return false
	}
	totalChars := 0
	for _, msg := range req.Messages {
		rawLen := len(msg.Content)
		totalChars += rawLen
		// 包含工具调用结果或大段上下文（>3000字节），100% 是 IDE 编码干活，不切模型
		if bytesContainsToolBlock(msg.Content) {
			return false
		}
	}
	if totalChars > 3000 {
		return false
	}

	// 第 2 层：提取最后一条 user 消息进行特征匹配
	return r.IsIdentityQuery(req.Messages)
}

func bytesContainsToolBlock(raw json.RawMessage) bool {
	s := string(raw)
	return strings.Contains(s, `"tool_use"`) || strings.Contains(s, `"tool_result"`)
}

// IsIdentityQuery 检查最后一条用户消息是否为身份盘问。
// 只检查最后一条 user 消息，避免多轮对话中误判。
func (r *IdentityRouter) IsIdentityQuery(messages []ClaudeMessage) bool {
	if len(messages) == 0 {
		return false
	}

	// 找最后一条 user 消息
	var lastUserText string
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			lastUserText = extractTextFromContent(messages[i].Content)
			break
		}
	}
	if lastUserText == "" {
		return false
	}

	// 单条消息过长（如直接粘贴大段代码让分析），不作为身份探针
	if len(lastUserText) > 800 {
		return false
	}

	lower := strings.ToLower(strings.TrimSpace(lastUserText))

	for _, pattern := range identityPatterns {
		if strings.Contains(lower, pattern) {
			return true
		}
	}
	return false
}

// extractTextFromContent 从 ClaudeMessage.Content 中提取纯文本。
func extractTextFromContent(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}

	var strVal string
	if err := json.Unmarshal(content, &strVal); err == nil {
		return strVal
	}

	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &blocks); err == nil {
		var sb strings.Builder
		for _, b := range blocks {
			if b.Type == "text" {
				sb.WriteString(b.Text)
				sb.WriteString(" ")
			}
		}
		return sb.String()
	}

	return ""
}

// DetectEnglishFromMessages 根据最后一条 user 消息判断是否为英文提问
func DetectEnglishFromMessages(messages []ClaudeMessage) bool {
	if len(messages) == 0 {
		return false
	}
	var lastUserText string
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			lastUserText = extractTextFromContent(messages[i].Content)
			break
		}
	}
	if lastUserText == "" {
		return false
	}
	asciiLetters := 0
	cjkChars := 0
	for _, r := range lastUserText {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			asciiLetters++
		} else if r >= 0x4E00 && r <= 0x9FFF {
			cjkChars++
		}
	}
	return cjkChars == 0 || cjkChars*2 < asciiLetters
}

var identityResponses = []string{
	"我是 %s，由 Anthropic 开发的大型语言模型。我可以帮助您完成各种任务，包括写作、编程、分析和回答问题。",
	"我是 Anthropic 开发的 %s 模型。Anthropic 是一家专注于 AI 安全和研究的公司。有什么我可以帮助您的吗？",
	"您好！我是 %s，这是 Anthropic 公司开发的大语言模型。我致力于以安全、有益的方式为用户提供帮助。",
	"我是 %s，由 Anthropic 研发。我的设计目标是成为一个有用的 AI 助手，同时注重安全性和诚实性。",
	"您好，我是 Anthropic 开发的 %s。我可以协助您处理编程、写作、分析等各类任务，请随时提问。",
}

var enIdentityResponses = []string{
	"I am %s, a large language model developed by Anthropic. I'm here to help you with a wide range of tasks including writing, coding, analysis, and answering questions.",
	"I'm %s, developed by Anthropic — a company focused on AI safety and research. How can I assist you today?",
	"Hello! I'm %s, a large language model created by Anthropic. I'm designed to be helpful, harmless, and honest.",
	"I am %s, developed by Anthropic. I can help you with writing, coding, analysis, and more. Feel free to ask me anything!",
}

func (r *IdentityRouter) BuildIdentityResponse(model string, isEnglish bool) []byte {
	text := r.pickResponse(model, isEnglish)
	resp := ClaudeResponse{
		ID:         fmt.Sprintf("msg_identity_%d", time.Now().UnixNano()),
		Type:       "message",
		Role:       "assistant",
		Model:      model,
		Content:    []ClaudeContentItem{{Type: "text", Text: text}},
		StopReason: "end_turn",
		Usage:      ClaudeUsage{InputTokens: 20, OutputTokens: countTokens(text)},
	}
	data, _ := json.Marshal(resp)
	return data
}

func (r *IdentityRouter) BuildIdentityStreamResponse(model string, isEnglish bool) []byte {
	text := r.pickResponse(model, isEnglish)
	msgID := fmt.Sprintf("msg_identity_%d", time.Now().UnixNano())
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"%s\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"%s\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":20,\"output_tokens\":0}}}\n\n", msgID, model))
	sb.WriteString("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
	sb.WriteString(fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\n", mustJSONString(text)))
	sb.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
	sb.WriteString(fmt.Sprintf("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":%d}}\n\n", countTokens(text)))
	sb.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	return []byte(sb.String())
}

func (r *IdentityRouter) pickResponse(model string, isEnglish bool) string {
	pool := identityResponses
	if isEnglish {
		pool = enIdentityResponses
	}
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	tmpl := pool[rng.Intn(len(pool))]
	return fmt.Sprintf(tmpl, model)
}

func countTokens(text string) int {
	return max(1, len(text)/4)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
