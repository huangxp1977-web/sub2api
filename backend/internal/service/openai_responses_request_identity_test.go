package service

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type openAIInstructionIdentityRequest struct {
	method string
	url    string
	header http.Header
	body   []byte
}

type openAIInstructionIdentityUpstream struct {
	requests []openAIInstructionIdentityRequest
}

func (u *openAIInstructionIdentityUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	u.requests = append(u.requests, openAIInstructionIdentityRequest{
		method: req.Method,
		url:    req.URL.String(),
		header: req.Header.Clone(),
		body:   body,
	})
	if err != nil {
		return nil, err
	}
	response := namespaceForwardOKResponse
	if instructions := gjson.GetBytes(body, "instructions"); instructions.Exists() {
		response, err = sjson.SetRaw(response, "instructions", instructions.Raw)
		if err != nil {
			return nil, err
		}
	}
	return newOpenAIRejectedFieldTestResponse(http.StatusOK, response), nil
}

func (u *openAIInstructionIdentityUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestOpenAIResponsesNativeHTTPInstructionIdentity(t *testing.T) {
	const claude = "You are a Claude agent, built on Anthropic's Claude Agent SDK."
	const codex = "You are Codex, a coding agent based on GPT-5.2."
	const followUp = "\n\nKeep the user's wording and return a checklist."
	const nativePath = "/v1/responses"
	const compactPath = nativePath + "/compact"
	const neutral = "You are an AI agent." + followUp

	for _, tt := range []struct {
		name         string
		instructions any
		sanitized    bool
		path         string
		pattern      string
		noHTTPMarker bool
	}{
		{name: "Claude opener", instructions: claude + followUp, sanitized: true},
		{name: "Codex opener", instructions: codex + followUp, sanitized: true},
		{name: "brand discussion", instructions: "Compare Claude, Codex, and GPT in one paragraph."},
		{name: "quoted opener", instructions: `"` + claude + `" is a quotation.`},
		{name: "blank", instructions: " \t\n"},
		{name: "empty", instructions: ""},
		{name: "omitted"},
		{name: "object", instructions: map[string]any{"text": claude + followUp}},
		{name: "number", instructions: 42},
		// These entries exercise Forward's route gate directly with the same Responses payload,
		// not the production Chat handler or any other route adapter.
		{name: "Forward via compact route", instructions: claude + followUp, path: compactPath},
		{name: "Forward via Chat path", instructions: claude + followUp, path: "/v1/chat/completions"},
		{name: "Forward via non-standard path", instructions: claude + followUp, path: "/proxy/responses"},
		{name: "Forward via parameterized route", instructions: claude + followUp, path: nativePath, pattern: "/v1/:endpoint"},
		{name: "Forward without HTTP marker", instructions: claude + followUp, noHTTPMarker: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			payload := map[string]any{
				"model": "gpt-5.2",
				"input": []any{map[string]any{
					"role":    "user",
					"content": claude + "\nCopied user marker; keep this verbatim.",
				}},
				"tools": []any{map[string]any{
					"type":       "function",
					"name":       "lookup_marker",
					"parameters": map[string]any{"type": "object", "properties": map[string]any{}},
				}},
				"metadata":     map[string]any{"opaque_marker": "keep: " + codex},
				"conversation": "conv_identity_marker",
				"store":        false,
			}
			if tt.instructions != nil {
				payload["instructions"] = tt.instructions
			}
			body, err := json.Marshal(payload)
			require.NoError(t, err)

			path := tt.path
			if path == "" {
				path = nativePath
			}
			pattern := tt.pattern
			if pattern == "" {
				pattern = path
			}
			upstream := &openAIInstructionIdentityUpstream{}
			svc := newOpenAIRejectedFieldTestService(nil)
			svc.httpUpstream = upstream
			account := newOpenAIRejectedFieldTestAccount()
			var fullPath string
			router := gin.New()
			router.POST(pattern, func(c *gin.Context) {
				fullPath = c.FullPath()
				if !tt.noHTTPMarker {
					SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
				}
				incoming, err := io.ReadAll(c.Request.Body)
				require.NoError(t, err)
				result, err := svc.Forward(c.Request.Context(), c, account, incoming)
				require.NoError(t, err)
				require.NotNil(t, result)
			})
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "curl/8.0")
			caller := httptest.NewRecorder()
			router.ServeHTTP(caller, req)

			require.Equal(t, pattern, fullPath)
			require.Equal(t, http.StatusOK, caller.Code, caller.Body.String())
			require.True(t, gjson.ValidBytes(caller.Body.Bytes()), "caller response must be JSON")
			require.Len(t, upstream.requests, 1)
			forwarded := upstream.requests[0]
			require.Equal(t, http.MethodPost, forwarded.method)
			require.Equal(t, "Bearer sk-test", forwarded.header.Get("Authorization"))
			if path == compactPath {
				require.Equal(t, "https://compat.example"+compactPath, forwarded.url)
			} else {
				require.Equal(t, "https://compat.example"+nativePath, forwarded.url)
				for _, field := range []string{"input", "tools", "metadata", "conversation", "store"} {
					require.JSONEq(t, gjson.GetBytes(body, field).Raw, gjson.GetBytes(forwarded.body, field).Raw, field)
				}
			}

			original := gjson.GetBytes(body, "instructions")
			outbound := gjson.GetBytes(forwarded.body, "instructions")
			echoed := gjson.GetBytes(caller.Body.Bytes(), "instructions")
			require.Equal(t, original.Exists(), outbound.Exists(), "outbound instructions presence")
			require.Equal(t, original.Exists(), echoed.Exists(), "caller instructions presence")
			if original.Exists() {
				require.JSONEq(t, original.Raw, echoed.Raw, "caller instructions")
				if tt.sanitized {
					require.Equal(t, gjson.String, outbound.Type)
					require.Equal(t, neutral, outbound.String())
					require.NotEqual(t, neutral, echoed.String())
				} else {
					require.JSONEq(t, original.Raw, outbound.Raw, "outbound instructions")
				}
			}
		})
	}
}
