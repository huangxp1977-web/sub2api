package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateOrdinaryAnthropicMessagesFields(t *testing.T) {
	t.Run("allows context_management from Claude Code", func(t *testing.T) {
		body := []byte(`{
			"model": "claude-opus-4-6",
			"max_tokens": 1024,
			"messages": [{"role": "user", "content": "hi"}],
			"context_management": {"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}
		}`)
		require.NoError(t, ValidateOrdinaryAnthropicMessagesFields(body))
	})

	t.Run("rejects unknown top-level fields", func(t *testing.T) {
		body := []byte(`{
			"model": "claude-opus-4-6",
			"messages": [{"role": "user", "content": "hi"}],
			"unknown_custom_field": true
		}`)
		err := ValidateOrdinaryAnthropicMessagesFields(body)
		require.Error(t, err)
		require.Contains(t, err.Error(), `unsupported Messages field "unknown_custom_field"`)
	})
}
