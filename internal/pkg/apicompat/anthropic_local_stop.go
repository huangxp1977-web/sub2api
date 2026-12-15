package apicompat

import (
	"errors"
	"unicode/utf8"
)

const (
	maxLocalStopSequences = 32
	maxLocalStopBytes     = 1024
)

// AnthropicLocalStop implements client-visible text stopping for a Responses
// upstream that does not support custom stops. It never edits upstream usage.
// A fresh instance is required for each attempt.
type AnthropicLocalStop struct {
	patterns  []anthropicLocalStopPattern
	pending   string
	matched   string
	textIndex *int
	budget    *gptVisibleBudget
}

type anthropicLocalStopPattern struct {
	text   string
	prefix []int
}

// ValidateAnthropicLocalStopSequences checks the local Responses bridge's stop
// parameters without constructing the response filter.
func ValidateAnthropicLocalStopSequences(stops []string) error {
	if len(stops) > maxLocalStopSequences {
		return errors.New("stop_sequences supports at most 32 sequences on this route")
	}
	for _, s := range stops {
		if len(s) == 0 || len(s) > maxLocalStopBytes || !utf8.ValidString(s) {
			return errors.New("each stop sequence must be nonempty UTF-8 and no longer than 1024 bytes on this route")
		}
	}
	return nil
}

func NewAnthropicLocalStop(stops []string) (*AnthropicLocalStop, error) {
	if err := ValidateAnthropicLocalStopSequences(stops); err != nil {
		return nil, err
	}
	if len(stops) == 0 {
		return nil, nil
	}
	f := &AnthropicLocalStop{}
	for _, s := range stops {
		p := anthropicLocalStopPattern{text: s, prefix: make([]int, len(s))}
		for i, k := 1, 0; i < len(s); i++ {
			for k > 0 && s[i] != s[k] {
				k = p.prefix[k-1]
			}
			if s[i] == s[k] {
				k++
			}
			p.prefix[i] = k
		}
		f.patterns = append(f.patterns, p)
	}
	return f, nil
}

// The first complete occurrence wins. If multiple patterns finish at the
// same position, prefer the longest so no part of that stop is exposed.
func (f *AnthropicLocalStop) accept(text string) string {
	if f.matched != "" || text == "" {
		return ""
	}
	text = f.pending + text
	f.pending = ""
	bestEnd, bestLen, keep := len(text)+1, 0, 0
	for _, p := range f.patterns {
		k := 0
		for i := 0; i < len(text) && i < bestEnd; i++ {
			for k > 0 && text[i] != p.text[k] {
				k = p.prefix[k-1]
			}
			if text[i] == p.text[k] {
				k++
			}
			if k == len(p.text) {
				if i+1 < bestEnd || (i+1 == bestEnd && k > bestLen) {
					bestEnd, bestLen = i+1, k
					f.matched = p.text
				}
				k = 0
				break
			}
		}
		keep = max(keep, k)
	}
	if f.matched != "" {
		return text[:bestEnd-bestLen]
	}
	f.pending = text[len(text)-keep:]
	return text[:len(text)-keep]
}

func (f *AnthropicLocalStop) flush() string { text := f.pending; f.pending = ""; return text }

func (f *AnthropicLocalStop) ApplyBuffered(resp *AnthropicResponse) {
	if f == nil || resp == nil {
		return
	}
	for i := range resp.Content {
		b := &resp.Content[i]
		if b.Type == "text" {
			b.Text = f.output(b.Text) + f.outputTail()
		}
	}
	if resp.StopReason != nil {
		if reason, sequence, changed := f.LocalTerminal(*resp.StopReason); changed {
			resp.StopReason = AnthropicStopReasonPtr(reason)
			resp.StopSequence = sequence
		}
	}
}

func (f *AnthropicLocalStop) ApplyEvents(events []AnthropicStreamEvent) []AnthropicStreamEvent {
	if f == nil || len(events) == 0 {
		return events
	}
	out := make([]AnthropicStreamEvent, 0, len(events))
	for _, e := range events {
		switch e.Type {
		case "content_block_start":
			if e.Index != nil && e.ContentBlock != nil && e.ContentBlock.Type == "text" {
				f.textIndex = e.Index
				if e.ContentBlock.Text != "" {
					b := *e.ContentBlock
					b.Text = f.output(b.Text)
					e.ContentBlock = &b
				}
			}
		case "content_block_delta":
			if f.textIndex != nil && e.Index != nil && *f.textIndex == *e.Index && e.Delta != nil && e.Delta.Type == "text_delta" {
				text := f.output(e.Delta.Text)
				if text == "" {
					continue
				}
				d := *e.Delta
				d.Text = text
				e.Delta = &d
			}
		case "content_block_stop":
			if f.textIndex != nil && e.Index != nil && *f.textIndex == *e.Index {
				if tail := f.outputTail(); tail != "" {
					out = append(out, AnthropicStreamEvent{Type: "content_block_delta", Index: e.Index, Delta: &AnthropicDelta{Type: "text_delta", Text: tail}})
				}
				f.textIndex = nil
			}
		case "message_delta":
			if e.Delta != nil {
				if reason, sequence, changed := f.LocalTerminal(e.Delta.StopReason); changed {
					d := *e.Delta
					d.StopReason, d.StopSequence = reason, sequence
					e.Delta = &d
				}
			}
		}
		out = append(out, e)
	}
	return out
}
