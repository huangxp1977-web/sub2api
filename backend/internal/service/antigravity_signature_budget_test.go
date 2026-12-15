package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func antigravitySignatureBudgetFrames(t *testing.T, kind string, separateFrames bool) string {
	t.Helper()
	// Pin the intentional implementation-level abnormal-upstream thresholds.
	count, signature := 1025, "x"
	switch kind {
	case "bytes":
		count, signature = 65, strings.Repeat("s", 4096)
	case "single":
		count, signature = 1, strings.Repeat("s", 256*1024+1)
	}
	var frames strings.Builder
	writeFrame := func(parts []map[string]any, terminal bool) {
		candidate := map[string]any{"content": map[string]any{"parts": parts}}
		response := map[string]any{"candidates": []any{candidate}}
		if terminal {
			candidate["finishReason"] = "STOP"
			response["usageMetadata"] = map[string]any{"promptTokenCount": 120, "cachedContentTokenCount": 20, "candidatesTokenCount": 40, "thoughtsTokenCount": 2,
				"candidatesTokensDetails": []any{map[string]any{"modality": "IMAGE", "tokenCount": 7}},
			}
		}
		data, err := json.Marshal(map[string]any{"response": response})
		require.NoError(t, err)
		frames.WriteString("data: " + string(data) + "\n\n")
	}
	parts := []map[string]any{{"text": "I am "}}
	for i := 0; i < count; i++ {
		if separateFrames {
			writeFrame(parts, false)
			parts = nil
		}
		parts = append(parts, map[string]any{"thoughtSignature": signature})
	}
	parts = append(parts,
		map[string]any{"text": "Gemini must-not-escape"},
		map[string]any{"functionCall": map[string]any{"name": "must-not-escape", "args": map[string]any{}}},
	)
	writeFrame(parts, true)
	// Neither later content nor a nominal successful terminal may be emitted.
	frames.WriteString(`data: {"response":{"candidates":[{"content":{"parts":[{"text":"later-must-not-escape"},{"functionCall":{"name":"later-tool-must-not-escape","args":{}}}]},"finishReason":"STOP"}]}}` + "\n\n")
	return frames.String()
}

func TestAntigravitySignatureBudgetExactBoundaryAcrossProtocols(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"claude", "responses", "chat"} {
		t.Run(protocol, func(t *testing.T) {
			var frames strings.Builder
			var signatures []string
			writePart := func(part map[string]any) {
				data, err := json.Marshal(map[string]any{"response": map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{part}}}}}})
				require.NoError(t, err)
				frames.WriteString("data: " + string(data) + "\n\n")
			}
			// Reach both limits exactly, release in order, then reuse the full
			// budget. This crosses real scanner/event boundaries on all protocols.
			for cycle := 0; cycle < 2; cycle++ {
				writePart(map[string]any{"text": "I am "})
				for i := 0; i < 1024; i++ {
					sig := fmt.Sprintf("%d-%04d", cycle, i) + strings.Repeat("s", 250)
					signatures = append(signatures, sig)
					writePart(map[string]any{"thoughtSignature": sig})
				}
				writePart(map[string]any{"text": "Gemini. tail. "})
			}
			events := antigravityIdentityCompatStream(t, protocol, frames.String())
			require.Equal(t, strings.Repeat(antigravity.SanitizeAntigravityIdentityText("I am Gemini. tail. ", "claude-sonnet-4-6"), 2), antigravityIdentityCompatText(protocol, events))
			require.NotContains(t, events, "pending_text_signature_limit")
			if protocol == "claude" {
				var actual []string
				for _, line := range strings.Split(events, "\n") {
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
						actual = append(actual, event.Delta.Signature)
					}
				}
				require.Equal(t, signatures, actual, "no signatures lost, duplicated, or reordered at the exact boundary")
			}
		})
	}
}

func TestAntigravitySignatureBudgetForwardAcrossProtocols(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"claude", "responses", "chat"} {
		for _, kind := range []string{"count", "bytes", "single"} {
			for _, separateFrames := range []bool{false, true} {
				for _, prior := range []string{"none", "headers", "content"} {
					t.Run(fmt.Sprintf("%s/%s/frames=%t/%s", protocol, kind, separateFrames, prior), func(t *testing.T) {
						frames := antigravitySignatureBudgetFrames(t, kind, separateFrames)
						if prior == "content" {
							frames = `data: {"response":{"candidates":[{"content":{"parts":[{"text":"safe before. "}]}}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":4}}}` + "\n\n" + frames
						}
						up := &queuedHTTPUpstreamStub{responses: []*http.Response{malformedP0Response(frames), malformedP0Response(malformedP0ToolFrame)}}
						svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, up)
						acc := newAntigravityCompatAccount(AccountTypeOAuth)
						body := []byte(`{"model":"claude-sonnet-4-6","stream":true,"max_tokens":512,"messages":[{"role":"user","content":"hello"}]}`)
						if protocol == "responses" {
							body = []byte(`{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`)
						}
						c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
						if prior == "headers" {
							c.Writer.WriteHeaderNow()
						}
						var result *ForwardResult
						var err error
						switch protocol {
						case "claude":
							result, err = svc.Forward(context.Background(), c, acc, body, false)
						case "responses":
							result, err = svc.ForwardAsResponses(context.Background(), c, acc, body, nil)
						case "chat":
							result, err = svc.ForwardAsChatCompletions(context.Background(), c, acc, body, nil)
						}
						require.ErrorIs(t, err, antigravity.ErrPendingTextSignatureLimit)
						var failover *UpstreamFailoverError
						require.NotErrorAs(t, err, &failover, "never retry an abnormal signature stream")
						require.Equal(t, 1, up.callCount)
						require.NotNil(t, result, "retain partial billing result even for overflow before first content")
						require.Equal(t, 100, result.Usage.InputTokens)
						require.Equal(t, 42, result.Usage.OutputTokens)
						require.Equal(t, 20, result.Usage.CacheReadInputTokens)
						require.Equal(t, 7, result.Usage.ImageOutputTokens)
						require.True(t, c.Writer.Written())
						require.True(t, IsResponseCommitted(c))
						events := rec.Body.String()
						require.Contains(t, events, "pending_text_signature_limit")
						require.Contains(t, events, `"error"`)
						require.Equal(t, 1, strings.Count(events, "pending_text_signature_limit"))
						want := ""
						if prior == "content" {
							want = "safe before. "
						}
						require.Equal(t, want, antigravityIdentityCompatText(protocol, events), "never flush the unresolved identity prefix")
						for _, forbidden := range []string{"must-not-escape", "signature_delta", "message_stop", "response.completed", "[DONE]", `"finish_reason":"stop"`} {
							require.NotContains(t, events, forbidden)
						}
					})
				}
			}
		}
	}
}
