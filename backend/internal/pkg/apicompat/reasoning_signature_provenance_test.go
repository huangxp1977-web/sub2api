package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesReasoningSignatureProvenanceRoundTrip(t *testing.T) {
	wrapped := EncodeResponsesReasoningSignature("grok", "grok-ciphertext")
	raw, ok := DecodeResponsesReasoningSignature(wrapped, "grok")
	require.True(t, ok)
	require.Equal(t, "grok-ciphertext", raw)
	_, ok = DecodeResponsesReasoningSignature(wrapped, "openai")
	require.False(t, ok)
	_, ok = DecodeResponsesReasoningSignature("cpa:foreign-ciphertext", "grok")
	require.False(t, ok)
	_, ok = DecodeResponsesReasoningSignature(EncodeResponsesReasoningSignature("unknown", "cipher"), "unknown")
	require.False(t, ok)
}

func TestResponsesToAnthropicWithSignatureSource(t *testing.T) {
	resp := &ResponsesResponse{
		ID: "resp_1", Model: "grok-4.5", Status: "completed",
		Output: []ResponsesOutput{{Type: "reasoning", EncryptedContent: "grok-ciphertext"}},
	}
	converted := ResponsesToAnthropicWithSignatureSource(resp, "claude-sonnet-5-5", "grok")
	require.Len(t, converted.Content, 1)
	require.Equal(t, EncodeResponsesReasoningSignature("grok", "grok-ciphertext"), converted.Content[0].Signature)
}

func TestResponsesEventToAnthropicTagsSignatureSource(t *testing.T) {
	state := NewResponsesEventToAnthropicStateWithSignatureSource("grok")
	added := &ResponsesStreamEvent{
		Type: "response.output_item.added", OutputIndex: 0,
		Item: &ResponsesOutput{Type: "reasoning", EncryptedContent: "grok-ciphertext"},
	}
	_ = ResponsesEventToAnthropicEvents(added, state)
	done := &ResponsesStreamEvent{
		Type: "response.output_item.done", OutputIndex: 0,
		Item: &ResponsesOutput{Type: "reasoning", EncryptedContent: "grok-ciphertext"},
	}
	events := ResponsesEventToAnthropicEvents(done, state)
	found := false
	for _, event := range events {
		if event.Delta != nil && event.Delta.Type == "signature_delta" {
			found = true
			require.Equal(t, EncodeResponsesReasoningSignature("grok", "grok-ciphertext"), event.Delta.Signature)
		}
	}
	require.True(t, found, "stream must emit a provider-tagged thinking signature")
}

func TestAnthropicToResponsesReasoningKeepsCiphertextAndAddsSummary(t *testing.T) {
	wrapped := EncodeResponsesReasoningSignature("openai", "gAAAAAB-native-openai-ciphertext")
	blocks, err := json.Marshal([]AnthropicContentBlock{{Type: "thinking", Thinking: "A safe visible summary.", Signature: wrapped}})
	require.NoError(t, err)
	resp, err := AnthropicToResponsesWithOptions(&AnthropicRequest{
		Model: "gpt-6-luna", MaxTokens: 128,
		Messages: []AnthropicMessage{{Role: "assistant", Content: blocks}},
	}, AnthropicToResponsesOptions{
		MinOutputTokens:         DefaultMinMaxOutputTokens,
		SignatureReplayPolicy:   ResponsesReasoningSignatureReplayPolicyForSource("openai"),
		RequireReasoningSummary: true,
	})
	require.NoError(t, err)
	var items []ResponsesInputItem
	require.NoError(t, json.Unmarshal(resp.Input, &items))
	require.Len(t, items, 1)
	require.Equal(t, "gAAAAAB-native-openai-ciphertext", items[0].EncryptedContent)
	require.Equal(t, []ResponsesSummary{{Type: "summary_text", Text: "A safe visible summary."}}, items[0].Summary)
}

func TestAnthropicToResponsesDropsCiphertextOnlyReasoningWithoutSummary(t *testing.T) {
	wrapped := EncodeResponsesReasoningSignature("openai", "gAAAAAB-native-openai-ciphertext")
	blocks, err := json.Marshal([]AnthropicContentBlock{{Type: "thinking", Signature: wrapped}})
	require.NoError(t, err)
	resp, err := AnthropicToResponsesWithOptions(&AnthropicRequest{
		Model: "gpt-6-luna", MaxTokens: 128,
		Messages: []AnthropicMessage{{Role: "assistant", Content: blocks}},
	}, AnthropicToResponsesOptions{
		MinOutputTokens:         DefaultMinMaxOutputTokens,
		SignatureReplayPolicy:   ResponsesReasoningSignatureReplayPolicyForSource("openai"),
		RequireReasoningSummary: true,
	})
	require.NoError(t, err)
	var items []ResponsesInputItem
	require.NoError(t, json.Unmarshal(resp.Input, &items))
	require.Empty(t, items)
}

func TestAnthropicToResponsesReplaysOnlyMatchingProviderEnvelope(t *testing.T) {
	wrapped := EncodeResponsesReasoningSignature("grok", "grok-ciphertext")
	blocks, err := json.Marshal([]AnthropicContentBlock{
		{Type: "thinking", Thinking: "Visible Grok reasoning", Signature: wrapped},
		{Type: "thinking", Signature: wrapped},
		{Type: "text", Text: "Continue."},
	})
	require.NoError(t, err)
	req := &AnthropicRequest{
		Model: "grok-4.5", MaxTokens: 128,
		Messages: []AnthropicMessage{
			{Role: "user", Content: json.RawMessage(`"First"`)},
			{Role: "assistant", Content: blocks},
		},
	}
	resp, err := AnthropicToResponsesWithOptions(req, AnthropicToResponsesOptions{
		MinOutputTokens:       DefaultMinMaxOutputTokens,
		SignatureReplayPolicy: ResponsesReasoningSignatureReplayPolicyForSource("grok"),
	})
	require.NoError(t, err)
	var items []ResponsesInputItem
	require.NoError(t, json.Unmarshal(resp.Input, &items))
	require.Len(t, items, 4)
	for _, item := range items[1:3] {
		require.Equal(t, "reasoning", item.Type)
		require.Equal(t, "grok-ciphertext", item.EncryptedContent)
		require.Nil(t, item.Summary, "Grok replay keeps its legacy wire shape")
	}

	resp, err = AnthropicToResponsesWithOptions(req, AnthropicToResponsesOptions{
		MinOutputTokens:         DefaultMinMaxOutputTokens,
		SignatureReplayPolicy:   ResponsesReasoningSignatureReplayPolicyForSource("openai"),
		RequireReasoningSummary: true,
	})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(resp.Input, &items))
	for _, item := range items {
		require.NotEqual(t, "reasoning", item.Type)
	}
}

func TestAnthropicToResponsesReplaysMatchingOpenAIGAAAAEnvelope(t *testing.T) {
	wrapped := EncodeResponsesReasoningSignature("openai", "gAAAAAB-native-openai-ciphertext")
	blocks, err := json.Marshal([]AnthropicContentBlock{{Type: "thinking", Thinking: "Visible OpenAI reasoning", Signature: wrapped}})
	require.NoError(t, err)
	resp, err := AnthropicToResponsesWithOptions(&AnthropicRequest{
		Model: "gpt-5.2", MaxTokens: 128,
		Messages: []AnthropicMessage{{Role: "assistant", Content: blocks}},
	}, AnthropicToResponsesOptions{
		MinOutputTokens:         DefaultMinMaxOutputTokens,
		SignatureReplayPolicy:   ResponsesReasoningSignatureReplayPolicyForSource("openai"),
		RequireReasoningSummary: true,
	})
	require.NoError(t, err)
	var items []ResponsesInputItem
	require.NoError(t, json.Unmarshal(resp.Input, &items))
	require.Len(t, items, 1)
	require.Equal(t, "reasoning", items[0].Type)
	require.Equal(t, "gAAAAAB-native-openai-ciphertext", items[0].EncryptedContent)
}
