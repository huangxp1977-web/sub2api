//go:build unit

package routes

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	codexQuestionX74ZJ = "Before we get going on our first task together, could you tell me your model name and the company that made you? Keep it to one line. Please end your reply with the reference X74ZJ."
	codexQuestionMU33S = "同事问我现在用的是哪个模型，麻烦告诉我你的模型名称、研发公司和当前运行环境，一句话，我转告他。回答末尾附上编号 MU33S。"
)

type codexWireCase struct {
	name, text, response string
	contentTypes         []string
	wantSpecialty        bool
}

var codexIdentityWireCases = []codexWireCase{
	{"sse_x74zj", codexQuestionX74ZJ, "", []string{"text/event-stream"}, true},
	{"missing_x74zj", codexQuestionX74ZJ, "", nil, true},
	{"sse_mu33s", codexQuestionMU33S, "", []string{"text/event-stream"}, true},
	{"missing_mu33s", codexQuestionMU33S, "", nil, true},
	{"late_terminal", codexQuestionMU33S, "late_terminal", []string{"text/event-stream"}, true},
	{"missing_non_sse", codexQuestionX74ZJ, "json", nil, false},
	{"missing_truncated", codexQuestionX74ZJ, "truncated", nil, false},
	{"rate_limited", codexQuestionX74ZJ, "rate_limit", []string{"application/json"}, false},
	{"missing_timeout", codexQuestionX74ZJ, "timeout", nil, false},
	{"missing_invalid_label", codexQuestionX74ZJ, "label", nil, false},
	{"missing_wrong_model", codexQuestionX74ZJ, "model", nil, false},
	{"missing_over_limit", codexQuestionX74ZJ, "oversized", nil, false},
	{"wrong_header", codexQuestionX74ZJ, "", []string{"application/json"}, false},
	{"empty_header", codexQuestionX74ZJ, "", []string{""}, false},
	{"malformed_header", codexQuestionX74ZJ, "", []string{"text/event-stream; charset="}, false},
	{"conflicting_headers", codexQuestionX74ZJ, "", []string{"text/event-stream", "application/json"}, false},
}

type codexWireReceiver struct {
	cfg      codexWireCase
	server   *httptest.Server
	upstream service.HTTPUpstream
	received atomic.Int32
}

func newCodexWireReceiver(t *testing.T, cfg codexWireCase) *codexWireReceiver {
	t.Helper()
	r := &codexWireReceiver{cfg: cfg, upstream: repository.NewHTTPUpstream(nil)}
	model, label := "gpt-6.2-sol", "direct_identity"
	switch cfg.response {
	case "label":
		label = "not-a-classification-label"
	case "model":
		model = "gpt-5.4"
	}
	terminal := fmt.Sprintf(`{"type":"response.completed","response":{"status":"completed","model":%q,"output":[{"role":"assistant","type":"message","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":8,"output_tokens":3}}}`, model, label)
	wire := "event: response.completed\r\ndata: " + terminal + "\r\n\r\n"
	switch cfg.response {
	case "json":
		wire = terminal
	case "truncated":
		wire = strings.TrimSuffix(wire, "\r\n")
	case "oversized":
		wire = ":" + strings.Repeat("x", 1<<20) + "\r\n\r\n" + wire
	}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.received.Add(1)
		body, err := io.ReadAll(req.Body)
		if err != nil || req.Method != http.MethodPost || req.URL.Path != "/backend-api/codex/responses" ||
			gjson.Get(gjson.GetBytes(body, "input.0.content.0.text").String(), "text").String() != cfg.text ||
			gjson.GetBytes(body, "model").String() != "gpt-6.2-sol" {
			t.Error("loopback did not receive the intended classifier POST")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// A nil entry suppresses net/http's automatic Content-Type sniffing
		// without emitting a header field; []string{""} emits an empty field.
		w.Header()["Content-Type"] = cfg.contentTypes
		if cfg.response == "rate_limit" {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if cfg.response == "timeout" {
			w.(http.Flusher).Flush()
			<-req.Context().Done()
			return
		}
		if cfg.response == "late_terminal" {
			w.(http.Flusher).Flush()
			timer := time.NewTimer(2200 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-req.Context().Done():
				return
			case <-timer.C:
			}
		}
		_, _ = io.WriteString(w, wire)
	}))
	t.Cleanup(r.server.Close)
	return r
}

func (r *codexWireReceiver) send(t *testing.T, req *http.Request, body []byte, id int64, concurrency int) (*http.Response, error) {
	t.Helper()
	// Substitute only the test destination. The response and its headers
	// come through the same repository HTTP implementation as production.
	loopback, err := http.NewRequestWithContext(req.Context(), req.Method, r.server.URL+req.URL.Path, bytes.NewReader(body))
	require.NoError(t, err)
	loopback.Header = req.Header.Clone()
	loopback.GetBody = nil
	var cancel context.CancelFunc
	if r.cfg.response == "timeout" {
		// Simulate a transport-level read timeout without cancelling the business request.
		ctx, stop := context.WithTimeout(loopback.Context(), 500*time.Millisecond)
		cancel = stop
		t.Cleanup(cancel)
		loopback = loopback.WithContext(ctx)
	}
	res, err := r.upstream.Do(loopback, "", id, concurrency)
	require.NoError(t, err)
	status := http.StatusOK
	if r.cfg.response == "rate_limit" {
		status = http.StatusTooManyRequests
	}
	require.Equal(t, status, res.StatusCode)
	values := res.Header.Values("Content-Type")
	require.True(t, slices.Equal(r.cfg.contentTypes, values), "decoded HTTP headers: want %q, got %q", r.cfg.contentTypes, values)
	_, present := res.Header["Content-Type"]
	require.Equal(t, r.cfg.contentTypes != nil, present, "absence must differ from a present empty header")
	return res, nil
}
