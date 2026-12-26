package apicompat

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAnthropicLocalStopPreservesStructuredContent(t *testing.T) {
	f, err := NewAnthropicLocalStop([]string{"END"})
	require.NoError(t, err)
	idx, j := 0, 1
	tool := AnthropicStreamEvent{Type: "content_block_delta", Index: &j, Delta: &AnthropicDelta{Type: "input_json_delta", PartialJSON: `{"value":"END"}`}}
	sig := AnthropicStreamEvent{Type: "content_block_delta", Index: &j, Delta: &AnthropicDelta{Type: "signature_delta", Signature: "opaque-END"}}
	events := []AnthropicStreamEvent{
		{Type: "content_block_start", Index: &idx, ContentBlock: &AnthropicContentBlock{Type: "text"}},
		{Type: "content_block_delta", Index: &idx, Delta: &AnthropicDelta{Type: "text_delta", Text: "Prefix END hidden"}},
		{Type: "content_block_stop", Index: &idx}, tool, sig,
		{Type: "message_delta", Delta: &AnthropicDelta{StopReason: "tool_use"}, Usage: &AnthropicUsage{OutputTokens: 19}},
		{Type: "message_stop"},
	}
	r := f.ApplyEvents(events)
	require.Len(t, r, len(events))
	require.Equal(t, "Prefix ", r[1].Delta.Text)
	require.Equal(t, tool, r[3])
	require.Equal(t, sig, r[4])
	require.Equal(t, "tool_use", r[5].Delta.StopReason)
	require.Equal(t, 19, r[5].Usage.OutputTokens)
	require.Equal(t, "Prefix END hidden", events[1].Delta.Text)
}

func TestAnthropicLocalStopValidationAndBoundaries(t *testing.T) {
	for _, v := range [][]string{{""}, {strings.Repeat("a", 1025)}, make([]string, 33)} {
		_, err := NewAnthropicLocalStop(v)
		require.Error(t, err)
	}
	_, err := NewAnthropicLocalStop([]string{strings.Repeat("a", 1024)})
	require.NoError(t, err)
	f, err := NewAnthropicLocalStop([]string{"END"})
	require.NoError(t, err)
	resp := &AnthropicResponse{StopReason: AnthropicStopReasonPtr("end_turn"), Content: []AnthropicContentBlock{{Type: "text", Text: "first EN"}, {Type: "text", Text: "D second"}, {Type: "thinking", Thinking: "END not matched"}}, Usage: AnthropicUsage{OutputTokens: 31}}
	f.ApplyBuffered(resp)
	require.Equal(t, "first EN", resp.Content[0].Text)
	require.Equal(t, "D second", resp.Content[1].Text)
	require.Equal(t, "END not matched", resp.Content[2].Thinking)
	require.Equal(t, "end_turn", *resp.StopReason)
	require.Equal(t, 31, resp.Usage.OutputTokens)
}
