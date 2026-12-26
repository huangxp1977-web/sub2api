//go:build unit

package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOwnCodexMessagesSolDisabledThinking(t *testing.T) {
	for _, tc := range []struct {
		name, model, auth, thinking, max, mapped, want string
		denied                                         bool
	}{
		{"disabled", "gpt-6.2-sol", "", `,"thinking":{"type":"disabled"}`, "", "", "low", false},
		{"policymapped", "gpt-6.2-sol", "", `,"thinking":{"type":"disabled"}`, "medium", "high", "medium", false},
		{"policydenied", "gpt-6.2-sol", "", `,"thinking":{"type":"disabled"}`, "", "deny", "", true},
		{"no-compatible-ceiling", "gpt-6.2-sol", "", `,"thinking":{"type":"disabled"}`, "minimal", "", "", true},
		{"supported-ceiling", "gpt-6.2-sol", "", `,"thinking":{"type":"disabled"}`, "low", "", "low", false},
		{"default", "gpt-6.2-sol", "", "", "", "", "medium", false},
		{"different-model", "gpt-5.4", "", `,"thinking":{"type":"disabled"}`, "", "", "none", false},
		{"different-credentials", "gpt-6.2-sol", OpenAIAuthModePersonalAccessToken, `,"thinking":{"type":"disabled"}`, "", "", "none", false},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				stub := `data: {"type":"response.created","response":{"id":"resp_fixture","model":` + fmt.Sprintf("%q", tc.model) + `,"output":[]}}` + "\n\n" +
					`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"BLUE"}` + "\n\n" +
					`data: {"type":"response.completed","response":{"id":"resp_fixture","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"BLUE"}]}],"usage":{"input_tokens":7,"output_tokens":2}}}` + "\n\n"
				tr := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stub))}}
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}, httpUpstream: tr}
				a := &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-only"}}
				if tc.auth != "" {
					a.Credentials["auth_mode"] = tc.auth
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				ctx := (OpenAIAnthropicMessagesTarget{billing: tc.model, upstream: tc.model}).WithContext(c.Request.Context())
				body := []byte(fmt.Sprintf(`{"model":"claude-opus-5-5","max_tokens":15,"stream":%t,"messages":[{"role":"user","content":"Reply BLUE."}]%s}`, stream, tc.thinking))
				var maps []ReasoningEffortMapping
				if tc.mapped != "" {
					maps = []ReasoningEffortMapping{{From: "none", To: tc.mapped}}
				}
				ctx = WithOpenAIReasoningEffortPolicyForMessages(ctx, body, tc.max, maps, ReasoningEffortOverLimitDowngrade)
				c.Request = c.Request.WithContext(ctx)
				got, err := svc.ForwardAsAnthropic(ctx, c, a, body, "", "")
				if tc.denied {
					require.Empty(t, tr.requests)
					require.Error(t, err)
					require.Equal(t, http.StatusForbidden, rec.Code)
					return
				}
				if tc.name == "different-credentials" {
					// In v0.2.32 upstream validateGPT61CompatRequest rejects "none" for gpt-6.2-sol;
					// PAT credentials must not receive the standard-OAuth disabled->low rewrite.
					require.Empty(t, tr.requests)
					require.Error(t, err)
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.Contains(t, err.Error(), `does not support reasoning effort "none"`)
					return
				}
				require.NoError(t, err)
				require.Len(t, tr.requests, 1)
				require.Contains(t, tr.lastReq.URL.Path, "/backend-api/codex/responses")
				if tc.model == "gpt-6.2-sol" && tc.auth == "" {
					require.EqualValues(t, 16, gjson.GetBytes(tr.lastBody, "max_output_tokens").Int())
				}
				require.Equal(t, tc.want, gjson.GetBytes(tr.lastBody, "reasoning.effort").String())
				if tc.thinking != "" {
					require.False(t, gjson.GetBytes(tr.lastBody, "reasoning.summary").Exists())
				}
				require.Equal(t, http.StatusOK, rec.Code)
				require.NotNil(t, got)
				require.NotNil(t, got.ReasoningEffort)
				require.Equal(t, tc.want, *got.ReasoningEffort)
				require.Equal(t, 2, got.Usage.OutputTokens)
				require.Contains(t, rec.Body.String(), "BLUE")
				if stream {
					require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop"))
				}
			})
		}
	}
}
