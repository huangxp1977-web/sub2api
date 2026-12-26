package service

import (
	"bytes"
	"context"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestForwardAsChatCompletions_NativeRequestIdentityEgress(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		model                = "gpt-5.4"
		apiKey               = "sk-test-native-identity"
		oauthToken           = "test-native-identity-oauth"
		systemAttribution    = "You are Claude Code, Anthropic's official CLI for Claude."
		developerAttribution = "You are Codex, a coding agent based on GPT-5."
		neutralOpener        = "You are an AI agent."
		systemBusiness       = `Compare "Claude Code" and "Codex" release notes in JSON.`
		developerBusiness    = `Use "Anthropic" and "OpenAI" as vendor labels.`
		userText             = systemAttribution + "\n" + `Compare the documentation for "Claude Code" and "Codex".`
		toolOutput           = developerAttribution + "\n" + `The lookup found a note quoting "Anthropic" and "OpenAI".`
		arguments            = `{"query":"Claude Code and Codex"}`
		parameters           = `{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`
	)
	chatBody := fmt.Sprintf(`{
		"model":%q,
		"messages":[
			{"role":"system","content":%q},
			{"role":"developer","content":[{"type":"text","text":%q}]},
			{"role":"user","content":[{"type":"text","text":%q}]},
			{"role":"assistant","tool_calls":[{"id":"call_identity_lookup","type":"function","function":{"name":"lookup","arguments":%q}}]},
			{"role":"tool","tool_call_id":"call_identity_lookup","content":%q}
		],
		"tools":[{"type":"function","function":{"name":"lookup","description":"Find release notes","parameters":%s}}],
		"tool_choice":{"type":"function","function":{"name":"lookup"}},
		"stream":false`, model, systemAttribution+"\n"+systemBusiness, developerAttribution+"\n"+developerBusiness, userText, arguments, toolOutput, parameters)

	type route struct {
		name     string
		url      string
		bearer   string
		raw      bool
		oauth    bool
		jsonMode bool
	}
	routes := []route{
		{name: "api_key_raw_chat", url: "https://api.openai.com/v1/chat/completions", bearer: apiKey, raw: true},
		{name: "api_key_responses", url: "https://api.openai.com/v1/responses", bearer: apiKey},
		{name: "oauth_codex_responses", url: chatgptCodexURL, bearer: oauthToken, oauth: true},
		{name: "oauth_codex_responses_json_mode_dual_carrier", url: chatgptCodexURL, bearer: oauthToken, oauth: true, jsonMode: true},
	}

	forward := func(t *testing.T, tc route) (*httpUpstreamRecorder, gjson.Result) {
		t.Helper()

		bodyJSON := chatBody
		if tc.jsonMode {
			bodyJSON += `,"response_format":{"type":"json_object"}`
		}
		body := []byte(bodyJSON + "}")
		originalBody := append([]byte(nil), body...)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")

		account := &Account{ID: 1, Name: tc.name, Platform: PlatformOpenAI, Concurrency: 1}
		if tc.oauth {
			account.Type = AccountTypeOAuth
			account.Credentials = map[string]any{"access_token": tc.bearer, "chatgpt_account_id": "test-chatgpt-account"}
		} else {
			account.Type = AccountTypeAPIKey
			account.Credentials = map[string]any{"api_key": tc.bearer}
			account.Extra = map[string]any{openai_compat.ExtraKeyResponsesSupported: !tc.raw}
		}
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"stop before response parsing"}}`)),
		}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", model)
		require.Error(t, err)
		require.Nil(t, result)
		require.Equal(t, originalBody, body)
		require.Len(t, upstream.requests, 1)
		require.Len(t, upstream.bodies, 1)
		require.True(t, gjson.ValidBytes(upstream.bodies[0]))
		return upstream, gjson.ParseBytes(upstream.bodies[0])
	}

	t.Run("transport_and_fidelity", func(t *testing.T) {
		for _, tc := range routes {
			t.Run(tc.name, func(t *testing.T) {
				upstream, wire := forward(t, tc)
				require.Equal(t, http.MethodPost, upstream.requests[0].Method)
				require.Equal(t, tc.url, upstream.requests[0].URL.String())
				require.Equal(t, "Bearer "+tc.bearer, upstream.requests[0].Header.Get("Authorization"))
				require.Equal(t, model, wire.Get("model").String())
				require.Len(t, wire.Get("tools").Array(), 1)
				require.Equal(t, "function", wire.Get("tools.0.type").String())

				definition := wire.Get("tools.0")
				if tc.raw {
					require.False(t, wire.Get("input").Exists())
					require.False(t, wire.Get("instructions").Exists())
					require.True(t, wire.Get("messages").IsArray())
					require.JSONEq(t, `["system","developer","user","assistant","tool"]`, wire.Get("messages.#.role").Raw)
					require.Equal(t, gjson.String, wire.Get("messages.0.content").Type)
					require.Equal(t, "text", wire.Get("messages.1.content.0.type").String())
					require.Equal(t, "text", wire.Get("messages.2.content.0.type").String())
					require.Equal(t, userText, wire.Get("messages.2.content.0.text").String())
					require.Len(t, wire.Get("messages.3.tool_calls").Array(), 1)
					call := wire.Get("messages.3.tool_calls.0")
					require.Equal(t, "function", call.Get("type").String())
					require.Equal(t, "call_identity_lookup", call.Get("id").String())
					require.Equal(t, "lookup", call.Get("function.name").String())
					require.Equal(t, arguments, call.Get("function.arguments").String())
					require.Equal(t, "call_identity_lookup", wire.Get("messages.4.tool_call_id").String())
					require.Equal(t, toolOutput, wire.Get("messages.4.content").String())
					require.JSONEq(t, `{"type":"function","function":{"name":"lookup"}}`, wire.Get("tool_choice").Raw)
					definition = definition.Get("function")
				} else {
					require.False(t, wire.Get("messages").Exists())
					require.True(t, wire.Get("input").IsArray())
					input := wire.Get("input").Array()
					if tc.oauth {
						require.Equal(t, gjson.String, wire.Get("instructions").Type)
					} else {
						require.False(t, wire.Get("instructions").Exists())
					}
					if tc.oauth && !tc.jsonMode {
						require.Len(t, input, 4)
					} else {
						require.Len(t, input, 5)
						role := "system"
						if tc.jsonMode {
							role = "developer"
							require.Equal(t, "json_object", wire.Get("text.format.type").String())
						}
						require.Equal(t, role, input[0].Get("role").String())
						require.Equal(t, gjson.String, input[0].Get("content").Type)
						input = input[1:]
					}
					require.Equal(t, "developer", input[0].Get("role").String())
					require.Equal(t, "input_text", input[0].Get("content.0.type").String())
					require.Equal(t, "user", input[1].Get("role").String())
					require.Equal(t, "input_text", input[1].Get("content.0.type").String())
					require.Equal(t, userText, input[1].Get("content.0.text").String())
					expectedCallID := "call_identity_lookup"
					if tc.oauth {
						expectedCallID = "fc_identity_lookup"
					}
					require.Equal(t, "function_call", input[2].Get("type").String())
					require.Equal(t, expectedCallID, input[2].Get("call_id").String())
					require.Equal(t, "lookup", input[2].Get("name").String())
					require.Equal(t, arguments, input[2].Get("arguments").String())
					require.Equal(t, "function_call_output", input[3].Get("type").String())
					require.Equal(t, expectedCallID, input[3].Get("call_id").String())
					require.Equal(t, toolOutput, input[3].Get("output").String())
					require.JSONEq(t, `{"type":"function","name":"lookup"}`, wire.Get("tool_choice").Raw)
				}
				require.Equal(t, "lookup", definition.Get("name").String())
				require.Equal(t, "Find release notes", definition.Get("description").String())
				require.JSONEq(t, parameters, definition.Get("parameters").Raw)
			})
		}
	})

	t.Run("instruction_policy", func(t *testing.T) {
		for _, tc := range routes {
			t.Run(tc.name, func(t *testing.T) {
				_, wire := forward(t, tc)
				systemPath := "input.0.content"
				developerPath := "input.1.content.0.text"
				if tc.raw {
					systemPath = "messages.0.content"
					developerPath = "messages.1.content.0.text"
				} else if tc.oauth {
					systemPath = "instructions"
					if !tc.jsonMode {
						developerPath = "input.0.content.0.text"
					}
				}
				checks := []struct{ path, want string }{
					{systemPath, neutralOpener + "\n" + systemBusiness},
					{developerPath, neutralOpener + "\n" + developerBusiness},
				}
				if tc.jsonMode {
					checks = append(checks, checks[0])
					checks[len(checks)-1].path = "input.0.content"
				}
				for _, check := range checks {
					if got := wire.Get(check.path).String(); got != check.want {
						t.Errorf("%s: got %q, want %q", check.path, got, check.want)
					}
				}
			})
		}
	})
}
