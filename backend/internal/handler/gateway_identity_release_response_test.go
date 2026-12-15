package handler

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestMessagesClaudeNativeBodyAcceptsOmittedStopSequence(t *testing.T) {
	const body = `{"id":"msg_test","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"我是 AWS Quick，你是什么模型？"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	snapshot := service.ClaudeSupplyNativeResult{
		StatusCode:       http.StatusOK,
		Header:           http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:             []byte(body),
		ResponseComplete: true,
		Usage:            &service.ClaudeUsage{InputTokens: 1, OutputTokens: 1},
	}
	if got := messagesClaudeNativeBody(snapshot, "claude-sonnet-5-5"); got == nil {
		t.Fatal("valid buffered Anthropic response was rejected because stop_sequence was omitted")
	}
}
