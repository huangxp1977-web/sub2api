package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIdentityClassifierCodexResponseBoundary(t *testing.T) {
	const terminal = `{"type":"response.completed","response":{"status":"completed","model":"gpt-6.2-sol","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"direct_identity"}]}]}}`
	const stream = "event: response.completed\r\ndata: " + terminal + "\r\n\r\n"
	for _, tc := range []struct {
		name, body, reason string
		header             []string
		atReadDeadline     bool
	}{
		{"standard", stream, "", []string{"text/event-stream; charset=utf-8"}, false},
		{"absent", stream, "", nil, false},
		{"absent_not_sse", terminal, "classifier_response_invalid", nil, false},
		{"absent_truncated", strings.TrimSuffix(stream, "\r\n"), "classifier_response_invalid", nil, false},
		{"absent_wrong_model", strings.ReplaceAll(stream, "gpt-6.2-sol", "gpt-5.4"), "classifier_response_invalid", nil, false},
		{"absent_invalid_label", strings.ReplaceAll(stream, "direct_identity", "not_a_label"), "classifier_response_invalid", nil, false},
		{"codex_prefix_at_old_limit", ":" + strings.Repeat("x", 16<<10) + "\r\n\r\n" + stream, "", nil, false},
		{"large_sse_prefix_within_limit", ":" + strings.Repeat("x", 24<<10) + "\r\n\r\n" + stream, "", []string{"text/event-stream"}, false},
		{"beyond_codex_limit", ":" + strings.Repeat("x", (1<<20)+8) + "\r\n\r\n" + stream, "classifier_response_invalid", []string{"text/event-stream"}, false},
		{"empty", stream, "classifier_response_invalid", []string{""}, false},
		{"wrong_type", stream, "classifier_response_invalid", []string{"application/json"}, false},
		{"malformed", stream, "classifier_response_invalid", []string{"text/event-stream; charset="}, false},
		{"conflict", stream, "classifier_response_invalid", []string{"text/event-stream", "application/json"}, false},
		{"absent_read_deadline", "", "classifier_transport_failure", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				w.Header()["Content-Type"] = tc.header // nil suppresses net/http sniffing
				if tc.atReadDeadline {
					if flusher, ok := w.(http.Flusher); ok {
						flusher.Flush()
					}
					<-r.Context().Done()
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			wait := 2 * time.Second
			if tc.atReadDeadline {
				wait = 200 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), wait)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(`{"fixture":true}`))
			require.NoError(t, err)
			req.GetBody = nil
			client := server.Client()
			var observed IdentityClassificationObservation
			body, reason := runIdentityClassificationRequest(ctx, client.Do, req, true, &observed)
			var label string
			if reason == "" {
				label, reason = decodeCodexIdentityClassification("gpt-6.2-sol", body, &observed)
			}
			require.Equal(t, tc.reason, reason)
			require.True(t, observed.Attempted)
			require.EqualValues(t, 1, sends.Load())
			if tc.reason == "" {
				require.Equal(t, "direct_identity", label)
			} else {
				require.Empty(t, label)
			}
			if tc.atReadDeadline {
				require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
			}
		})
	}
}
