package requestidentity

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNeutralizeSystemIdentity(t *testing.T) {
	const attribution = "x-anthropic-billing-header: cc_version=fixture; cc_entrypoint=fixture;"
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "agent sdk opener",
			text: "You are a Claude agent, built on Anthropic's Claude Agent SDK. You are naming a coding session.",
			want: "You are an AI agent. You are naming a coding session.",
		},
		{
			name: "cli opener",
			text: "You are Claude Code, Anthropic's official CLI for Claude. Help with engineering tasks.",
			want: "You are an AI agent. Help with engineering tasks.",
		},
		{
			name: "leading whitespace",
			text: "\n  You are a Claude agent, built on Anthropic's Claude Agent SDK.\nRest.",
			want: "You are an AI agent.\nRest.",
		},
		// User instructions that merely mention the vendor must stay untouched:
		// they are content, not a client identity declaration.
		{
			name: "mention inside instructions",
			text: "Follow CLAUDE.md. Prefer claude-sonnet-4-6 for long tasks.",
			want: "Follow CLAUDE.md. Prefer claude-sonnet-4-6 for long tasks.",
		},
		{
			name: "opener not at start",
			text: "Example: You are a Claude agent, built on Anthropic's Claude Agent SDK.",
			want: "Example: You are a Claude agent, built on Anthropic's Claude Agent SDK.",
		},
		{name: "ordinary text", text: "Keep these instructions.", want: "Keep these instructions."},
		{name: "empty", text: "", want: ""},
		{name: "Codex GPT 5", text: "You are Codex, based on GPT-5. Keep GPT-5 model ids.", want: "You are an AI agent. Keep GPT-5 model ids."},
		{name: "Codex GPT 5.6", text: "You are Codex, a coding agent based on GPT-5.6.\nKeep indentation.", want: "You are an AI agent.\nKeep indentation."},
		{name: "Codex GPT 6", text: "You are Codex, based on GPT-6.", want: "You are an AI agent."},
		{name: "Codex GPT 6 agent", text: "You are Codex, an agent based on GPT-6. Rest.", want: "You are an AI agent. Rest."},
		{name: "CLI comma", text: "You are GPT-5.6 running in the Codex CLI, a terminal-based coding assistant.", want: "You are an AI agent, a terminal-based coding assistant."},
		{name: "Codex model suffix", text: "You are Codex, based on GPT-5.6-Codex. Rest.", want: "You are an AI agent. Rest."},
		{name: "CLI GPT 5.6", text: "You are GPT-5.6 running in the Codex CLI. Rest.", want: "You are an AI agent. Rest."},
		{name: "CLI GPT 6", text: " \nYou are GPT-6 running in the Codex CLI\nRest.", want: "You are an AI agent.\nRest."},
		{name: "Claude CLI", text: "You are Claude Code, Anthropic's official CLI for Claude. Rest.", want: "You are an AI agent. Rest."},
		{name: "Claude SDK", text: "You are a Claude agent, built on Anthropic's Claude Agent SDK. Rest.", want: "You are an AI agent. Rest."},
		{name: "attribution before GPT", text: "x-anthropic-billing-header: cc_version=2.1.271.4bf; cc_entrypoint=claude-desktop-3p;\r\nYou are Codex, based on GPT-6. Rest.", want: "You are an AI agent. Rest."},
		{name: "quoted GPT", text: `"You are Codex, based on GPT-6."`, want: `"You are Codex, based on GPT-6."`},
		{name: "later GPT", text: "Example:\nYou are GPT-6 running in the Codex CLI.", want: "Example:\nYou are GPT-6 running in the Codex CLI."},
		{name: "vendor mentions", text: "Use OpenAI GPT-5.6 and Anthropic Claude; preserve gpt-6.", want: "Use OpenAI GPT-5.6 and Anthropic Claude; preserve gpt-6."},
		{name: "not identity", text: "You are Codex, do not claim to be based on GPT-6.", want: "You are Codex, do not claim to be based on GPT-6."},
		{name: "model token boundary", text: "You are Codex, based on GPT-6example.", want: "You are Codex, based on GPT-6example."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, NeutralizeSystemIdentity(tt.text))
		})
	}
}

func TestStripClaudeAttribution(t *testing.T) {
	const attribution = "x-anthropic-billing-header: cc_version=2.1.278.0a9; cc_entrypoint=claude-vscode;"
	tests := []struct {
		name string
		text string
		want string
	}{
		{"metadata only", attribution, ""},
		{"metadata with newline", attribution + "\n", ""},
		{"leading whitespace", " \t\n" + attribution, ""},
		{"following instructions", attribution + "\nKeep these instructions.", "Keep these instructions."},
		{"CRLF", attribution + "\r\n  Keep indentation.\n", "  Keep indentation.\n"},
		{"CR", attribution + "\rKeep these instructions.", "Keep these instructions."},
		{"blank lines preserved", attribution + "\n\nKeep these instructions.", "\nKeep these instructions."},
		{"ordinary text", "  Keep these instructions.\n", "  Keep these instructions.\n"},
		{"no colon", "x-anthropic-billing-header keep", "x-anthropic-billing-header keep"},
		{"different field", "x-anthropic-billing-header-extra: keep", "x-anthropic-billing-header-extra: keep"},
		{"quoted within instructions", "Explain this metadata: " + attribution, "Explain this metadata: " + attribution},
		{"later line", "Example:\n" + attribution, "Example:\n" + attribution},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, stripClaudeAttribution(tt.text))
		})
	}
}
