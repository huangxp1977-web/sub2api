package handler

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestidentity"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var (
	// Require an explicit SVG deliverable rather than a mention alongside a verb.
	svgDirectDeliverable = regexp.MustCompile(`(?i)^\s*(?:please\s+)?(?:generate|create|draw|design|produce|make|write|render|output|return|edit|modify|update|animate|fix|revise|give\s+me|provide)\s+(?:(?:an?|the|this|that|my|me)\s+)?(?:inline\s+|standalone\s+)?svg\b`)
	svgSoftwareSubject   = regexp.MustCompile(`(?i)^\s+(?:parser|renderer|converter|editor|validator|library|tool|framework|utility|generator|optimizer|sanitizer|test)s?\b`)
	svgDeliverable       = regexp.MustCompile(`(?i)^\s*(?:please\s+)?(?:generate|create|draw|design|produce|make|render|output|return|edit|modify|update)\b[^\n.!?;]{1,160}\b(?:as|in)\s+(?:an?\s+)?svg\b|(?:生成|绘制|创建|设计|制作|输出|给我|编辑|修改|修复)\s*(?:(?:一个|一张|这个|该)\s*)?SVG|(?:生成|绘制|制作)[^。！?\n]{1,40}(?:为|成)\s*SVG`)
	// A separate format instruction is not enough: the preceding request must
	// explicitly name a visual deliverable, not e.g. a parser or test fixture.
	svgFormat          = regexp.MustCompile(`(?i)^\s*(?:please[ \t]+)?(?:generate|create|draw|design|produce|make|render)[ \t]+(?:(?:an?|the)[ \t]+)?(?:(?:small|large|simple|flat|minimal(?:ist)?|monochrome|outlined|filled|rounded|solid|transparent|black|white|red|green|blue|yellow|orange|purple|gray|grey|pink|brown)[ \t]+){0,3}(?:icon|logo|illustration|diagram|chart|circle|square|rectangle|triangle|line|shape|graphic|badge)\b(?:[ \t]+(?:with|using|in|on)[ \t]+[^.!?;\n"“”]{1,100})?[ \t]*(?:[.!;]\s*|\r?\n\s*)output[ \t]+format[ \t]*:[ \t]*svg[ \t]*[.!]?\s*$`)
	svgProse           = regexp.MustCompile(`(?i)\b(?:tutorial|guide|article|essay|documentation|explanation|summary)\b|教程|文档|说明文|讲解`)
	svgQuestion        = regexp.MustCompile(`(?i)\b(?:what is|what are|why (?:is|are|does)|explain|compare|difference between|should i use|how (?:do|does|to|can i))\b|是什么|什么意思|有什么区别|区别|对比|比较|为什么|如何选择|怎么选|哪个好`)
	svgBitmap          = regexp.MustCompile(`(?i)\b(?:png|jpe?g|webp|gif|bitmap|raster|screenshot)\b|位图|截图|导出图片文件`)
	svgNegatedBitmapZH = regexp.MustCompile(`(?i)(?:不要|不需要|不用|不是|并非|而非|而不是|别用|别生成|别输出|别导出|无需|勿用|禁止(?:使用|生成|输出|导出)?|非)\s*(?:(?:生成|输出|导出|制作|画|转成|转为|保存为|使用|要)\s*)?(?:(?:一张|一个|任何)\s*)?(?:(?:png|jpe?g|webp|gif|bitmap|raster|screenshot|位图|截图|导出图片文件)(?:\s*(?:格式|图片|文件))?(?:\s*(?:或|或者|和|与|及|、|,|，|/|\\)\s*(?:(?:png|jpe?g|webp|gif|bitmap|raster|screenshot|位图|截图|导出图片文件)(?:\s*(?:格式|图片|文件))?))*)`)
	svgNegatedBitmapEN = regexp.MustCompile(`(?i)\b(?:not(?:\s+as)?|no|without|instead\s+of|rather\s+than|never|avoid|(?:do\s+not|don't|dont)\s+(?:use|generate|create|output|export|render|return|make|save(?:\s+as)?))\s+(?:(?:an?|any)\s+)?(?:(?:png|jpe?g|webp|gif|bitmap|raster|screenshot)(?:\s+(?:format|image|file)s?)?(?:\s*(?:,|/|(?:\s*,?\s*(?:or|and|nor)\s+))\s*(?:(?:an?|any)\s+)?(?:png|jpe?g|webp|gif|bitmap|raster|screenshot)(?:\s+(?:format|image|file)s?)?)*)\b`)
	svgEdit            = regexp.MustCompile(`(?i)\b(?:edit|modify|update|fix|revise)\b|编辑|修改|调整|修复`)
	svgInline          = regexp.MustCompile(`(?is)<svg(?:\s|>).*?</svg\s*>`)
	svgOpeningTag      = regexp.MustCompile(`(?i)<svg(?:\s|>|$)`)
	svgClosingTag      = regexp.MustCompile(`(?i)</svg\b`)
	svgIndependent     = regexp.MustCompile(`(?i)\b(?:new task|independent task|standalone task|ignore (?:the )?(?:previous|earlier) (?:messages|conversation|context|task))\b|新任务|独立任务|与前文无关|忽略前文|不依赖上文`)
	svgDependency      = regexp.MustCompile(`(?i)\b(?:above|previous|earlier|prior|last (?:version|design|icon)|as before|same as|continue|again|attached|attachment|reference|uploaded|existing file|tool[_ -]?(?:use|result|call)|(?:use|call|invoke|run)\s+(?:(?:the|a|an|your)\s+)?(?:tools?|function|mcp|terminal|shell|bash|python)|(?:search|browse) (?:the )?(?:web|internet))\b|上[一个文面]|前面|沿用|继续|刚才|附件|上传|参考|调用|使用工具|联网|搜索网页`)
	svgSensitive       = regexp.MustCompile(`(?i)\b(?:sk-(?:ant-|proj-)?[a-z0-9_-]{12,}|gh[pousr]_[a-z0-9_]{12,}|akia[a-z0-9]{16}|bearer\s+\S+)|-----BEGIN [^-]*PRIVATE KEY-----|\b(?:api[ _-]?key|authorization|password|secret|access[ _-]?token|user[ _-]?id|account[ _-]?(?:id|uuid)|session[ _-]?id|cookie|x-anthropic-billing-header)\s*[=:]|[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}|身份证号|令牌[:：]|密钥[:：]|密码[:：]`)
	svgReference       = regexp.MustCompile(`(?i)https?://|(?:file|data):|\b(?:src|href)\s*=\s*["']?[^#\s]|\]\(|(?:^|[\s"'(])(?:[~.]?/|[a-z]:\\)[\w.-]|\b[\w.-]+\.(?:svg|pdf|zip|json|txt)\b|<!DOCTYPE|<!ENTITY`)
)

func hasSVGOutputIntent(text string) bool {
	// Permit compact Chinese text such as “生成SVG图标” but not an arbitrary
	// English word that merely contains those three letters.
	direct := svgDirectDeliverable.FindStringIndex(text)
	isDirectArtifact := direct != nil && !svgSoftwareSubject.MatchString(text[direct[1]:])
	return (isDirectArtifact || svgDeliverable.MatchString(text) || svgFormat.MatchString(text)) && !svgProse.MatchString(text) && !svgQuestion.MatchString(text)
}

// hasRequestedBitmapTarget returns true when a bitmap format is requested rather
// than explicitly excluded (e.g. "生成 SVG 图标，不要 PNG" vs "只生成 PNG").
func hasRequestedBitmapTarget(text string) bool {
	cleaned := svgNegatedBitmapZH.ReplaceAllString(text, " ")
	cleaned = svgNegatedBitmapEN.ReplaceAllString(cleaned, " ")
	return svgBitmap.MatchString(cleaned)
}

// decodeSVGValue rejects duplicate members at every depth, including in
// fields that may later be dropped. Bound work independently of ingress limits.
func decodeSVGValue(dec *json.Decoder, depth int) (any, bool) {
	if depth > 64 {
		return nil, false
	}
	token, err := dec.Token()
	if err != nil {
		return nil, false
	}
	switch token {
	case json.Delim('{'):
		obj := make(map[string]any)
		for dec.More() {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return nil, false
			}
			if _, duplicate := obj[name]; duplicate {
				return nil, false
			}
			value, ok := decodeSVGValue(dec, depth+1)
			if !ok {
				return nil, false
			}
			obj[name] = value
		}
		end, err := dec.Token()
		return obj, err == nil && end == json.Delim('}')
	case json.Delim('['):
		arr := make([]any, 0)
		for dec.More() {
			value, ok := decodeSVGValue(dec, depth+1)
			if !ok {
				return nil, false
			}
			arr = append(arr, value)
		}
		end, err := dec.Token()
		return arr, err == nil && end == json.Delim(']')
	case json.Delim('}'), json.Delim(']'):
		return nil, false
	default:
		return token, true
	}
}

func svgText(content any, cleanSystem bool) (any, string, bool) {
	clean := func(s string) string {
		if cleanSystem {
			return requestidentity.NeutralizeSystemIdentity(s)
		}
		return s
	}
	if text, ok := content.(string); ok {
		text = clean(text)
		return text, text, true
	}
	parts, ok := content.([]any)
	if !ok || len(parts) == 0 {
		return nil, "", false
	}
	var texts []string
	out := make([]any, 0, len(parts))
	for _, part := range parts {
		obj, ok := part.(map[string]any)
		text, textOK := obj["text"].(string)
		if !ok || len(obj) != 2 || obj["type"] != "text" || !textOK || strings.TrimSpace(text) == "" {
			return nil, "", false
		}
		text = clean(text)
		if strings.TrimSpace(text) != "" {
			texts = append(texts, text)
			out = append(out, map[string]any{"type": "text", "text": text})
		}
	}
	return out, strings.Join(texts, "\n"), true
}

func svgSafeRetainedText(text string) bool {
	// A small fail-closed heuristic for common secrets and external references,
	// not a general PII/secret detector. The XML namespace is not a fetch URL.
	if strings.ContainsRune(text, '�') || svgSensitive.MatchString(text) {
		return false
	}
	text = strings.ReplaceAll(text, `xmlns="http://www.w3.org/2000/svg"`, "")
	text = strings.ReplaceAll(text, `xmlns='http://www.w3.org/2000/svg'`, "")
	return !svgReference.MatchString(text)
}

func svgPassiveTools(value any) bool {
	tools, ok := value.([]any)
	if !ok {
		return false
	}
	for _, value := range tools {
		tool, ok := value.(map[string]any)
		name, named := tool["name"].(string)
		if !ok || !named || name == "" {
			return false
		}
		schema, ok := tool["input_schema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			return false
		}
		for k, v := range tool {
			switch k {
			case "name", "input_schema":
			case "description":
				if _, ok := v.(string); !ok {
					return false
				}
			case "type":
				if v != "custom" {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

func svgSafeInlineDocument(source string) bool {
	dec := xml.NewDecoder(strings.NewReader(source))
	depth := 0
	for {
		token, err := dec.Token()
		if err != nil {
			return err == io.EOF && depth == 0
		}
		switch token := token.(type) {
		case xml.StartElement:
			if depth == 0 && (token.Name.Local != "svg" || token.Name.Space != "" && token.Name.Space != "http://www.w3.org/2000/svg") {
				return false
			}
			depth++
			switch strings.ToLower(token.Name.Local) {
			case "script", "style", "foreignobject", "iframe", "object", "embed", "link", "meta":
				return false
			}
			for _, attr := range token.Attr {
				name := strings.ToLower(attr.Name.Local)
				value := strings.TrimSpace(attr.Value)
				lowerValue := strings.ToLower(value)
				if strings.HasPrefix(name, "on") || name == "style" || name == "base" ||
					name == "src" || name == "href" && !strings.HasPrefix(value, "#") ||
					strings.Contains(lowerValue, "javascript:") ||
					strings.Contains(lowerValue, "url(") && !strings.HasPrefix(value, "url(#") {
					return false
				}
			}
		case xml.EndElement:
			depth--
			if depth == 0 {
				_, err := dec.Token()
				return err == io.EOF
			}
		case xml.Directive, xml.ProcInst:
			return false
		}
	}
}

// validateSVGArtifactOutput enforces that an upstream SVG specialty response
// reached a complete terminal state and contains at least one complete,
// well-formed, compliant SVG document without truncated/stray SVG tags.
func validateSVGArtifactOutput(text, stopReason string) bool {
	switch stopReason {
	case "end_turn", "stop_sequence":
	default:
		return false
	}
	matches := svgInline.FindAllString(text, -1)
	if len(matches) == 0 {
		return false
	}
	remainder := svgInline.ReplaceAllString(text, "")
	if svgOpeningTag.MatchString(remainder) || svgClosingTag.MatchString(remainder) {
		return false
	}
	for _, block := range matches {
		if !svgSafeInlineDocument(block) {
			return false
		}
	}
	return true
}

// rebuildGatewaySVGBody returns nil to leave the request on the ordinary route.
// The last user turn's string or typed text blocks are preserved, not summarized.
func rebuildGatewaySVGBody(body []byte, target string) []byte {
	if len(body) > 512<<10 || !utf8.Valid(body) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	value, ok := decodeSVGValue(dec, 0)
	obj, isObj := value.(map[string]any)
	if model, modelOK := obj["model"].(string); !ok || !isObj || !modelOK || model == "" {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	out := map[string]any{"model": target}
	maxTokens, ok := obj["max_tokens"].(json.Number)
	if !ok {
		return nil
	}
	if n, err := maxTokens.Int64(); err != nil || n <= 0 {
		return nil
	}
	out["max_tokens"] = maxTokens
	var task string
	for key, value := range obj {
		switch key {
		case "model", "max_tokens":
		case "messages":
			messages, ok := value.([]any)
			if !ok || len(messages) == 0 {
				return nil
			}
			for i, value := range messages {
				msg, ok := value.(map[string]any)
				role, validRole := msg["role"].(string)
				if !ok || len(msg) != 2 || !validRole || (role != "user" && role != "assistant") {
					return nil
				}
				content, text, ok := svgText(msg["content"], false)
				if !ok {
					return nil
				}
				if i == len(messages)-1 {
					if role != "user" || (i > 0 && !svgIndependent.MatchString(text)) {
						return nil
					}
					task = text
					out[key] = []any{map[string]any{"role": "user", "content": content}}
				}
			}
		case "system":
			content, text, ok := svgText(value, true)
			if !ok || !svgSafeRetainedText(text) || svgDependency.MatchString(text) {
				return nil
			}
			if strings.TrimSpace(text) != "" {
				out[key] = content
			}
		case "stream":
			if _, ok := value.(bool); !ok {
				return nil
			}
			out[key] = value
		case "temperature", "top_p", "top_k":
			n, ok := value.(json.Number)
			if !ok {
				return nil
			}
			if key == "top_k" {
				if k, err := n.Int64(); err != nil || k < 0 {
					return nil
				}
			} else if f, err := n.Float64(); err != nil || f < 0 || f > 1 {
				return nil
			}
			out[key] = value
		case "stop_sequences":
			stops, ok := value.([]any)
			if !ok {
				return nil
			}
			for _, stop := range stops {
				if s, ok := stop.(string); !ok || !svgSafeRetainedText(s) {
					return nil
				}
			}
			out[key] = value
		case "output_config":
			cfg, ok := value.(map[string]any)
			effort, effortOK := cfg["effort"].(string)
			if !ok || !effortOK || len(cfg) != 1 || service.NormalizeClaudeOutputEffort(effort) == nil {
				return nil
			}
			out[key] = value
		case "metadata":
			meta, ok := value.(map[string]any)
			if !ok || len(meta) > 1 {
				return nil
			}
			if _, ok := meta["user_id"].(string); len(meta) == 1 && !ok {
				return nil
			}
		case "tools":
			if !svgPassiveTools(value) {
				return nil
			}
		case "tool_choice":
			choice, ok := value.(map[string]any)
			if !ok || len(choice) != 1 || (choice["type"] != "auto" && choice["type"] != "none") {
				return nil
			}
		default:
			return nil
		}
	}
	// Ignore only known independence phrases for reference detection, not in
	// the retained task. An edit must carry the actual inline SVG this turn.
	withoutIndependence := svgIndependent.ReplaceAllString(task, "")
	for _, inline := range svgInline.FindAllString(task, -1) {
		if !svgSafeInlineDocument(inline) {
			return nil
		}
	}
	instruction := svgInline.ReplaceAllString(withoutIndependence, " SVG ")
	if !hasSVGOutputIntent(instruction) || hasRequestedBitmapTarget(instruction) ||
		svgDependency.MatchString(instruction) || !svgSafeRetainedText(task) ||
		svgEdit.MatchString(instruction) && !svgInline.MatchString(task) {
		return nil
	}
	wire, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return wire
}
