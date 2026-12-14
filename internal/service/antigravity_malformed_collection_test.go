package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestMalformedP0ClaudeNonStreamRejectsBufferedToolBeforeError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, nil)
	c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", nil)
	result, err := svc.handleClaudeStreamToNonStreaming(c, malformedP0Response(malformedP0PartialFrame+malformedP0Frame), time.Now(), "test-model")
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Nil(t, result)
	require.Equal(t, 1, failover.SameAccountRetryMax)
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String())
}

func TestMalformedP0ClassifierLeavesOtherFinishReasonsUnchanged(t *testing.T) {
	for _, line := range []string{`data: {"candidates":[{"finishReason":"STOP"}]}`, `data: {"response":{"candidates":[{"finishReason":"MAX_TOKENS"}]}}`, `data: [DONE]`, `data: invalid`, `: ping`} {
		require.False(t, malformedAntigravitySSELine(line))
	}
	require.True(t, malformedAntigravitySSELine(`data: {"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}`))
	require.True(t, malformedAntigravitySSELine(malformedP0Frame))
}
