//go:build unit

package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReasoningNativeStreamOptionalThinking(t *testing.T) {
	const model = "claude-opus-5-5"
	start := `{"type":"message_start","message":{"id":"synthetic","type":"message","model":"claude-opus-5-5","role":"assistant","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":29,"output_tokens":2}}}`
	think := []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"private synthetic input"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"synthetic"}}`,
		`{"type":"content_block_stop","index":0}`,
	}
	text := []string{
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"24, 67, 81"}}`,
		`{"type":"content_block_stop","index":1}`,
	}
	terminal := []string{
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"input_tokens":29,"output_tokens":34}}`,
		`{"type":"message_stop"}`,
	}
	for _, tt := range []struct {
		name      string
		reasoning bool
		mangle    string
	}{
		{"reasoning", true, ""}, {"other_route", false, ""}, {"malformed_thinking", true, "malformed"}, {"no_terminal", true, "truncated"}, {"tool_rejected", true, "tool"},
		{"missing_signature", true, "missing_signature"}, {"thinking_after_signature", true, "late_thinking"},
		{"empty_signature", true, "empty_signature"}, {"duplicate_signature", true, "duplicate_signature"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parts := append([]string{start}, think...)
			parts = append(parts, text...)
			parts = append(parts, terminal...)
			switch tt.mangle {
			case "malformed":
				parts[2] = strings.ReplaceAll(parts[2], `"private synthetic input"`, "null")
			case "truncated":
				parts = parts[:len(parts)-1]
			case "tool":
				parts[1] = strings.ReplaceAll(parts[1], `"type":"thinking"`, `"type":"tool_use"`)
			case "missing_signature":
				parts = append(parts[:3], parts[4:]...)
			case "late_thinking":
				parts[2], parts[3] = parts[3], parts[2]
			case "empty_signature":
				parts[3] = strings.ReplaceAll(parts[3], `"signature":"synthetic"`, `"signature":""`)
			case "duplicate_signature":
				parts = append(append(parts[:3:3], parts[3]), parts[3:]...)
			}
			var wire strings.Builder
			for _, p := range parts {
				var row map[string]any
				require.NoError(t, json.Unmarshal([]byte(p), &row))
				_, _ = wire.WriteString("event: " + row["type"].(string) + "\ndata: " + p + "\n\n")
			}
			var events []string
			var payload strings.Builder
			s := claudeSupplyNativeLiveText{ctx: context.Background(), model: model, open: -1, trackPartial: tt.reasoning, sink: func(kind string, raw []byte) error { events = append(events, kind); payload.Write(raw); return nil }}
			err := s.read(strings.NewReader(wire.String()))
			if tt.name != "reasoning" {
				require.ErrorIs(t, err, ErrClaudeSupplyNativeResponse)
				require.NotContains(t, events, "message_stop")
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}, events)
			require.Equal(t, 3, strings.Count(payload.String(), `"index":0`))
			require.NotContains(t, payload.String(), "private synthetic input")
			require.NotContains(t, payload.String(), "signature_delta")
			require.Contains(t, payload.String(), "24, 67, 81")
			require.Equal(t, 34, s.usage.counts.OutputTokens)
		})
	}
}
