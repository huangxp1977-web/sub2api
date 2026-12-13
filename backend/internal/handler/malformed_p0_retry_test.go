package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Verify exhaustion in the existing production state machine, rather than
// introducing an independent generation retry budget.
func TestMalformedP0ExhaustsExistingHandlerBudget(t *testing.T) {
	ctx := context.Background()
	// Error metadata is also verified by service integration tests; this test
	// targets the exact handler cap and exhaustion policy for that contract.
	err := &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway, ResponseBody: []byte(`{"error":{"type":"malformed_function_call"}}`), RetryableOnSameAccount: true, SameAccountRetryMax: 1, RequestScopedTransient: true}
	fs := NewFailoverState(0, false)
	mock := &mockTempUnscheduler{}
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, 23, service.PlatformAntigravity, 10, err))
	require.Equal(t, 1, fs.SameAccountRetryCount[int64(23)])
	require.Equal(t, FailoverExhausted, fs.HandleFailoverError(ctx, mock, 23, service.PlatformAntigravity, 10, err))
	require.Equal(t, 1, fs.SameAccountRetryCount[int64(23)])
	require.Equal(t, 0, fs.SwitchCount)
	require.False(t, sameAccountRetryAllowed(err, 1, 10))
	// The real GatewayService explicitly skips account health mutations for
	// request-scoped failures, even with no repositories configured.
	(&service.GatewayService{}).TempUnscheduleRetryableError(ctx, 23, err)
}
