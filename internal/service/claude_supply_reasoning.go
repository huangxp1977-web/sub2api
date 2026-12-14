package service

import (
	"context"
	"encoding/json"
	"strings"
)

// IsExactClaudeSupplyModel accepts the same model syntax as the supply selector.
func IsExactClaudeSupplyModel(model string) bool {
	return claudeSupplyModelPattern.MatchString(model)
}

// ClaudeReasoningModelAllowed checks channel mapping and pricing before sending
// text to the classifier. Dispatch rechecks these alongside fresh authorization.
func (s *GatewayService) ClaudeReasoningModelAllowed(ctx context.Context, groupID int64, model string) bool {
	return ctx.Err() == nil && IsExactClaudeSupplyModel(model) && s.freshIdentityChannelAllows(ctx, groupID, model)
}

// reasoningSupplyTransportUnsupported matches structural adapter exclusions.
// Do not treat an arbitrary Prepare error as an empty inventory.
func reasoningSupplyTransportUnsupported(account *Account) bool {
	if account.IsCustomBaseURLEnabled() {
		return true
	}
	base := account.GetCredential("base_url")
	if account.Platform == PlatformAntigravity {
		return account.Type != AccountTypeOAuth || base != ""
	}
	return account.Type == AccountTypeOAuth && base != ""
}

// reasoningAntigravityBody is the plain single-turn variant of the existing
// supplier wire format. The general transformer adds agent context and tool
// configuration; neither belongs on this route.
func reasoningAntigravityBody(body []byte, project, model string) ([]byte, error) {
	if _, valid := claudeSupplyNativeRequestMode(body, model); !valid {
		return nil, ErrClaudeSupplyUnavailable
	}
	var input struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		System        json.RawMessage `json:"system"`
		MaxTokens     int             `json:"max_tokens"`
		Temperature   *float64        `json:"temperature"`
		TopP          *float64        `json:"top_p"`
		TopK          *int            `json:"top_k"`
		StopSequences []string        `json:"stop_sequences"`
	}
	// Do not turn system instructions into user text or silently drop them.
	if json.Unmarshal(body, &input) != nil || input.System != nil || input.MaxTokens <= 0 || len(input.Messages) != 1 || input.Messages[0].Role != "user" {
		return nil, ErrClaudeSupplyUnavailable
	}
	var parts []map[string]string
	var text string
	raw := input.Messages[0].Content
	if json.Unmarshal(raw, &text) == nil {
		if strings.TrimSpace(text) == "" {
			return nil, ErrClaudeSupplyUnavailable
		}
		parts = []map[string]string{{"text": text}}
	} else {
		var blocks []map[string]string
		if json.Unmarshal(raw, &blocks) != nil || len(blocks) == 0 {
			return nil, ErrClaudeSupplyUnavailable
		}
		for _, block := range blocks {
			if len(block) != 2 || block["type"] != "text" || strings.TrimSpace(block["text"]) == "" {
				return nil, ErrClaudeSupplyUnavailable
			}
			parts = append(parts, map[string]string{"text": block["text"]})
		}
	}
	generation := map[string]any{"maxOutputTokens": input.MaxTokens}
	if input.Temperature != nil {
		generation["temperature"] = *input.Temperature
	}
	if input.TopP != nil {
		generation["topP"] = *input.TopP
	}
	if input.TopK != nil {
		generation["topK"] = *input.TopK
	}
	if input.StopSequences != nil {
		generation["stopSequences"] = input.StopSequences
	}
	return json.Marshal(map[string]any{"model": model, "project": project, "request": map[string]any{
		"contents":         []any{map[string]any{"role": "user", "parts": parts}},
		"generationConfig": generation,
	}})
}
