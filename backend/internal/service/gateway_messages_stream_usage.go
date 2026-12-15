package service

import (
	"encoding/json"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/tidwall/gjson"
)

// Scope Responses adaptations to the built-in OpenAI/Codex egress and the
// official API base. A compatible third-party Responses endpoint stays legacy.
func isDirectGPTMessagesAccount(account *Account) bool {
	if account == nil || account.Platform != PlatformOpenAI {
		return false
	}
	if account.IsOpenAIOAuthLike() {
		return true
	}
	if account.Type != AccountTypeAPIKey || account.UsesNativeCNResponses() {
		return false
	}
	u, err := url.Parse(account.GetOpenAIBaseURL())
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "api.openai.com") &&
		(u.Port() == "" || u.Port() == "443") && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
		(strings.TrimRight(u.EscapedPath(), "/") == "" || strings.TrimRight(u.EscapedPath(), "/") == "/v1")
}

func gptMessagesMeterValue(u gjson.Result, paths ...string) (int, bool) {
	for _, path := range paths {
		if n := u.Get(path); n.Type == gjson.Number && n.Num >= 0 && n.Num < float64(1<<53) && n.Num == float64(n.Int()) {
			return int(n.Int()), true
		}
	}
	return 0, false
}

// This metering contract is scoped to the direct OpenAI GPT Responses bridge.
// Cumulative values replace only the fields actually reported (including zero).
// OpenAI output_tokens already includes reasoning; do not add its detail again.
func mergeGPTMessagesMeter(payload string, dst *OpenAIUsage) bool {
	if !strings.Contains(payload, `"usage"`) {
		return false
	}
	for _, path := range [...]string{"usage", "response.usage", "data.usage", "data.response.usage"} {
		u := gjson.Get(payload, path)
		if !u.IsObject() {
			continue
		}
		set := func(field *int, paths ...string) bool {
			v, present := gptMessagesMeterValue(u, paths...)
			if present {
				*field = v
			}
			return present
		}
		input := set(&dst.InputTokens, "input_tokens", "prompt_tokens")
		set(&dst.OutputTokens, "output_tokens", "completion_tokens")
		set(&dst.CacheReadInputTokens, "input_tokens_details.cached_tokens", "prompt_tokens_details.cached_tokens", "cache_read_input_tokens", "cache_read_tokens", "cached_tokens", "prompt_cache_hit_tokens")
		prevWrite := dst.CacheCreationInputTokens
		if set(&dst.CacheCreationInputTokens, "input_tokens_details.cache_write_tokens", "prompt_tokens_details.cache_write_tokens", "input_tokens_details.cache_creation_tokens", "prompt_tokens_details.cache_creation_tokens", "cache_write_tokens", "cache_creation_input_tokens", "cache_write_input_tokens", "cache_creation_tokens") {
			short, long := openAICacheCreationTTLTokensFromUsage(u, dst.CacheCreationInputTokens)
			if short != 0 || long != 0 || prevWrite != dst.CacheCreationInputTokens {
				dst.CacheCreation30mInputTokens, dst.CacheCreation12hInputTokens = short, long
			}
		}
		set(&dst.ImageInputTokens, "input_tokens_details.image_tokens", "prompt_tokens_details.image_tokens")
		set(&dst.ImageOutputTokens, "output_tokens_details.image_tokens", "completion_tokens_details.image_tokens")
		image := gjson.Get(payload, strings.TrimSuffix(path, "usage")+"tool_usage.image_gen")
		mergeHostedImageGenToolUsage(image, dst)
		return input
	}
	return false
}

// Use the same meter snapshot that is handed to RecordUsage. Messages splits
// Responses' total input into mutually exclusive uncached/read/write buckets.
// A terminal without any measured tokens keeps only the required output field;
// optional input fields must not turn the opening placeholder into a meter.
func meteredGPTMessagesDelta(evt apicompat.AnthropicStreamEvent, meter OpenAIUsage, inputReported bool) (string, error) {
	evt.Usage = nil
	type deltaUsage struct {
		InputTokens              *int `json:"input_tokens,omitempty"`
		OutputTokens             int  `json:"output_tokens"`
		CacheReadInputTokens     int  `json:"cache_read_input_tokens,omitempty"`
		CacheCreationInputTokens int  `json:"cache_creation_input_tokens,omitempty"`
	}
	usage := deltaUsage{OutputTokens: meter.OutputTokens, CacheReadInputTokens: meter.CacheReadInputTokens, CacheCreationInputTokens: meter.CacheCreationInputTokens}
	if inputReported || meter.InputTokens > 0 {
		n := max(0, meter.InputTokens-meter.CacheReadInputTokens-meter.CacheCreationInputTokens)
		usage.InputTokens = &n
	}
	b, err := json.Marshal(struct {
		apicompat.AnthropicStreamEvent
		Usage deltaUsage `json:"usage"`
	}{AnthropicStreamEvent: evt, Usage: usage})
	if err != nil {
		return "", err
	}
	return "event: " + evt.Type + "\ndata: " + string(b) + "\n\n", nil
}
