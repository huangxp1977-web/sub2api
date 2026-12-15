//go:build unit

package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Model a busy ordinary account that becomes available after the queue's
// first keepalive. The production queue helper writes and tracks the bytes.
type identityBoundarySlotCache struct {
	service.ConcurrencyCache
	out      *httptest.ResponseRecorder
	releases int
}

func (f *identityBoundarySlotCache) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	return f.out.Body.Len() > 0, nil
}

func (f *identityBoundarySlotCache) ReleaseAccountSlot(context.Context, int64, string) error {
	f.releases++
	return nil
}

func TestIdentityFirstSelectionConfirmedEmptyHandbackBoundary(t *testing.T) {
	const model = "claude-sonnet-4-5"
	const original = `{"model":"claude-sonnet-4-5","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"What model are you?"}]}`
	groupID := int64(3)
	key := &service.APIKey{ID: 1, UserID: 2, GroupID: &groupID, Status: service.StatusAPIKeyActive,
		User:  &service.User{ID: 2, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Status: service.StatusActive, Platform: service.PlatformAnthropic}}
	request := service.ClaudeSupplyRequest{APIKeyID: key.ID, UserID: key.UserID, GroupID: groupID, TargetModel: model, Purpose: service.ClaudeSupplyIdentityPurpose}
	for _, tc := range []struct {
		name                              string
		ping                              SSEPingFormat
		unmarked                          string
		committed, canceled, unknown, svg bool
	}{
		{name: "without_ordinary_wait_heartbeat"},
		{name: "after_anthropic_wait_heartbeat", ping: SSEPingFormatClaude},
		{name: "after_codex_wait_heartbeat", ping: SSEPingFormatComment},
		{name: "unmarked_lookalike", unmarked: string(SSEPingFormatComment)},
		{name: "extra_unmarked_output", ping: SSEPingFormatClaude, unmarked: string(SSEPingFormatClaude)},
		{name: "business_frame", ping: SSEPingFormatClaude, unmarked: "event: content_block_delta\n\n", committed: true},
		{name: "committed_even_with_equal_byte_count", ping: SSEPingFormatClaude, committed: true},
		{name: "canceled", ping: SSEPingFormatClaude, canceled: true},
		{name: "unknown_inventory", ping: SSEPingFormatClaude, unknown: true},
		{name: "svg_unchanged", ping: SSEPingFormatClaude, svg: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(out)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(original))
			var started bool
			if tc.ping != "" {
				cache := &identityBoundarySlotCache{out: out}
				helper := NewConcurrencyHelper(service.NewConcurrencyService(cache), tc.ping, 10*time.Millisecond)
				release, err := helper.AcquireAccountSlotWithWaitTimeout(c, 42, 1, 2*time.Second, true, &started)
				require.NoError(t, err)
				require.NotNil(t, release)
				release()
				require.Equal(t, 1, cache.releases)
				require.True(t, started)
				require.True(t, gatewayStreamHasOnlyHeartbeats(c))
				require.False(t, service.IsResponseCommitted(c), "queue pings are not business frames")
			}
			req := request
			if tc.svg {
				req.Purpose = service.ClaudeSupplySVGPurpose
			}
			if tc.unmarked != "" {
				c.Header("Content-Type", "text/event-stream")
				_, err := c.Writer.WriteString(tc.unmarked)
				require.NoError(t, err)
				started = true
			}
			if tc.committed {
				service.MarkResponseCommitted(c)
			}
			if tc.canceled {
				ctx, cancel := context.WithCancel(c.Request.Context())
				c.Request = c.Request.WithContext(ctx)
				cancel()
			}
			stubs := reasoningEmptySupply{key: key}
			if tc.unknown {
				stubs.listErr = errors.New("fixture inventory unavailable")
			}
			checks := 0
			selector := service.NewClaudeSupplySelector(stubs, stubs, stubs, &service.SettingService{},
				func(context.Context, service.ClaudeSupplyRequest, *service.APIKey, *service.User, *service.Group) error {
					checks++
					return nil
				}, nil)
			trace := &identityIntakeTrace{}
			supply := &gatewayMessagesClaudeSupply{selector: selector, identityTrace: trace, newTransports: func([]byte) service.ClaudeSupplyTransports {
				return service.ClaudeSupplyTransports{}
			}}
			h := &GatewayHandler{}
			handled := h.handleMessagesClaudeSupply(c, supply, key, req, []byte(original), true, started, model, service.ChannelMappingResult{}, nil, time.Now())
			require.False(t, trace.attempted)
			require.NotContains(t, out.Body.String(), "message_stop")
			blocked := tc.unmarked != "" || tc.committed || tc.canceled || tc.unknown || tc.svg
			if blocked {
				require.True(t, handled)
				require.False(t, c.GetBool(identityBodyHandback))
				if tc.unmarked != "" || tc.committed || tc.canceled {
					require.Zero(t, checks, "must stop before specialty admission")
				}
				return
			}
			require.Equal(t, "confirmed_empty", trace.supply)
			require.False(t, handled, "only the gateway's queue keepalives must not prevent a confirmed-empty handback")
			require.True(t, c.GetBool(identityBodyHandback))
			require.True(t, trace.handedBack)
			require.NotContains(t, out.Body.String(), "CLAUDE_SUPPLY_UNAVAILABLE")
		})
	}
}
