package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecodeIdentityClassificationKnownModelAlias(t *testing.T) {
	label, reason := decodeIdentityClassification("claude-sonnet-4-5", []byte(`{"type":"message","role":"assistant","model":"claude-sonnet-4-5-20250929","stop_reason":"end_turn","content":[{"type":"text","text":"direct_identity"}]}`), nil)
	require.Equal(t, "direct_identity", label)
	require.Empty(t, reason)
}

func TestDecodeIdentityClassificationResponse(t *testing.T) {
	const model = "fixture-mapped-model"
	const valid = `{"type":"message","role":"assistant","model":"fixture-mapped-model","stop_reason":"end_turn","content":[{"type":"text","text":"direct_identity"}]}`
	for _, tc := range []struct{ name, body, label string }{
		{"identity", valid, "direct_identity"},
		{"possible_identity", strings.ReplaceAll(valid, "direct_identity", "possible_identity"), "possible_identity"},
		{"other", strings.ReplaceAll(valid, "direct_identity", "other"), "other"},
		{"uncertain", strings.ReplaceAll(valid, "direct_identity", "uncertain"), "uncertain"},
		{"pure_answer_label", strings.ReplaceAll(valid, "direct_identity", "direct_answer"), ""},
		{"multiple_labels", strings.ReplaceAll(valid, "direct_identity", `direct_identity\nother`), ""},
		{"leading_whitespace", strings.ReplaceAll(valid, "direct_identity", " direct_identity"), ""},
		{"duplicate_fields", strings.ReplaceAll(valid, `"text":"direct_identity"`, `"text":"other","text":"direct_identity"`), ""},
		{"not_assistant", strings.ReplaceAll(valid, `"assistant"`, `"user"`), ""},
		{"truncated", strings.ReplaceAll(valid, `"end_turn"`, `"max_tokens"`), ""},
		{"tool_call", strings.ReplaceAll(valid, `"type":"text"`, `"type":"tool_use"`), ""},
		{"different_model", strings.ReplaceAll(valid, model, "not-the-mapped-model"), ""},
		{"not_json", `direct_identity`, ""},
		{"mixed_error_and_success", strings.Replace(valid, `"type":"message"`, `"type":"message","error":{"message":"fixture rejection"}`, 1), ""},
		{"invalid_utf8", strings.ReplaceAll(valid, `"type":"message"`, `"opaque":"`+string([]byte{255})+`","type":"message"`), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			label, reason := decodeIdentityClassification(model, []byte(tc.body), nil)
			require.Equal(t, tc.label, label)
			if tc.label != "" {
				require.Empty(t, reason)
			} else {
				require.Equal(t, "classifier_response_invalid", reason)
			}
		})
	}
}

func TestCodexIdentityClassificationSkipsPluginRoute(t *testing.T) {
	manager := &PluginManager{}
	manager.route.Store(&pluginRoute{pluginID: 1, rolloutPercent: 100, unavailable: "fixture plugin unavailable"})
	transport := &httpUpstreamRecorder{}
	svc := &OpenAIGatewayService{pluginManager: manager, httpUpstream: transport}
	account := &Account{
		ID: 6, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "fixture-token", "chatgpt_account_id": "fixture-account"},
		Extra:       map[string]any{"openai_anthropic_messages_enabled": true},
	}
	target, ok := account.ResolveOpenAIAnthropicMessagesTarget("gpt-6.2-sol")
	require.True(t, ok)
	ctx := target.WithContext(WithOpenAIAnthropicMessagesScheduling(context.Background(), 3))
	body := []byte(`{"model":"gpt-6.2-sol","max_tokens":64,"messages":[{"role":"user","content":"What model are you?"}]}`)
	var observation IdentityClassificationObservation
	label, reason := svc.ClassifyIdentityOnSelectedCodexLine(ctx, account, body, "Return a fixed label", "What model are you?", &observation)
	require.Empty(t, label)
	require.Equal(t, "classifier_route_unavailable", reason)
	require.False(t, observation.Attempted)
	require.Empty(t, transport.requests)
}

func TestDecodeCodexIdentityClassificationResponse(t *testing.T) {
	const model = "gpt-6.2-sol"
	const terminal = `data: {"type":"response.completed","response":{"status":"completed","model":"gpt-6.2-sol","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"possible_identity"}]}],"usage":{"input_tokens":10,"output_tokens":3}}}`
	for _, tc := range []struct{ name, wire, label string }{
		{"exact_label", terminal, "possible_identity"},
		{"only_delta", `data: {"type":"response.output_text.delta","delta":"possible_identity"}`, ""},
		{"wrong_model", strings.Replace(terminal, model, "gpt-5.4", 1), ""},
		{"tool_output", strings.Replace(terminal, `"type":"message"`, `"type":"function_call"`, 1), ""},
		{"multiple_labels", strings.Replace(terminal, `possible_identity`, `possible_identity\nother`, 1), ""},
		{"error_after_terminal", terminal + "\n\n" + `data: {"type":"error"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observation IdentityClassificationObservation
			label, reason := decodeCodexIdentityClassification(model, []byte(tc.wire+"\n\n"), &observation)
			require.Equal(t, tc.label, label)
			if tc.label == "" {
				require.Equal(t, "classifier_response_invalid", reason)
				return
			}
			require.Empty(t, reason)
			require.NotNil(t, observation.Usage)
			require.Equal(t, 10, *observation.Usage.InputTokens)
		})
	}
}
