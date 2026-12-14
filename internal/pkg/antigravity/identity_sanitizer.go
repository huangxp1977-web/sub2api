package antigravity

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode/utf8"
)

var (
	// Recognized grammar whitespace is deliberately limited to 64 characters per
	// run, in both whole-text and streaming matching. Longer runs remain prose;
	// they are never truncated. This bounds retained partial identity claims.
	// 中文自称正则
	reZhCreator = regexp.MustCompile(`(?i)我是[\s]{0,64}(?:由[\s]{0,64})?(?:Google|谷歌)[\s]{0,64}(?:开发|训练)[\s]{0,64}的[\s]{0,64}(?:大语言模型[\s]{0,64})?(?:Gemini|双子座)?`)
	reZhName    = regexp.MustCompile(`(?i)我是[\s]{0,64}(?:Gemini|双子座)[\s]{0,64}(?:模型)?`)

	// 英文自称正则
	reEnIAmGemini          = regexp.MustCompile(`(?i)\bI am\s{1,64}(?:an\s{1,64}AI\s{1,64}assistant\s{1,64}developed\s{1,64}by\s{1,64}Google\s{1,64}named\s{1,64})?Gemini\b(?:\s{1,64}(?:developed|trained|created)\s{1,64}by\s{1,64}Google(?:\s{1,64}DeepMind)?\b)?`)
	reEnImGemini  = regexp.MustCompile(`(?i)\bI'm\s{1,64}Gemini\b(?:\s{1,64}(?:developed|trained|created)\s{1,64}by\s{1,64}Google(?:\s{1,64}DeepMind)?\b)?`)
	reEnDevBy     = regexp.MustCompile(`(?i)\b(?:I am|I'm|I was)\s{1,64}(?:(?:an?\s{1,64})?(?:AI\s{1,64}assistant|language\s{1,64}model)\s{1,64})?(?:developed|trained|created)\s{1,64}by\s{1,64}Google(?:\s{1,64}DeepMind)?\b`)
	identityPrefixProgram = compileIdentityPrefixProgram()
	identityAnchoredRules = []*regexp.Regexp{
		regexp.MustCompile(`\A(?:` + reZhCreator.String() + `)`),
		regexp.MustCompile(`\A(?:` + reZhName.String() + `)`),
		regexp.MustCompile(`\A(?:` + reEnIAmGemini.String() + `)`),
		regexp.MustCompile(`\A(?:` + reEnImGemini.String() + `)`),
		regexp.MustCompile(`\A(?:` + reEnDevBy.String() + `)`),
	}
)

func compileIdentityPrefixProgram() *syntax.Prog {
	var patterns []string
	for _, re := range []*regexp.Regexp{reZhCreator, reZhName, reEnIAmGemini, reEnImGemini, reEnDevBy} {
		patterns = append(patterns, "(?:"+re.String()+")")
	}
	re, err := syntax.Parse(strings.Join(patterns, "|"), syntax.Perl)
	if err != nil {
		panic(err)
	}
	prog, err := syntax.Compile(re.Simplify())
	if err != nil {
		panic(err)
	}
	return prog
}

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
	text = reEnDevBy.ReplaceAllString(text, "I am an AI assistant developed by Anthropic")

	return text
}

// identityStream retains only a live grammar prefix and the preceding rune for
// RE2's ASCII word-boundary semantics. Ordinary words need no buffering.
type identityStream struct {
	pending string
	before  rune
	started bool
}

// identityCanExtend runs the same bounded grammar as the whole-text regexes.
// Empty-width assertions at the unknown right edge remain live until the next
// rune arrives. A completed match alone does not require further buffering.
func identityCanExtend(text string, before rune) bool {
	prog := identityPrefixProgram
	states := []uint32{uint32(prog.Start)}
	for _, r := range text {
		var next []uint32
		seen := make(map[uint32]bool)
		var step func(uint32)
		step = func(pc uint32) {
			if seen[pc] {
				return
			}
			seen[pc] = true
			inst := &prog.Inst[pc]
			switch inst.Op {
			case syntax.InstAlt, syntax.InstAltMatch:
				step(inst.Out)
				step(inst.Arg)
			case syntax.InstCapture, syntax.InstNop:
				step(inst.Out)
			case syntax.InstEmptyWidth:
				if syntax.EmptyOp(inst.Arg)&syntax.EmptyOpContext(before, r) == syntax.EmptyOp(inst.Arg) {
					step(inst.Out)
				}
			case syntax.InstRune, syntax.InstRune1, syntax.InstRuneAny, syntax.InstRuneAnyNotNL:
				if inst.MatchRune(r) {
					next = append(next, inst.Out)
				}
			}
		}
		for _, pc := range states {
			step(pc)
		}
		states = next
		if len(states) == 0 {
			return false
		}
		before = r
	}
	var live func(uint32) bool
	live = func(pc uint32) bool {
		inst := &prog.Inst[pc]
		switch inst.Op {
		case syntax.InstAlt, syntax.InstAltMatch:
			return live(inst.Out) || live(inst.Arg)
		case syntax.InstCapture, syntax.InstNop:
			return live(inst.Out)
		case syntax.InstMatch, syntax.InstFail:
			return false
		default:
			return true
		}
	}
	for _, pc := range states {
		if live(pc) {
			return true
		}
	}
	return false
}

func sanitizeIdentityDelta(state *identityStream, text, targetModel string, flush bool) string {
	if !strings.HasPrefix(targetModel, "claude-") {
		return text
	}
	text = state.pending + text
	state.pending = ""
	before := state.before
	if !state.started {
		before = -1
	}
	var out strings.Builder
	for len(text) > 0 {
		r, size := utf8.DecodeRuneInString(text)
		candidate := r == '我' || ((r == 'I' || r == 'i') && !syntax.IsWordChar(before))
		if candidate && !flush && identityCanExtend(text, before) {
			// Clone so a small prefix cannot pin a large upstream delta in RAM.
			state.pending = strings.Clone(text)
			break
		}
		matched := false
		if candidate {
			for i, repl := range []string{
				"我是由 Anthropic 开发的 " + targetModel,
				"我是 " + targetModel,
				"I am " + targetModel + ", an AI assistant developed by Anthropic",
				"I'm " + targetModel,
				"I am an AI assistant developed by Anthropic",
			} {
				if loc := identityAnchoredRules[i].FindStringIndex(text); loc != nil {
					out.WriteString(repl)
					before, _ = utf8.DecodeLastRuneInString(repl)
					text = text[loc[1]:]
					matched = true
					break
				}
			}
		}
		if !matched {
			out.WriteString(text[:size])
			before = r
			text = text[size:]
		}
		state.started = true
	}
	state.before = before
	if flush {
		*state = identityStream{}
	}
	return out.String()
}
