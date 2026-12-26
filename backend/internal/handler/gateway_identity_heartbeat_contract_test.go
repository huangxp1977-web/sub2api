package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// The primitive already exists on custom. Exercise the byte accounting used by
// the disaster route without installing a new route or classifying a request.
func TestIdentityGatewayHeartbeatPrimitive(t *testing.T) {
	const ping = "event: ping\ndata: {\"type\":\"ping\"}\n\n"
	const comment = ": keepalive\n\n"
	const business = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\"}\n\n"
	for _, tc := range []struct {
		name, tracked, untracked string
		want                     bool
	}{
		{"empty", "", "", false},
		{"tracked_anthropic_ping", ping, "", true},
		{"tracked_codex_comment", comment, "", true},
		{"untracked_lookalike", "", ping, false},
		{"business_after_heartbeat", ping + comment, business, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.tracked != "" {
				n, err := c.Writer.WriteString(tc.tracked)
				require.NoError(t, err)
				recordGatewayStreamHeartbeat(c, n)
			}
			if tc.untracked != "" {
				_, err := c.Writer.WriteString(tc.untracked)
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, gatewayStreamHasOnlyHeartbeats(c))
		})
	}
}
