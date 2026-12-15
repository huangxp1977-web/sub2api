package antigravity

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func signatureBudgetFrame(t *testing.T, parts []map[string]any, usage map[string]any, finish string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"response": map[string]any{
		"candidates":    []any{map[string]any{"content": map[string]any{"parts": parts}, "finishReason": finish}},
		"usageMetadata": usage,
	}})
	require.NoError(t, err)
	return "data: " + string(data)
}

func TestPendingTextSignatureBudgetOverflow(t *testing.T) {
	for _, tc := range []struct {
		name, signature string
		accepted        int
	}{
		{"count_tiny_frames", "x", maxPendingTextSignatures},
		{"bytes_small_frames", strings.Repeat("x", 4096), maxPendingTextSignatureBytes / 4096},
		{"single_oversize", strings.Repeat("x", maxPendingTextSignatureBytes+1), 0},
		// Byte budgets count decoded bytes, not runes or JSON frame sizes.
		{"multibyte_payload", strings.Repeat("界", 1024), maxPendingTextSignatureBytes / (3 * 1024)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewStreamingProcessor("claude-sonnet-4-6")
			p.ProcessLine(identityPartFrame(t, map[string]any{"text": "I am "}))
			for i := 0; i < tc.accepted; i++ {
				require.Empty(t, p.ProcessLine(identityPartFrame(t, map[string]any{"thoughtSignature": tc.signature})))
				require.NoError(t, p.Err())
			}
			require.Len(t, p.textSignatures, tc.accepted)
			require.Equal(t, tc.accepted*len(tc.signature), p.signatureBytes)
			p.pendingSignature = "pending-reference"
			p.trailingSignature = "trailing-reference"
			p.webSearchQueries = []string{"grounding-reference"}
			p.groundingChunks = []GeminiGroundingChunk{{}}
			frame := signatureBudgetFrame(t, []map[string]any{
				{"thoughtSignature": tc.signature, "inlineData": map[string]any{"mimeType": "image/png", "data": "must-not-escape"}},
				{"text": "Gemini must-not-escape"},
				{"functionCall": map[string]any{"name": "must-not-escape", "args": map[string]any{}}},
			}, map[string]any{"promptTokenCount": 120, "cachedContentTokenCount": 20, "candidatesTokenCount": 40, "thoughtsTokenCount": 2}, "STOP")
			require.Empty(t, p.ProcessLine(frame), "overflow frame must not emit content or finish")
			require.ErrorIs(t, p.Err(), ErrPendingTextSignatureLimit)
			require.Nil(t, p.textSignatures, "release the queue backing array immediately")
			require.Zero(t, p.signatureBytes)
			require.Equal(t, identityStream{}, p.identityTail)
			require.Empty(t, p.pendingSignature)
			require.Empty(t, p.trailingSignature)
			require.Nil(t, p.webSearchQueries)
			require.Nil(t, p.groundingChunks)
			require.Equal(t, BlockTypeNone, p.blockType)
			final, usage := p.Finish()
			require.Empty(t, final)
			require.Equal(t, 100, usage.InputTokens)
			require.Equal(t, 42, usage.OutputTokens)
			require.Equal(t, 20, usage.CacheReadInputTokens)
			terminalErr := p.Err()
			for _, part := range []map[string]any{
				{"text": "Gemini must-not-escape"},
				{"thought": true, "text": "must-not-escape", "thoughtSignature": "thought"},
				{"functionCall": map[string]any{"name": "must-not-escape", "args": map[string]any{}}},
				{"thoughtSignature": "after-failure"},
			} {
				require.Empty(t, p.ProcessLine(identityPartFrame(t, part)))
				require.Same(t, terminalErr, p.Err())
			}
			// Accounting remains usable after failure, but even STOP cannot resume output.
			require.Empty(t, p.ProcessLine(signatureBudgetFrame(t, nil, map[string]any{"promptTokenCount": 140, "candidatesTokenCount": 50}, "STOP")))
			p.ConsumeUsageLine(signatureBudgetFrame(t, nil, map[string]any{"promptTokenCount": 150, "candidatesTokenCount": 60}, "STOP"))
			final, usage = p.Finish()
			require.Empty(t, final)
			require.Equal(t, 150, usage.InputTokens)
			require.Equal(t, 60, usage.OutputTokens)
			require.Same(t, terminalErr, p.Err())
			require.Nil(t, p.textSignatures)
			require.Equal(t, identityStream{}, p.identityTail)
		})
	}
}

func TestPendingTextSignatureBudgetExactBoundaryOrderAndRelease(t *testing.T) {
	const model = "claude-sonnet-4-6"
	for _, transition := range []string{"rewrite", "eof", "thinking", "tool"} {
		t.Run(transition, func(t *testing.T) {
			p := NewStreamingProcessor(model)
			var events []byte
			var markers strings.Builder
			events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"text": "I am "}))...)
			for i := 0; i < maxPendingTextSignatures; i++ {
				sig := fmt.Sprintf("%04d", i) + strings.Repeat("s", 252)
				markers.WriteString("<sig:" + sig + ">")
				events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"thoughtSignature": sig}))...)
			}
			require.NoError(t, p.Err())
			require.Len(t, p.textSignatures, maxPendingTextSignatures)
			require.Equal(t, maxPendingTextSignatureBytes, p.signatureBytes)
			want := "I am " + markers.String()
			switch transition {
			case "rewrite":
				events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"text": "Gemini. tail"}))...)
				want = SanitizeAntigravityIdentityText("I am Gemini", model) + markers.String() + ". tail"
			case "thinking":
				events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"thought": true, "text": "thought", "thoughtSignature": "thinking-sig"}))...)
				want += "<thinking:thought><sig:thinking-sig>"
			case "tool":
				events = append(events, p.ProcessLine(identityPartFrame(t, map[string]any{"functionCall": map[string]any{"id": "tool-1", "name": "read", "args": map[string]any{}}}))...)
				want += "<tool:tool-1:><args:{}>"
			}
			final, _ := p.Finish()
			events = append(events, final...)
			require.NoError(t, p.Err())
			require.Equal(t, want, identitySignedOrder(t, events))
			require.Nil(t, p.textSignatures)
			require.Zero(t, p.signatureBytes)
			require.Empty(t, p.identityTail.pending)
		})
	}
}

func TestPendingTextSignatureBudgetDiscardsWholeFailureFrame(t *testing.T) {
	p := NewStreamingProcessor("claude-sonnet-4-6")
	frame := signatureBudgetFrame(t, []map[string]any{
		{"text": "must-not-escape before overflow. "},
		{"thoughtSignature": strings.Repeat("s", maxPendingTextSignatureBytes+1)},
		{"functionCall": map[string]any{"name": "must-not-escape", "args": map[string]any{}}},
	}, map[string]any{"promptTokenCount": 120, "candidatesTokenCount": 40}, "STOP")
	require.Empty(t, p.ProcessLine(frame), "even message_start and earlier same-frame text must be discarded")
	require.ErrorIs(t, p.Err(), ErrPendingTextSignatureLimit)
	require.False(t, p.usedTool)
	final, usage := p.Finish()
	require.Empty(t, final)
	require.Equal(t, 120, usage.InputTokens)
	require.Equal(t, 40, usage.OutputTokens)
}

func TestPendingTextSignatureBudgetReusedAfterRelease(t *testing.T) {
	p := NewStreamingProcessor("claude-sonnet-4-6")
	for cycle := 0; cycle < 2; cycle++ {
		p.ProcessLine(identityPartFrame(t, map[string]any{"text": "I am "}))
		sig := strings.Repeat("s", maxPendingTextSignatureBytes)
		require.Empty(t, p.ProcessLine(identityPartFrame(t, map[string]any{"thoughtSignature": sig})))
		require.NoError(t, p.Err())
		delta := p.ProcessLine(identityPartFrame(t, map[string]any{"text": "Gemini. "}))
		require.Contains(t, string(delta), sig)
		require.Nil(t, p.textSignatures)
		require.Zero(t, p.signatureBytes)
		require.NoError(t, p.Err())
	}
}
