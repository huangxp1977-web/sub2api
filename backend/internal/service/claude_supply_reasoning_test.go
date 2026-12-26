package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReasoningAntigravityRejectsSystemInsteadOfDroppingIt(t *testing.T) {
	const model = "claude-sonnet-4-5"
	for _, system := range []string{`"Answer in English."`, `[{"type":"text","text":"Answer in English."}]`} {
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":64,"system":` + system + `,"messages":[{"role":"user","content":"Calculate 2 + 6."}]}`)
		wire, err := reasoningAntigravityBody(body, "synthetic-project", model)
		require.ErrorIs(t, err, ErrClaudeSupplyUnavailable)
		require.Nil(t, wire)
	}
}

func TestReasoningAntigravityPayloadHasNoInjectedContext(t *testing.T) {
	const model = "claude-sonnet-4-5"
	body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":64,"temperature":0.3,"top_p":0.5,"top_k":4,"stop_sequences":["stop"],"stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"  Choisis A ou B.  "},{"type":"text","text":"Explique."}]}]}`)
	wire, err := reasoningAntigravityBody(body, "synthetic-project", model)
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"claude-sonnet-4-5","project":"synthetic-project","request":{"contents":[{"role":"user","parts":[{"text":"  Choisis A ou B.  "},{"text":"Explique."}]}],"generationConfig":{"maxOutputTokens":64,"temperature":0.3,"topP":0.5,"topK":4,"stopSequences":["stop"]}}}`, string(wire))
}
