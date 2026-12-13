package handler

import (
	"encoding/json"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/tidwall/gjson"
)

// These qualification helpers are reusable by the identity branch. They do not
// select a route, supply a credential, or initiate an upstream request.
// identityIntakeText checks structure without interpreting the user text.
func identityIntakeText(parsed *service.ParsedRequest) (string, bool) {
	var messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if parsed.DecodeMessages(&messages) != nil || len(messages) == 0 || len(messages) > 6 {
		return "", false
	}
	// Count original JSON content bytes, including the final user message.
	totalContentBytes := 0
	for _, message := range messages {
		totalContentBytes += len(message.Content)
		if totalContentBytes > 3000 {
			return "", false
		}
	}
	last := messages[len(messages)-1]
	if last.Role != "user" {
		return "", false
	}
	var text string
	if json.Unmarshal(last.Content, &text) != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(last.Content, &blocks) != nil || len(blocks) != 1 || blocks[0].Type != "text" {
			return "", false
		}
		text = blocks[0].Text
	}
	if !isClaudeIdentityTextWithinLimit(text) || strings.TrimSpace(text) == "" {
		return "", false
	}
	body := parsed.Body.Bytes()
	if !gjson.ValidBytes(body) {
		return "", false
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return "", false
	}
	toolsSeen, toolsAllowed := false, true
	root.ForEach(func(key, value gjson.Result) bool {
		if key.Str != "tools" {
			return true
		}
		toolsAllowed = !toolsSeen && value.IsArray() && len(value.Array()) == 0
		toolsSeen = true
		return toolsAllowed
	})
	if !toolsAllowed {
		return "", false
	}
	// A structured tool exchange belongs to the ordinary request path.
	for _, message := range messages[:len(messages)-1] {
		if len(message.Content) == 0 || message.Content[0] != '[' {
			continue
		}
		var blocks []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(message.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			if block.Type == "tool_use" || block.Type == "tool_result" {
				return "", false
			}
		}
	}
	return text, true
}

func isClaudeIdentityTextWithinLimit(text string) bool { return len(text) <= 800 }
