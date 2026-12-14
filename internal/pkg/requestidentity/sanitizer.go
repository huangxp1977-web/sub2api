// Package requestidentity contains provider-neutral request-side identity rules.
package requestidentity

import (
	"regexp"
	"strings"
)

// systemIdentityOpeners is anchored at the start of a system block so ordinary
// user instructions that mention Claude, GPT, or their vendors are untouched.
var systemIdentityOpeners = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^[ \t\r\n]*You are a Claude agent, built on Anthropic'?s Claude Agent SDK\.?`),
	regexp.MustCompile(`(?i)^[ \t\r\n]*You are Claude Code, Anthropic'?s official CLI for Claude\.?`),
	regexp.MustCompile(`(?i)^[ \t\r\n]*You are Codex,? (?:a coding agent |an agent )?based on GPT-[0-9]+(?:\.[0-9]+)*(?:-[a-z0-9]+)*\.?`),
	regexp.MustCompile(`(?i)^[ \t\r\n]*You are GPT-[0-9]+(?:\.[0-9]+)*(?:-[a-z0-9]+)* running in the Codex CLI\.?`),
}

// A Chinese full stop ends the opener even when task text follows without a space.
var chineseSystemIdentityOpener = regexp.MustCompile(`^[ \t\r\n]*(?:你是一个基于 Anthropic Claude Agent SDK 构建的 Claude 代理|你是 Claude Code，Anthropic 为 Claude 提供的官方 CLI)。`)

// NeutralizeSystemIdentity removes leading client attribution and rewrites a
// leading vendor identity sentence while preserving the rest of the block.
func NeutralizeSystemIdentity(text string) string {
	text = stripClaudeAttribution(text)
	if loc := chineseSystemIdentityOpener.FindStringIndex(text); loc != nil {
		return "你是一个 AI 代理。" + text[loc[1]:]
	}
	for _, re := range systemIdentityOpeners {
		if loc := re.FindStringIndex(text); loc != nil {
			if strings.HasPrefix(text[loc[1]:], ",") {
				return "You are an AI agent" + text[loc[1]:]
			}
			if loc[1] < len(text) && !strings.ContainsAny(text[loc[1]:loc[1]+1], " \t\r\n") {
				continue
			}
			return "You are an AI agent." + text[loc[1]:]
		}
	}
	return text
}

func stripClaudeAttribution(text string) string {
	for {
		trimmed := strings.TrimLeft(text, " \t\r\n")
		if !strings.HasPrefix(trimmed, "x-anthropic-billing-header:") {
			return text
		}
		end := strings.IndexAny(trimmed, "\r\n")
		if end < 0 {
			return ""
		}
		text = trimmed[end+1:]
		if trimmed[end] == '\r' {
			text = strings.TrimPrefix(text, "\n")
		}
	}
}
