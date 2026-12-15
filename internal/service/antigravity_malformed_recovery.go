package service

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
)

// malformedAntigravitySSELine checks the terminal failure before a transformer
// can emit tool blocks or turn the failed generation into a successful stop.
func malformedAntigravitySSELine(line string) bool {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "data:") {
		return false
	}
	var response struct {
		Response   json.RawMessage `json:"response"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
	}
	payload := []byte(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
	if json.Unmarshal(payload, &response) != nil {
		return false
	}
	if len(response.Response) > 0 {
		if json.Unmarshal(response.Response, &response) != nil {
			return false
		}
	}
	return len(response.Candidates) > 0 && response.Candidates[0].FinishReason == "MALFORMED_FUNCTION_CALL"
}

// Use the handler's existing account retry/failover budget, never a nested
// generation loop. One same-account retry at most; the handler also bounds
// account switches. No account penalty for a request-scoped generation failure.
// Once even headers/keepalives are committed, no replay is safe.
func antigravityMalformedRecoveryError(c *gin.Context) error {
	if c.Writer.Written() || IsResponseCommitted(c) || c.Request.Context().Err() != nil {
		return antigravity.ErrMalformedFunctionCall
	}
	return &UpstreamFailoverError{
		StatusCode:             http.StatusBadGateway,
		ResponseBody:           []byte(`{"type":"error","error":{"type":"malformed_function_call","message":"upstream returned MALFORMED_FUNCTION_CALL"}}`),
		RetryableOnSameAccount: true,
		SameAccountRetryMax:    1,
		RequestScopedTransient: true,
	}
}
