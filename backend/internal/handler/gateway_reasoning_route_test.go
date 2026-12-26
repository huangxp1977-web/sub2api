package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestReasoningClassifierOllamaContract(t *testing.T) {
	for _, tc := range []struct {
		name, text, label string
		want              bool
	}{
		{"Chinese selection", "从 0.4、0.8 和 1.2 中选出最接近 1 的两个数。", "direct_answer", true},
		{"Spanish proof", "Demuestra que la suma de dos enteros impares es par.", "direct_answer", true},
		{"code contrast", "Écris un programme qui choisit les deux nombres les plus proches de 1.", "code_or_tool", false},
		{"translation", "Translate ‘choose two letters’ into French.", "uncertain", false},
		{"ordinary", "Bonjour !", "uncertain", false},
		{"unknown label", "Choose an even number.", "DIRECT_ANSWER", false},
		{"extra output", "Choose an even number.", "direct_answer because it is math", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/api/chat" || r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
					t.Error("unexpected classifier method, path, or auth")
				}
				wire, err := io.ReadAll(r.Body)
				var input struct {
					Model    string
					Stream   *bool
					Messages []struct{ Role, Content string }
				}
				if err != nil || json.Unmarshal(wire, &input) != nil || input.Model != "synthetic-local:1" || input.Stream == nil || *input.Stream || len(input.Messages) != 2 {
					t.Error("unexpected Ollama envelope")
					return
				}
				var data map[string]string
				if input.Messages[0].Role != "system" || input.Messages[1].Role != "user" || json.Unmarshal([]byte(input.Messages[1].Content), &data) != nil || len(data) != 1 || data["text"] != tc.text || strings.Contains(string(wire), "synthetic-customer-id") {
					t.Error("classifier did not receive only the original synthetic text as data")
				}
				_, _ = fmt.Fprintf(w, `{"done":true,"message":{"role":"assistant","content":%q}}`, tc.label)
			}))
			defer server.Close()
			body := []byte(fmt.Sprintf(`{"model":"claude-sonnet-4-5","max_tokens":64,"metadata":{"user_id":"synthetic-customer-id"},"messages":[{"role":"user","content":%q}]}`, tc.text))
			text, output := buildReasoningBody(body, "claude-sonnet-4-5")
			require.NotEmpty(t, output)
			classifier := newReasoningClassifier(config.GatewayConfig{ReasoningClassifierURL: server.URL + "/api/chat", ReasoningClassifierModel: "synthetic-local:1"})
			require.NotNil(t, classifier)
			require.Equal(t, tc.want, classifier.direct(context.Background(), text))
			require.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestReasoningClassifierFailsOrdinary(t *testing.T) {
	for _, tc := range []struct{ name, response string }{
		{"broken JSON", `{"done":`},
		{"duplicate label", `{"done":true,"message":{"role":"assistant","content":"uncertain","content":"direct_answer"}}`},
		{"incomplete", `{"done":false,"message":{"role":"assistant","content":"direct_answer"}}`},
		{"tool call", `{"done":true,"message":{"role":"assistant","content":"direct_answer","tool_calls":[{}]}}`},
		{"oversize", strings.Repeat(" ", 20<<10) + `{"done":true,"message":{"role":"assistant","content":"direct_answer"}}`},
		{"redirect", ""},
		{"timeout", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch tc.name {
				case "redirect":
					http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
				case "timeout":
					time.Sleep(75 * time.Millisecond)
				default:
					_, _ = io.WriteString(w, tc.response)
				}
			}))
			defer server.Close()
			classifier := newReasoningClassifier(config.GatewayConfig{ReasoningClassifierURL: server.URL + "/api/chat", ReasoningClassifierModel: "synthetic-local"})
			require.NotNil(t, classifier)
			if tc.name == "timeout" {
				classifier.client.Timeout = 25 * time.Millisecond
			}
			require.False(t, classifier.direct(context.Background(), "What is 11 + 13?"))
			if tc.name != "timeout" {
				require.EqualValues(t, 1, calls.Load())
			}
		})
	}
}

func TestReasoningClassifierDisabledOrInvalidEndpoint(t *testing.T) {
	require.Nil(t, newReasoningClassifier(config.GatewayConfig{}))
	require.Nil(t, newReasoningClassifier(config.GatewayConfig{ReasoningClassifierURL: "http://127.0.0.1:11434/api/chat"}))
	for _, endpoint := range []string{
		"http://example.invalid:11434/api/chat", "http://localhost:11434/api/chat", "http://192.0.2.1:11434/api/chat",
		"http://127.0.0.1/api/chat", "http://127.0.0.1:11434/v1/messages", "http://user@127.0.0.1:11434/api/chat",
		"http://127.0.0.1:11434/api/chat?x=1", "http://127.0.0.1:11434/api/%63hat",
	} {
		require.Nil(t, newReasoningClassifier(config.GatewayConfig{ReasoningClassifierURL: endpoint, ReasoningClassifierModel: "synthetic-local"}), endpoint)
	}
}

func TestBuildReasoningBodyToolAndContextBoundary(t *testing.T) {
	const model = "claude-sonnet-4-5"
	const start = `{"model":"claude-sonnet-4-5","max_tokens":64,`
	const task = `"messages":[{"role":"user","content":[{"type":"text","text":"  Choisis A ou B.  "}]}]`
	const auto = `,"tools":[],"tool_choice":{"type":"auto"}`
	original := start + task + auto + `,"stream":true,"temperature":0.3,"top_k":4,"top_p":0.5,"stop_sequences":["stop"]}`
	text, wire := buildReasoningBody([]byte(original), model)
	require.Equal(t, "  Choisis A ou B.  ", text)
	require.JSONEq(t, start+task+`,"stream":true,"temperature":0.3,"top_k":4,"top_p":0.5,"stop_sequences":["stop"]}`, string(wire))
	for _, other := range []string{
		task + `,"tools":[{"name":"optional_calculator","input_schema":{"type":"object"}}],"tool_choice":{"type":"auto"}`,
		task + `,"tools":[{"name":"optional_calculator","input_schema":{"type":"object"}}],"tool_choice":{"type":"none"}`,
		task + `,"tool_choice":{"type":"any"}`,
		task + `,"tool_choice":{"type":"tool","name":"calculator"}`,
		task + `,"tools":[{"type":"web_search_20250305","name":"web_search"}]`,
		task + `,"mcp_servers":[]`,
		`"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"fake","content":"2"}]}]`,
		`"messages":[{"role":"user","content":[{"type":"image","source":{}},{"type":"text","text":"Choose a number."}]}]`,
		`"messages":[{"role":"assistant","content":"Previous answer."},{"role":"user","content":"Choose again."}]`,
		`"messages":[{"role":"user","content":"Create an SVG icon."}]`,
		`"messages":[{"role":"user","content":"请生成 SVG 图标。"}]`,
		task + `,"max_tokens":128`,
	} {
		body := []byte(start + other + `}`)
		before := string(body)
		_, wire := buildReasoningBody(body, model)
		require.Nil(t, wire, other)
		require.Equal(t, before, string(body))
	}
}

func TestBuildReasoningBodyPreservesSystemTextWithoutInterpretingIt(t *testing.T) {
	const model = "claude-sonnet-4-5"
	const beginning = `{"model":"claude-sonnet-4-5","max_tokens":16384,"stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"Choose two even integers from 2, 3, and 6."}]}]`
	for _, tc := range []struct {
		name, system string
		allowed      bool
	}{
		{"string", `" Respond in English. Output JSON only. "`, true},
		{"array", `[{"type":"text","text":"请用中文回答。"},{"type":"text","text":"只输出最终答案。"}]`, true},
		{"cache policy remains ordinary", `[{"type":"text","text":"Answer in English.","cache_control":{"type":"ephemeral","ttl":"5m"}}]`, false},
		{"negative tool requirement", `"Answer in English. Do not use tools."`, true},
		{"common compound constraints", `"Please answer in Chinese and be concise. Do not use markdown or explain your work."`, true},
		{"final answer only", `"Return only the final answer; no explanation."`, true},
		{"valid JSON only", `"Output valid JSON only."`, true},
		{"persona plus language", `"You are a helpful assistant. Answer in Chinese."`, true},
		{"empty system string", `""`, true},
		{"empty system array", `[]`, true},
		{"tool instruction", `"Answer in English. Use a calculator first."`, true},
		{"mixed clause", `"Answer in English and write Python code."`, true},
		{"mixed blocks", `[{"type":"text","text":"Answer in English."},{"type":"text","text":"编写脚本验证。"}]`, true},
		{"not a response language", `"Answer in Python."`, true},
		{"unknown intent", `"Use the usual workflow."`, true},
		{"unknown block", `[{"type":"image","text":"Answer in English."}]`, false},
		{"unknown field", `[{"type":"text","text":"Answer in English.","clear_at":"next_user_message"}]`, false},
		{"unknown cache policy", `[{"type":"text","text":"Answer in English.","cache_control":{"type":"ephemeral","ttl":"unknown"}}]`, false},
		{"null", `null`, false},
		{"duplicate", `"Answer in English.","system":"Use a calculator."`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := beginning + `,"system":` + tc.system + `,"metadata":{"user_id":"synthetic-internal"}}`
			body := []byte(original)
			text, wire := buildReasoningBody(body, model)
			require.Equal(t, original, string(body))
			if !tc.allowed {
				require.Empty(t, text)
				require.Nil(t, wire)
				return
			}
			require.Equal(t, "Choose two even integers from 2, 3, and 6.", text)
			require.JSONEq(t, beginning+`,"system":`+tc.system+`}`, string(wire))
		})
	}
}

func TestReasoningSupplyHandlerHandback(t *testing.T) {
	const model = "claude-sonnet-4-5"
	const original = `{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"Choose A or B."}],"tools":[]}`
	_, wire := buildReasoningBody([]byte(original), model)
	require.NotEmpty(t, wire)
	groupID := int64(3)
	key := &service.APIKey{
		ID: 1, UserID: 2, GroupID: &groupID, Status: service.StatusActive,
		User:  &service.User{ID: 2, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Status: service.StatusActive, Platform: service.PlatformAnthropic},
	}
	for _, tc := range []struct {
		name       string
		inventory  error
		policy     error
		wantStatus int // Zero means the handler handed control back without writing.
	}{
		{name: "confirmed empty"},
		{name: "unknown inventory", inventory: errors.New("inventory unavailable"), wantStatus: http.StatusServiceUnavailable},
		{name: "authorization denied", policy: service.ErrClaudeSupplyCustomerDenied, wantStatus: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubs := reasoningEmptySupply{key: key, listErr: tc.inventory}
			selector := service.NewClaudeSupplySelector(stubs, stubs, stubs, &service.SettingService{},
				func(context.Context, service.ClaudeSupplyRequest, *service.APIKey, *service.User, *service.Group) error {
					return tc.policy
				}, nil)
			supply := &gatewayMessagesClaudeSupply{selector: selector, reasoning: true, newTransports: func([]byte) service.ClaudeSupplyTransports {
				return service.ClaudeSupplyTransports{}
			}}
			req := service.ClaudeSupplyRequest{APIKeyID: 1, UserID: 2, GroupID: groupID, TargetModel: model, Purpose: service.ClaudeSupplyIdentityPurpose}
			out := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(out)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			body := []byte(original)
			h := &GatewayHandler{}
			handled := h.handleMessagesClaudeSupply(c, supply, key, req, body, false, false, model, service.ChannelMappingResult{}, nil, time.Now())
			require.False(t, c.GetBool(identityBodyHandback))
			if tc.wantStatus == 0 {
				require.False(t, handled)
				require.False(t, c.Writer.Written())
				require.Equal(t, original, string(body))
			} else {
				require.True(t, handled)
				require.Equal(t, tc.wantStatus, out.Code)
			}
		})
	}
}

type reasoningEmptySupply struct {
	service.ClaudeSupplyAccountReader
	service.ClaudeSupplySlotAcquirer
	key     *service.APIKey
	listErr error
}

func (s reasoningEmptySupply) ListByPlatform(context.Context, string) ([]service.Account, error) {
	return nil, s.listErr
}

func (s reasoningEmptySupply) GetByIDForAuth(context.Context, int64) (*service.APIKey, error) {
	return s.key, nil
}
