package apicompat

import (
	"encoding/base64"
	"strings"
)

const responsesReasoningSignatureEnvelopePrefix = "sub2api-responses-reasoning-v1:"

// EncodeResponsesReasoningSignature tags opaque Responses ciphertext with the
// provider that produced it before returning it in an Anthropic thinking block.
func EncodeResponsesReasoningSignature(source, encryptedContent string) string {
	if !isSupportedResponsesReasoningSource(source) || strings.TrimSpace(encryptedContent) == "" {
		return ""
	}
	return responsesReasoningSignatureEnvelopePrefix + source + ":" + base64.RawURLEncoding.EncodeToString([]byte(encryptedContent))
}

func tagResponsesReasoningSignature(source, encryptedContent string) string {
	if strings.TrimSpace(encryptedContent) == "" {
		return ""
	}
	if source == "" {
		return encryptedContent
	}
	return EncodeResponsesReasoningSignature(source, encryptedContent)
}

// DecodeResponsesReasoningSignature unwraps ciphertext only when its recorded
// source matches the destination provider. Untagged history is intentionally
// treated as unknown and cannot be replayed across providers.
func DecodeResponsesReasoningSignature(signature, expectedSource string) (string, bool) {
	if !isSupportedResponsesReasoningSource(expectedSource) {
		return "", false
	}
	payload := strings.TrimPrefix(strings.TrimSpace(signature), responsesReasoningSignatureEnvelopePrefix)
	if payload == strings.TrimSpace(signature) {
		return "", false
	}
	source, encoded, ok := strings.Cut(payload, ":")
	if !ok || source != expectedSource || encoded == "" {
		return "", false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(decoded) == 0 {
		return "", false
	}
	return string(decoded), true
}

// ResponsesReasoningSignatureReplayPolicyForSource accepts only valid signed
// envelopes produced by the same provider that will receive the request.
func ResponsesReasoningSignatureReplayPolicyForSource(source string) ReasoningSignatureReplayPolicy {
	if !isSupportedResponsesReasoningSource(source) {
		return nil
	}
	return func(signature string) bool {
		_, ok := DecodeResponsesReasoningSignature(signature, source)
		return ok
	}
}

func isSupportedResponsesReasoningSource(source string) bool {
	switch source {
	case "openai", "grok":
		return true
	default:
		return false
	}
}
