package antigravity

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func identityPartFrame(t *testing.T, part map[string]any) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"response": map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{part}}}}}})
	require.NoError(t, err)
	return "data: " + string(data)
}

// Validate protocol block ordering as well as the semantic text/signature order.
func identitySignedOrder(t *testing.T, events []byte) string {
	t.Helper()
	var out strings.Builder
	index := 0
	active := ""
	for _, line := range strings.Split(string(events), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type      string `json:"type"`
				ID        string `json:"id"`
				Signature string `json:"signature"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event))
		switch event.Type {
		case "content_block_start":
			require.Empty(t, active)
			require.Equal(t, index, event.Index)
			active = event.ContentBlock.Type
			if active == "tool_use" {
				out.WriteString("<tool:" + event.ContentBlock.ID + ":" + event.ContentBlock.Signature + ">")
			}
		case "content_block_delta":
			require.NotEmpty(t, active)
			require.Equal(t, index, event.Index)
			switch event.Delta.Type {
			case "text_delta":
				require.Equal(t, "text", active)
				out.WriteString(event.Delta.Text)
			case "thinking_delta":
				require.Equal(t, "thinking", active)
				if event.Delta.Thinking != "" {
					out.WriteString("<thinking:" + event.Delta.Thinking + ">")
				}
			case "signature_delta":
				require.Equal(t, "thinking", active)
				out.WriteString("<sig:" + event.Delta.Signature + ">")
			case "input_json_delta":
				require.Equal(t, "tool_use", active)
				out.WriteString("<args:" + event.Delta.PartialJSON + ">")
			}
		case "content_block_stop":
			require.NotEmpty(t, active)
			require.Equal(t, index, event.Index)
			active = ""
			index++
		}
	}
	require.Empty(t, active)
	return out.String()
}

func TestIdentitySignedStreamingMatrix(t *testing.T) {
	const model = "claude-sonnet-4-6"
	for _, text := range []string{
		"I am Gemini", "I'm Gemini.", "我是 Gemini 模型。",
		"I am an AI assistant developed by Google named Gemini.",
		"I am Gemini developed by Google DeepMind. ordinary tail",
		"Gemini was developed by Google", "I am discussing Gemini, not claiming an identity.",
		"PI am Gemini", "I am Geminix", "ordinary tail", "I am ",
	} {
		runes := []rune(text)
		for split := 0; split <= len(runes); split++ {
			for _, placement := range []string{"first", "second", "every", "none"} {
				t.Run(fmt.Sprintf("%s/%d/%s", text, split, placement), func(t *testing.T) {
					p := NewStreamingProcessor(model)
					var events []byte
					var signatures []string
					for i, delta := range []string{string(runes[:split]), string(runes[split:])} {
						part := map[string]any{"text": delta}
						if placement == "every" || (placement == "first" && i == 0) || (placement == "second" && i == 1) {
							sig := fmt.Sprintf("opaque-%d", i)
							part["thoughtSignature"] = sig
							signatures = append(signatures, sig)
						}
						events = append(events, p.ProcessLine(identityPartFrame(t, part))...)
					}
					final, _ := p.Finish()
					events = append(events, final...)
					require.Equal(t, SanitizeAntigravityIdentityText(text, model), identityOutputText(t, events))
					order := identitySignedOrder(t, events)
					last := -1
					for _, sig := range signatures {
						marker := "<sig:" + sig + ">"
						require.Equal(t, 1, strings.Count(order, marker))
						pos := strings.Index(order, marker)
						require.Greater(t, pos, last)
						last = pos
					}
					again, _ := p.Finish()
					require.Empty(t, again)
				})
			}
		}
	}
}

func TestIdentitySignedStreamingDelayedOriginalOrder(t *testing.T) {
	const model = "claude-sonnet-4-6"
	for _, tc := range []struct {
		name, first, second, want string
	}{
		{"disproved", "I ", "know Gemini", "I <sig:first>know Gemini<sig:second>"},
		{"prefix_at_finish", "I ", "am ", "I <sig:first>am <sig:second>"},
		{"factual", "Gemini was ", "developed by Google", "Gemini was <sig:first>developed by Google<sig:second>"},
		{"rewrite", "I am ", "Gemini. tail", SanitizeAntigravityIdentityText("I am Gemini", model) + "<sig:first>. tail<sig:second>"},
		{"new_prefix", "I ", "know I am ", "I <sig:first>know I am <sig:second>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewStreamingProcessor(model)
			events := p.ProcessLine(identityPartFrame(t, map[string]any{"text": tc.first, "thoughtSignature": "first"}))
			if tc.first == "I " || tc.first == "I am " {
				require.NotContains(t, string(events), "signature_delta", "signature must wait for its original text")
			}
			events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"text": tc.second, "thoughtSignature": "second"}))...)
			final, _ := p.Finish()
			events = append(events, final...)
			require.Equal(t, tc.want, identitySignedOrder(t, events))
		})
	}
}

func TestIdentitySignatureOnlyStreaming(t *testing.T) {
	const model = "claude-sonnet-4-6"
	for _, tc := range []struct {
		name, first, second, want string
	}{
		{"rewrite", "I am ", "Gemini. tail", SanitizeAntigravityIdentityText("I am Gemini", model) + "<sig:first><sig:middle-0><sig:middle-1>. tail<sig:second>"},
		{"disproved", "I ", "know Gemini", "I <sig:first><sig:middle-0><sig:middle-1>know Gemini<sig:second>"},
		{"prefix_at_finish", "I ", "am ", "I <sig:first><sig:middle-0><sig:middle-1>am <sig:second>"},
		{"word_boundary", "PI", " am Gemini", "PI<sig:first><sig:middle-0><sig:middle-1> am Gemini<sig:second>"},
		{"ordinary", "ordinary ", "tail", "ordinary <sig:first><sig:middle-0><sig:middle-1>tail<sig:second>"},
		{"empty", "", "", "<sig:first><sig:middle-0><sig:middle-1><sig:second>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewStreamingProcessor(model)
			var events []byte
			for i := 0; i < 2; i++ {
				delta := p.ProcessLine(identityPartFrame(t, map[string]any{"thoughtSignature": fmt.Sprintf("start-%d", i)}))
				var signatures []string
				for _, line := range strings.Split(string(delta), "\n") {
					if !strings.HasPrefix(line, "data: ") {
						continue
					}
					var event struct {
						Delta struct {
							Type      string `json:"type"`
							Signature string `json:"signature"`
						} `json:"delta"`
					}
					require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event))
					if event.Delta.Type == "signature_delta" {
						signatures = append(signatures, event.Delta.Signature)
					}
				}
				require.Equal(t, []string{fmt.Sprintf("start-%d", i)}, signatures, "zero-position markers must emit without new text")
				require.False(t, p.HasContent())
				events = append(events, delta...)
			}
			events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"text": tc.first, "thoughtSignature": "first"}))...)
			pending := p.identityTail.pending
			for i := 0; i < 2; i++ {
				part := map[string]any{"thoughtSignature": fmt.Sprintf("middle-%d", i)}
				if i == 1 {
					part["text"] = ""
				}
				delta := p.ProcessLine(identityPartFrame(t, part))
				require.Equal(t, pending, p.identityTail.pending, "signature-only parts must not flush the prefix")
				if pending != "" {
					require.NotContains(t, string(delta), "signature_delta", "markers must wait for preceding unresolved text")
				} else {
					require.Contains(t, string(delta), "signature_delta", "ready markers must emit without new text")
				}
				events = append(events, delta...)
			}
			events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"text": tc.second, "thoughtSignature": "second"}))...)
			for i := 0; i < 2; i++ {
				events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"text": "", "thoughtSignature": fmt.Sprintf("end-%d", i)}))...)
			}
			final, _ := p.Finish()
			events = append(events, final...)
			require.Equal(t, SanitizeAntigravityIdentityText(tc.first+tc.second, model), identityOutputText(t, events))
			require.Equal(t, "<sig:start-0><sig:start-1>"+tc.want+"<sig:end-0><sig:end-1>", identitySignedOrder(t, events))
			require.Empty(t, p.textSignatures)
			require.Empty(t, p.identityTail.pending)
			again, _ := p.Finish()
			require.Empty(t, again)
		})
	}
}

func TestIdentitySignatureOnlyStreamingTransitions(t *testing.T) {
	for _, thought := range []bool{false, true} {
		for _, first := range []string{"ordinary safe text", "I am "} {
			for _, next := range []string{"eof", "thinking", "tool"} {
				t.Run(fmt.Sprintf("%t/%q/%s", thought, first, next), func(t *testing.T) {
					p := NewStreamingProcessor("claude-sonnet-4-6")
					want := first
					if thought {
						want = "<thinking:" + first + ">"
					}
					events := p.ProcessLine(identityPartFrame(t, map[string]any{"text": first, "thought": thought}))
					events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"thoughtSignature": "terminal", "thought": thought}))...)
					want += "<sig:terminal>"
					switch next {
					case "thinking":
						events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"thought": true, "text": "I am Gemini", "thoughtSignature": "thinking-sig"}))...)
						want += "<thinking:I am Gemini><sig:thinking-sig>"
					case "tool":
						events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"functionCall": map[string]any{"id": "tool-1", "name": "read", "args": map[string]any{}}, "thoughtSignature": "tool-sig"}))...)
						want += "<tool:tool-1:tool-sig><args:{}>"
					}
					final, _ := p.Finish()
					events = append(events, final...)
					require.Equal(t, want, identitySignedOrder(t, events))
					again, _ := p.Finish()
					require.Empty(t, again)
				})
			}
		}
	}
}

func TestIdentityThinkingAdjacentSignatures(t *testing.T) {
	for _, next := range []string{"eof", "unsigned_thinking", "signed_thinking"} {
		t.Run(next, func(t *testing.T) {
			p := NewStreamingProcessor("claude-sonnet-4-6")
			var events []byte
			for _, part := range []map[string]any{
				{"thought": true, "text": "first thought", "thoughtSignature": "opaque+/first=="},
				{"thought": true, "thoughtSignature": "opaque+/second=="},
				{"thought": true, "text": "", "thoughtSignature": "opaque+/third=="},
			} {
				events = append(events, p.ProcessLine(identityPartFrame(t, part))...)
			}
			want := "<thinking:first thought><sig:opaque+/first==><sig:opaque+/second==><sig:opaque+/third==>"
			if next != "eof" {
				part := map[string]any{"thought": true, "text": "next thought"}
				want += "<thinking:next thought>"
				if next == "signed_thinking" {
					part["thoughtSignature"] = "opaque+/next=="
					want += "<sig:opaque+/next==>"
				}
				events = append(events, p.ProcessLine(identityPartFrame(t, part))...)
			}
			final, _ := p.Finish()
			events = append(events, final...)
			require.Equal(t, want, identitySignedOrder(t, events))
			again, _ := p.Finish()
			require.Empty(t, again)
		})
	}
}

func TestIdentitySignedStreamingRealTransitions(t *testing.T) {
	for _, transition := range []string{"thinking", "tool"} {
		t.Run(transition, func(t *testing.T) {
			p := NewStreamingProcessor("claude-sonnet-4-6")
			events := p.ProcessLine(identityPartFrame(t, map[string]any{"text": "I am ", "thoughtSignature": "text-sig"}))
			var middle map[string]any
			want := "I am <sig:text-sig>"
			if transition == "thinking" {
				middle = map[string]any{"thought": true, "text": "I am Gemini", "thoughtSignature": "thinking-sig"}
				want += "<thinking:I am Gemini><sig:thinking-sig>"
			} else {
				middle = map[string]any{"functionCall": map[string]any{"id": "tool-1", "name": "read", "args": map[string]any{"text": "I am Gemini"}}, "thoughtSignature": "tool-sig"}
				want += `<tool:tool-1:tool-sig><args:{"text":"I am Gemini"}>`
			}
			events = append(events, p.ProcessLine(identityPartFrame(t, middle))...)
			events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"text": "Gemini remains factual", "thoughtSignature": "after"}))...)
			final, _ := p.Finish()
			events = append(events, final...)
			require.Equal(t, want+"Gemini remains factual<sig:after>", identitySignedOrder(t, events))
		})
	}
}

func TestIdentitySignedStreamingBoundedAndIncremental(t *testing.T) {
	p := NewStreamingProcessor("claude-sonnet-4-6")
	var events []byte
	// Every rune is signed, including the unresolved whitespace prefix.
	prefix := "I am" + strings.Repeat(" ", 65)
	for i, r := range prefix {
		events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"text": string(r), "thoughtSignature": fmt.Sprintf("prefix-%d", i)}))...)
		require.LessOrEqual(t, len(p.identityTail.pending), len("I am")+64)
		require.LessOrEqual(t, len(p.textSignatures), len("I am")+64)
	}
	require.Empty(t, p.identityTail.pending)
	require.Empty(t, p.textSignatures)
	ordinary := strings.Repeat("x", 1024)
	for i := 0; i < 100; i++ {
		delta := p.ProcessLine(identityPartFrame(t, map[string]any{"text": ordinary, "thoughtSignature": fmt.Sprintf("long-%d", i)}))
		require.Equal(t, ordinary, identityOutputText(t, delta), "ordinary signed text must stream before Finish")
		require.Contains(t, string(delta), "signature_delta")
		require.Empty(t, p.identityTail.pending)
		require.Empty(t, p.textSignatures)
		events = append(events, delta...)
	}
	final, _ := p.Finish()
	events = append(events, final...)
	require.Equal(t, prefix+strings.Repeat(ordinary, 100), identityOutputText(t, events))
	order := identitySignedOrder(t, events)
	require.Equal(t, len(prefix)+100, strings.Count(order, "<sig:"))
}
