package service

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
)

// Response handling is independent of runtime account admission and transport
// wiring. The eventual caller must supply its existing selected-line sender
// and deadline; this file does not install a classifier on any route.
// IdentityClassificationObservation is separate from all customer metering.
// Usage is present only if the expected upstream reported valid token counts.
type IdentityClassificationObservation struct {
	Attempted bool
	Duration  time.Duration
	Usage     *IdentityClassificationUsage
}

type IdentityClassificationUsage struct {
	InputTokens              *int `json:"input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
}

func runIdentityClassificationRequest(ctx context.Context, send func(*http.Request) (*http.Response, error), req *http.Request, codexSSE bool, observation *IdentityClassificationObservation) ([]byte, string) {
	if ctx.Err() != nil {
		return nil, "classifier_transport_failure"
	}
	if observation != nil {
		observation.Attempted = true
	}
	res, err := send(req)
	if res != nil && res.Body != nil {
		defer res.Body.Close()
	}
	if err != nil || res == nil || res.Body == nil || ctx.Err() != nil {
		return nil, "classifier_transport_failure"
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, "classifier_http_failure"
	}
	if codexSSE {
		// The Codex caller still requires a valid SSE terminal. A missing
		// field may reach that parser; an explicit empty or ambiguous one may not.
		if values, present := res.Header["Content-Type"]; present {
			if len(values) != 1 {
				return nil, "classifier_response_invalid"
			}
			mediaType, _, err := mime.ParseMediaType(values[0])
			if err != nil || mediaType != "text/event-stream" {
				return nil, "classifier_response_invalid"
			}
		}
	}
	maxResponse := 16 << 10
	if codexSSE {
		maxResponse = 1 << 20
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(maxResponse)+1))
	if err != nil || ctx.Err() != nil {
		return nil, "classifier_transport_failure"
	}
	if len(data) > maxResponse {
		return nil, "classifier_response_invalid"
	}
	return data, ""
}

func decodeCodexIdentityClassification(model string, data []byte, observation *IdentityClassificationObservation) (string, string) {
	var terminal json.RawMessage
	stream := strings.ReplaceAll(string(data), "\r\n", "\n")
	for strings.TrimSpace(stream) != "" {
		frame, rest, framed := strings.Cut(stream, "\n\n")
		if !framed {
			// EOF never dispatches an SSE event, even if its JSON was complete.
			return "", "classifier_response_invalid"
		}
		stream = rest
		var lines []string
		for _, line := range strings.Split(frame, "\n") {
			if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") {
				continue
			}
			part, ok := strings.CutPrefix(line, "data:")
			if !ok {
				return "", "classifier_response_invalid"
			}
			lines = append(lines, strings.TrimPrefix(part, " "))
		}
		if len(lines) == 0 {
			continue
		}
		payload := strings.TrimSpace(strings.Join(lines, "\n"))
		if payload == "[DONE]" && len(terminal) > 0 {
			continue
		}
		var event struct {
			Type     string          `json:"type"`
			Response json.RawMessage `json:"response"`
		}
		if jsonv2.Unmarshal([]byte(payload), &event) != nil || event.Type == "" || len(terminal) > 0 {
			return "", "classifier_response_invalid"
		}
		switch event.Type {
		case "response.completed":
			if len(event.Response) == 0 || string(event.Response) == "null" {
				return "", "classifier_response_invalid"
			}
			terminal = event.Response
		case "error", "response.failed", "response.incomplete", "response.cancelled":
			return "", "classifier_response_invalid"
		}
	}
	var response struct {
		Model  string          `json:"model"`
		Status string          `json:"status"`
		Error  json.RawMessage `json:"error"`
		Usage  json.RawMessage `json:"usage"`
		Output []struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if jsonv2.Unmarshal(terminal, &response) != nil || response.Model != model || response.Status != "completed" || (len(response.Error) > 0 && string(response.Error) != "null") {
		return "", "classifier_response_invalid"
	}
	observeIdentityClassificationUsage(response.Usage, observation)
	label := ""
	for _, item := range response.Output {
		if item.Type == "reasoning" {
			continue
		}
		if label != "" || item.Type != "message" || item.Role != "assistant" || len(item.Content) != 1 || item.Content[0].Type != "output_text" || item.Content[0].Text == "" {
			return "", "classifier_response_invalid"
		}
		label = item.Content[0].Text
	}
	return strictIdentityClassificationLabel(label)
}

func decodeIdentityClassification(model string, data []byte, observation *IdentityClassificationObservation) (string, string) {
	var response struct {
		Type       string          `json:"type"`
		Role       string          `json:"role"`
		Model      string          `json:"model"`
		StopReason string          `json:"stop_reason"`
		Error      json.RawMessage `json:"error"`
		Usage      json.RawMessage `json:"usage"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if jsonv2.Unmarshal(data, &response) != nil || len(response.Error) != 0 || response.Type != "message" || response.Role != "assistant" ||
		response.Model == "" || claude.NormalizeModelID(response.Model) != claude.NormalizeModelID(model) {
		return "", "classifier_response_invalid"
	}
	observeIdentityClassificationUsage(response.Usage, observation)
	if response.StopReason != "end_turn" || len(response.Content) != 1 || response.Content[0].Type != "text" {
		return "", "classifier_response_invalid"
	}
	return strictIdentityClassificationLabel(response.Content[0].Text)
}

func observeIdentityClassificationUsage(raw []byte, observation *IdentityClassificationObservation) {
	if observation != nil && len(raw) != 0 {
		var usage IdentityClassificationUsage
		if jsonv2.Unmarshal(raw, &usage) == nil && usage.InputTokens != nil && usage.OutputTokens != nil &&
			*usage.InputTokens >= 0 && *usage.OutputTokens >= 0 &&
			(usage.CacheCreationInputTokens == nil || *usage.CacheCreationInputTokens >= 0) &&
			(usage.CacheReadInputTokens == nil || *usage.CacheReadInputTokens >= 0) {
			observation.Usage = &usage
		}
	}
}

func strictIdentityClassificationLabel(label string) (string, string) {
	switch label {
	case "direct_identity", "possible_identity", "other", "uncertain":
		return label, ""
	default:
		return "", "classifier_response_invalid"
	}
}
