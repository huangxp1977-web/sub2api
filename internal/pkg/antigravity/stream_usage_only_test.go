package antigravity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamingProcessorConsumeUsageLineNeverProcessesTools(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		p := NewStreamingProcessor("claude-sonnet-4-6")
		body := `{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL","content":{"parts":[{"functionCall":{"name":"write","args":{"path":"must-not-escape"}}}]}}],"usageMetadata":{"promptTokenCount":120,"cachedContentTokenCount":20,"candidatesTokenCount":40,"thoughtsTokenCount":3}}`
		if wrapped {
			body = `{"response":` + body + `}`
		}
		p.ConsumeUsageLine("data: " + body)
		require.False(t, p.MessageStartSent())
		require.False(t, p.HasContent())
		events, usage := p.Finish()
		require.Empty(t, events)
		require.Equal(t, 100, usage.InputTokens)
		require.Equal(t, 43, usage.OutputTokens)
		require.Equal(t, 20, usage.CacheReadInputTokens)
		require.False(t, p.usedTool)
	}
}

func TestStreamingProcessorConsumeUsageLinePreservesEarlierContent(t *testing.T) {
	p := NewStreamingProcessor("claude-sonnet-4-6")
	out := p.ProcessLine(identityTextFrame("ordinary tail"))
	p.ConsumeUsageLine(`data: {"response":{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL","content":{"parts":[{"functionCall":{"name":"write","args":{"path":"must-not-escape"}}}]}}],"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":40}}}`)
	// A missing or invalid metadata frame must not erase accounting.
	p.ConsumeUsageLine(`data: {"response":{}}`)
	p.ConsumeUsageLine(`data: invalid`)
	final, usage := p.Finish()
	out = append(out, final...)
	require.Equal(t, "ordinary tail", identityOutputText(t, out))
	require.False(t, strings.Contains(string(out), "must-not-escape"))
	require.False(t, p.usedTool)
	require.Equal(t, 120, usage.InputTokens)
	require.Equal(t, 40, usage.OutputTokens)
}
