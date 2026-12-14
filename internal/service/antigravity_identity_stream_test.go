package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func antigravityIdentityCompatStream(t *testing.T, protocol, frames string) string {
	t.Helper()
	const model = "claude-sonnet-4-6"
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, nil)
	c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", nil)
	var err error
	switch protocol {
	case "claude":
		_, err = svc.handleClaudeStreamingResponse(c, malformedP0Response(frames), time.Now(), model)
	case "responses":
		_, err = svc.handleResponsesStreamingFromAntigravity(c, malformedP0Response(frames), time.Now(), model)
	case "chat":
		_, err = svc.handleChatCompletionsStreamingFromAntigravity(c, malformedP0Response(frames), time.Now(), model, true)
	default:
		t.Fatalf("unknown protocol %q", protocol)
	}
	require.NoError(t, err)
	return rec.Body.String()
}

func antigravityIdentityCompatText(protocol, events string) string {
	var out strings.Builder
	for _, line := range strings.Split(events, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		switch protocol {
		case "claude":
			out.WriteString(gjson.Get(data, "delta.text").String())
		case "responses":
			if gjson.Get(data, "type").String() == "response.output_text.delta" {
				out.WriteString(gjson.Get(data, "delta").String())
			}
		case "chat":
			out.WriteString(gjson.Get(data, "choices.0.delta.content").String())
		}
	}
	return out.String()
}

func TestAntigravityIdentitySignedStreamingAcrossProtocols(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "claude-sonnet-4-6"
	for _, protocol := range []string{"claude", "responses", "chat"} {
		for _, placement := range []string{"first", "second", "every", "none"} {
			for caseIndex, text := range []string{"I am Gemini", "Gemini was developed by Google", "ordinary tail", "I am "} {
				runes := []rune(text)
				for split := 0; split <= len(runes); split++ {
					t.Run(fmt.Sprintf("%s/%s/%q/%d", protocol, placement, text, split), func(t *testing.T) {
						var frames strings.Builder
						signatures := make([]string, 0)
						for i, delta := range []string{string(runes[:split]), string(runes[split:])} {
							part := map[string]any{"text": delta}
							if placement == "every" || (placement == "first" && i == 0) || (placement == "second" && i == 1) {
								sig := fmt.Sprintf("opaque-%s-%s-%d-%d-%d-end", protocol, placement, caseIndex, split, i)
								part["thoughtSignature"] = sig
								signatures = append(signatures, sig)
							}
							data, err := json.Marshal(map[string]any{"response": map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{part}}}}}})
							require.NoError(t, err)
							frames.WriteString("data: " + string(data) + "\n\n")
						}
						events := antigravityIdentityCompatStream(t, protocol, frames.String())
						require.Equal(t, antigravity.SanitizeAntigravityIdentityText(text, model), antigravityIdentityCompatText(protocol, events))
						if protocol == "claude" {
							actualSignatures := make([]string, 0)
							for _, line := range strings.Split(events, "\n") {
								if !strings.HasPrefix(line, "data: ") {
									continue
								}
								data := strings.TrimPrefix(line, "data: ")
								if gjson.Get(data, "delta.type").String() == "signature_delta" {
									actualSignatures = append(actualSignatures, gjson.Get(data, "delta.signature").String())
								}
							}
							require.Equal(t, signatures, actualSignatures, "signature count and order must be preserved")
							for _, sig := range signatures {
								require.Equal(t, 1, strings.Count(events, sig), "signature must appear exactly once: %s", sig)
							}
						}
					})
				}
			}
		}
	}
}

func TestAntigravityIdentitySignatureOnlyStreamingAcrossProtocols(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "claude-sonnet-4-6"
	for _, protocol := range []string{"claude", "responses", "chat"} {
		for _, text := range []string{"I am Gemini", "我是 Gemini", "Gemini was developed by Google", "ordinary tail", "I am "} {
			runes := []rune(text)
			for split := 0; split <= len(runes); split++ {
				t.Run(fmt.Sprintf("%s/%q/%d", protocol, text, split), func(t *testing.T) {
					var frames strings.Builder
					signatures := []string{"start-0", "start-1", "first", "middle-0", "middle-1", "second", "end-0", "end-1"}
					for _, part := range []map[string]any{
						{"thoughtSignature": "start-0"},
						{"text": "", "thoughtSignature": "start-1"},
						{"text": string(runes[:split]), "thoughtSignature": "first"},
						{"thoughtSignature": "middle-0"},
						{"text": "", "thoughtSignature": "middle-1"},
						{"text": string(runes[split:]), "thoughtSignature": "second"},
						{"thoughtSignature": "end-0"},
						{"text": "", "thoughtSignature": "end-1"},
					} {
						data, err := json.Marshal(map[string]any{"response": map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{part}}}}}})
						require.NoError(t, err)
						frames.WriteString("data: " + string(data) + "\n\n")
					}
					events := antigravityIdentityCompatStream(t, protocol, frames.String())
					require.Equal(t, antigravity.SanitizeAntigravityIdentityText(text, model), antigravityIdentityCompatText(protocol, events))
					if protocol == "claude" {
						actualSignatures := make([]string, 0)
						for _, line := range strings.Split(events, "\n") {
							if !strings.HasPrefix(line, "data: ") {
								continue
							}
							data := strings.TrimPrefix(line, "data: ")
							if gjson.Get(data, "delta.type").String() == "signature_delta" {
								actualSignatures = append(actualSignatures, gjson.Get(data, "delta.signature").String())
							}
						}
						require.Equal(t, signatures, actualSignatures, "signature count and order must be preserved")
						for _, sig := range signatures {
							require.Equal(t, 1, strings.Count(events, `"signature":"`+sig+`"`), "signature must appear exactly once: %s", sig)
						}
					}
				})
			}
		}
	}
}

func TestAntigravityIdentityStreamingAcrossProtocols(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "claude-sonnet-4-6"
	for _, protocol := range []string{"claude", "responses", "chat"} {
		for _, text := range []string{"I am Gemini", "Gemini was developed by Google", "ordinary tail", "我是 Gemini"} {
			runes := []rune(text)
			for split := 0; split <= len(runes); split++ {
				var frames strings.Builder
				for _, delta := range []string{string(runes[:split]), string(runes[split:])} {
					data, err := json.Marshal(map[string]any{"response": map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": delta}}}}}}})
					require.NoError(t, err)
					frames.WriteString("data: " + string(data) + "\n\n")
				}
				svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, nil)
				c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", nil)
				var err error
				switch protocol {
				case "claude":
					_, err = svc.handleClaudeStreamingResponse(c, malformedP0Response(frames.String()), time.Now(), model)
				case "responses":
					_, err = svc.handleResponsesStreamingFromAntigravity(c, malformedP0Response(frames.String()), time.Now(), model)
				case "chat":
					_, err = svc.handleChatCompletionsStreamingFromAntigravity(c, malformedP0Response(frames.String()), time.Now(), model, true)
				}
				require.NoError(t, err, "%s/%q/%d", protocol, text, split)
				var out strings.Builder
				for _, line := range strings.Split(rec.Body.String(), "\n") {
					if !strings.HasPrefix(line, "data: ") {
						continue
					}
					data := strings.TrimPrefix(line, "data: ")
					switch protocol {
					case "claude":
						out.WriteString(gjson.Get(data, "delta.text").String())
					case "responses":
						if gjson.Get(data, "type").String() == "response.output_text.delta" {
							out.WriteString(gjson.Get(data, "delta").String())
						}
					case "chat":
						out.WriteString(gjson.Get(data, "choices.0.delta.content").String())
					}
				}
				require.Equal(t, antigravity.SanitizeAntigravityIdentityText(text, model), out.String(), "%s/%q/%d", protocol, text, split)
			}
		}
	}
}
