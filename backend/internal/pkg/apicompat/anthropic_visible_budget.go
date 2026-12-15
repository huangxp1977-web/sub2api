package apicompat

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/tiktoken-go/tokenizer"
)

var gptVisibleCodec = sync.OnceValues(func() (tokenizer.Codec, error) { return tokenizer.Get(tokenizer.O200kBase) })

type gptVisibleBudget struct {
	remainingLimit int
	text           string
	cut            bool
}

// NewAnthropicLocalText applies local controls only to client-visible GPT text.
// GPT/Codex cannot be relied on to enforce budgets below its minimum of 16.
func NewAnthropicLocalText(stops []string, maxTokens int) (*AnthropicLocalStop, error) {
	f, err := NewAnthropicLocalStop(stops)
	if err != nil {
		return nil, err
	}
	if maxTokens > 0 && maxTokens < 16 {
		if f == nil {
			f = &AnthropicLocalStop{}
		}
		f.budget = &gptVisibleBudget{remainingLimit: maxTokens}
	}
	return f, nil
}

func (b *gptVisibleBudget) accept(next string) string {
	if b == nil || next == "" {
		return next
	}
	if b.cut {
		return ""
	}
	codec, err := gptVisibleCodec()
	if err != nil {
		b.cut = true
		return ""
	}
	candidate := b.text + next
	full := len(candidate) <= 4096
	if !full {
		n := 4096
		for !utf8.RuneStart(candidate[n]) {
			n--
		}
		candidate = candidate[:n]
	}
	_, parts, err := codec.Encode(candidate)
	if err != nil {
		b.cut = true
		return ""
	}
	if full && len(parts) <= b.remainingLimit {
		b.text = candidate
		return next
	}
	b.cut = true
	prefix := strings.Join(parts[:min(len(parts), b.remainingLimit)], "")
	for len(prefix) > len(b.text) {
		if utf8.ValidString(prefix) && strings.HasPrefix(candidate, prefix) {
			if n, err := codec.Count(prefix); err == nil && n <= b.remainingLimit {
				return prefix[len(b.text):]
			}
		}
		_, size := utf8.DecodeLastRuneInString(prefix)
		prefix = prefix[:len(prefix)-size]
	}
	return ""
}

func (f *AnthropicLocalStop) output(text string) string { return f.budget.accept(f.accept(text)) }
func (f *AnthropicLocalStop) outputTail() string        { return f.budget.accept(f.flush()) }

// LocalTerminal changes only an otherwise normal text terminal.
func (f *AnthropicLocalStop) LocalTerminal(reason string) (string, *string, bool) {
	if f == nil || (reason != "end_turn" && reason != "max_tokens" && reason != "stop_sequence") {
		return reason, nil, false
	}
	if f.budget != nil && f.budget.cut {
		return "max_tokens", nil, true
	}
	if f.matched != "" {
		return "stop_sequence", &f.matched, true
	}
	return reason, nil, false
}
