package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestMalformedP0CommittedForwardPreservesPartialUsageWithoutReplay(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"claude", "responses", "chat"} {
		t.Run(protocol, func(t *testing.T) {
			up := &queuedHTTPUpstreamStub{responses: []*http.Response{malformedP0Response(malformedP0PartialFrame + malformedP0Frame)}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, up)
			acc := newAntigravityCompatAccount(AccountTypeOAuth)
			body := []byte(`{"model":"claude-sonnet-4-6","stream":true,"max_tokens":512,"messages":[{"role":"user","content":"read safe.txt"}]}`)
			if protocol == "responses" {
				body = []byte(`{"model":"claude-sonnet-4-6","stream":true,"input":"read safe.txt"}`)
			}
			c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
			var result *ForwardResult
			var err error
			switch protocol {
			case "claude":
				result, err = svc.Forward(context.Background(), c, acc, body, false)
			case "responses":
				result, err = svc.ForwardAsResponses(context.Background(), c, acc, body, nil)
			case "chat":
				result, err = svc.ForwardAsChatCompletions(context.Background(), c, acc, body, nil)
			}
			require.ErrorIs(t, err, antigravity.ErrMalformedFunctionCall)
			var failover *UpstreamFailoverError
			require.NotErrorAs(t, err, &failover)
			require.NotNil(t, result)
			require.Equal(t, 12, result.Usage.InputTokens)
			require.Equal(t, 4, result.Usage.OutputTokens)
			require.Equal(t, 1, up.callCount)
			require.True(t, c.Writer.Written())
			require.Contains(t, rec.Body.String(), "malformed_function_call")
			require.NotContains(t, rec.Body.String(), "must-not-escape")
		})
	}
}
