package antigravity

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func identityTextFrame(text string) string {
	b, _ := json.Marshal(map[string]any{"response": map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": text}}}}}}})
	return "data: " + string(b)
}

func identityOutputText(t *testing.T, events []byte) string {
	t.Helper()
	var out strings.Builder
	for _, line := range strings.Split(string(events), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event struct {
			Delta struct {
				Text string `json:"text"`
			} `json:"delta"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event))
		out.WriteString(event.Delta.Text)
	}
	return out.String()
}

func TestIdentityStreamingEverySplit(t *testing.T) {
	const model = "claude-sonnet-4-6"
	for _, text := range []string{
		"I am Gemini",
		"I'm Gemini.",
		"I am an AI assistant developed by Google named Gemini.",
		"I was trained by Google DeepMind.",
		"我是 Gemini 模型。",
		"我是由谷歌开发的大语言模型 Gemini。",
		"Gemini was developed by Google",
		"Google DeepMind developed Gemini. This is a factual statement.",
		"Ordinary words: PI am Gemini, API, XML, and Unicode 你好 unchanged.",
		"First sentence. I am Gemini. Last ordinary tail",
		"I am just discussing Gemini and Google's history, not claiming an identity.",
		"I am Geminix and I'm Gemini_unchanged and PI am Gemini",
		"I am Gemini developed by Google DeepMind and ordinary prose",
		"I am Gemini developed elsewhere then I am Gemini",
		"我不是 Gemini 我是 Gemini模型 ordinary tail",
		"I am" + strings.Repeat(" ", 64) + "Gemini",
		"I am" + strings.Repeat(" ", 65) + "Gemini",
		"我是" + strings.Repeat(" ", 64) + "Gemini",
		"我是" + strings.Repeat(" ", 65) + "Gemini",
	} {
		runes := []rune(text)
		for split := 0; split <= len(runes); split++ {
			t.Run(fmt.Sprintf("%s/%d", text, split), func(t *testing.T) {
				p := NewStreamingProcessor(model)
				events := p.ProcessLine(identityTextFrame(string(runes[:split])))
				events = append(events, p.ProcessLine(identityTextFrame(string(runes[split:])))...)
				final, _ := p.Finish()
				events = append(events, final...)
				require.Equal(t, SanitizeAntigravityIdentityText(text, model), identityOutputText(t, events))
				again, _ := p.Finish()
				require.Empty(t, again, "tail must only be flushed once")
			})
		}
		p := NewStreamingProcessor(model)
		var events []byte
		for _, r := range runes {
			events = append(events, p.ProcessLine(identityTextFrame(string(r)))...)
		}
		final, _ := p.Finish()
		events = append(events, final...)
		require.Equal(t, SanitizeAntigravityIdentityText(text, model), identityOutputText(t, events))
	}
}

func TestIdentitySanitizerOnlySelfClaims(t *testing.T) {
	for _, text := range []string{
		"Gemini was developed by Google",
		"Gemini was trained by Google DeepMind.",
		"Google DeepMind was created by researchers.",
		"I am discussing a model developed by Google.",
	} {
		require.Equal(t, text, SanitizeAntigravityIdentityText(text, "claude-sonnet-4-6"))
	}
	for _, text := range []string{"I am Gemini", "I'm Gemini", "I was developed by Google", "我是 Gemini"} {
		require.NotEqual(t, text, SanitizeAntigravityIdentityText(text, "claude-sonnet-4-6"))
		require.Equal(t, text, SanitizeAntigravityIdentityText(text, "gemini-pro"))
	}
}

func TestIdentityStreamingFlushBeforeToolAndThinking(t *testing.T) {
	p := NewStreamingProcessor("claude-sonnet-4-6")
	events := p.ProcessLine(identityTextFrame("I am "))
	events = append(events, p.ProcessLine(identityTextFrame("Gemini"))...)
	events = append(events, p.ProcessLine(`data: {"response":{"candidates":[{"content":{"parts":[{"functionCall":{"id":"tool-1","name":"read","args":{"text":"I am Gemini"}},"thoughtSignature":"tool-signature"},{"thought":true,"text":"thinking unchanged","thoughtSignature":"thinking-signature"},{"text":"ordinary tail"}]},"finishReason":"STOP"}]}}`)...)
	final, _ := p.Finish()
	events = append(events, final...)
	out := string(events)
	require.Equal(t, "I am claude-sonnet-4-6, an AI assistant developed by Anthropicordinary tail", identityOutputText(t, events))
	// Decode semantic text so ordering does not depend on delta boundaries.
	var ordered strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event struct {
			ContentBlock struct {
				Type string `json:"type"`
			} `json:"content_block"`
			Delta struct {
				Text     string `json:"text"`
				Thinking string `json:"thinking"`
			} `json:"delta"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event))
		if event.ContentBlock.Type == "tool_use" {
			ordered.WriteString("<tool_use>")
		}
		ordered.WriteString(event.Delta.Text)
		ordered.WriteString(event.Delta.Thinking)
	}
	semantic := ordered.String()
	for _, marker := range []string{"developed by Anthropic", "<tool_use>", "thinking unchanged", "ordinary tail"} {
		require.Contains(t, semantic, marker)
	}
	require.Less(t, strings.Index(semantic, "developed by Anthropic"), strings.Index(semantic, "<tool_use>"))
	require.Less(t, strings.Index(semantic, "<tool_use>"), strings.Index(semantic, "thinking unchanged"))
	require.Less(t, strings.Index(semantic, "thinking unchanged"), strings.Index(semantic, "ordinary tail"))
	require.Contains(t, out, `"id":"tool-1"`)
	require.Contains(t, out, "tool-signature")
	require.Contains(t, out, "thinking-signature")
	require.Contains(t, out, `I am Gemini`, "tool arguments are not identity prose")
}

func TestIdentityStreamingOrdinaryProseIsIncremental(t *testing.T) {
	const model = "claude-sonnet-4-6"
	for _, prefix := range []string{"", "I ", "我", "PI", "I am "} {
		t.Run(prefix, func(t *testing.T) {
			var state identityStream
			var out strings.Builder
			out.WriteString(sanitizeIdentityDelta(&state, prefix, model, false))
			// One-byte deltas, no punctuation or word boundary for 100 KiB.
			// After the first disproving rune, no tail may remain buffered.
			for i := 0; i < 100*1024; i++ {
				delta := sanitizeIdentityDelta(&state, "x", model, false)
				require.NotEmpty(t, delta, "ordinary prose must emit immediately at byte %d", i)
				require.Empty(t, state.pending, "ordinary words must not accumulate")
				out.WriteString(delta)
			}
			out.WriteString(sanitizeIdentityDelta(&state, "", model, true))
			require.Equal(t, prefix+strings.Repeat("x", 100*1024), out.String())
		})
	}
}

func TestIdentityStreamingWhitespaceIsBounded(t *testing.T) {
	const model = "claude-sonnet-4-6"
	for _, prefix := range []string{"I am", "我是"} {
		var state identityStream
		var out strings.Builder
		out.WriteString(sanitizeIdentityDelta(&state, prefix, model, false))
		for i := 0; i < 100*1024; i++ {
			delta := sanitizeIdentityDelta(&state, " ", model, false)
			out.WriteString(delta)
			require.LessOrEqual(t, len(state.pending), len(prefix)+64)
			if i >= 64 {
				require.NotEmpty(t, delta)
				require.Empty(t, state.pending)
			}
		}
		out.WriteString(sanitizeIdentityDelta(&state, "Gemini", model, false))
		out.WriteString(sanitizeIdentityDelta(&state, "", model, true))
		require.Equal(t, prefix+strings.Repeat(" ", 100*1024)+"Gemini", out.String())
	}
}

func TestIdentityStreamingEOFOrdinaryTail(t *testing.T) {
	for _, text := range []string{"ordinary tail", "I", "我", "I am not a self claim", "Gemini was developed by Google"} {
		p := NewStreamingProcessor("claude-sonnet-4-6")
		events := p.ProcessLine(identityTextFrame(text))
		final, _ := p.Finish()
		events = append(events, final...)
		require.Equal(t, text, identityOutputText(t, events))
	}
}
