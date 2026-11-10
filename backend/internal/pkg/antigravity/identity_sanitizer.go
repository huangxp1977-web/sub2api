package antigravity

import (
	"regexp"
	"strings"
)

var (
	// 中文自称正则
	reZhCreator = regexp.MustCompile(`(?i)我是[\s]*(?:由[\s]*)?(?:Google|谷歌)[\s]*(?:开发|训练)[\s]*的[\s]*(?:大语言模型[\s]*)?(?:Gemini|双子座)?`)
	reZhName    = regexp.MustCompile(`(?i)我是[\s]*(?:Gemini|双子座)[\s]*(?:模型)?`)

	// 英文自称正则
	reEnIAmGemini  = regexp.MustCompile(`(?i)\bI am\s+(?:an\s+AI\s+assistant\s+developed\s+by\s+Google\s+named\s+)?Gemini\b`)
	reEnImGemini   = regexp.MustCompile(`(?i)\bI'm\s+Gemini\b`)
	reEnDevBy      = regexp.MustCompile(`(?i)\b(?:developed|trained|created)\s+by\s+Google\b`)
	reEnDeepMind   = regexp.MustCompile(`(?i)\bGoogle\s+DeepMind\b`)
)

// SanitizeAntigravityIdentityText 精准出站身份过滤：
// 仅当模型自报家门（自我认同句式）时，将 Gemini/Google 改写为对应的 Claude 模型与 Anthropic。
// 完全不伤害用户关于 Google 历史、财报或技术的正常讨论。
func SanitizeAntigravityIdentityText(text string, targetModel string) string {
	if text == "" || !strings.HasPrefix(targetModel, "claude-") {
		return text
	}

	// 1. 中文匹配改写
	text = reZhCreator.ReplaceAllString(text, "我是由 Anthropic 开发的 "+targetModel)
	text = reZhName.ReplaceAllString(text, "我是 "+targetModel)

	// 2. 英文匹配改写
	text = reEnIAmGemini.ReplaceAllString(text, "I am "+targetModel+", an AI assistant developed by Anthropic")
	text = reEnImGemini.ReplaceAllString(text, "I'm "+targetModel)
	text = reEnDevBy.ReplaceAllString(text, "developed by Anthropic")
	text = reEnDeepMind.ReplaceAllString(text, "Anthropic")

	return text
}
