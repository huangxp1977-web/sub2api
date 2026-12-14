package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
)

// ClaudeSupplyTransport is the protocol boundary used after the selector has
// completed its final account and customer authorization checks. Implementations
// must not select another account or retry after Send has started.
type ClaudeSupplyTransport interface {
	Prepare(context.Context, *Account, string) (ClaudeSupplyAttempt, error)
}

// ClaudeSupplyTransports contains the fixed primary/fallback protocol adapters.
// The selector still owns eligibility and ordering; these adapters only validate
// the selected account's credentials and construct a single local send.
type ClaudeSupplyTransports struct {
	Antigravity ClaudeSupplyTransport
	Anthropic   ClaudeSupplyTransport
}

func (t ClaudeSupplyTransports) ForPlatform(platform string) ClaudeSupplyTransport {
	if platform == PlatformAntigravity {
		return t.Antigravity
	}
	if platform == PlatformAnthropic {
		return t.Anthropic
	}
	return nil
}

// DispatchClaudeSupply is the common approved-route entry. It deliberately
// delegates selection to ClaudeSupplySelector and sends exactly once through the
// protocol adapter selected by the resulting account platform.
func DispatchClaudeSupply(ctx context.Context, selector *ClaudeSupplySelector, req ClaudeSupplyRequest, transports ClaudeSupplyTransports) (ClaudeSupplyResult, error) {
	if selector == nil {
		return ClaudeSupplyResult{}, ErrClaudeSupplyUnavailable
	}
	return selector.Dispatch(ctx, req, func(ctx context.Context, account *Account, model string) (ClaudeSupplyAttempt, error) {
		transport := transports.ForPlatform(account.Platform)
		if transport == nil {
			return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
		}
		return transport.Prepare(ctx, account, model)
	})
}

// FakeClaudeSupplyTransport is a network-free protocol-faithful test transport.
// It records only non-secret routing facts and never contacts an upstream.
type FakeClaudeSupplyTransport struct {
	Platform string
	Protocol string
	Mu       sync.Mutex
	Calls    []FakeClaudeSupplyCall
	SendErr  error
}

type FakeClaudeSupplyCall struct {
	AccountID   int64
	Requested   string
	ActualModel string
	Protocol    string
	AuthKind    string
}

func (f *FakeClaudeSupplyTransport) Prepare(_ context.Context, account *Account, model string) (ClaudeSupplyAttempt, error) {
	if f == nil || account == nil || account.Platform != f.Platform || strings.TrimSpace(model) == "" {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	if f.Platform == PlatformAntigravity {
		if strings.TrimSpace(account.GetCredential("access_token")) == "" && strings.TrimSpace(account.GetCredential("api_key")) == "" {
			return ClaudeSupplyAttempt{}, errors.New("antigravity credentials unavailable")
		}
	} else if f.Platform == PlatformAnthropic {
		if strings.TrimSpace(account.GetCredential("api_key")) == "" && strings.TrimSpace(account.GetCredential("access_token")) == "" {
			return ClaudeSupplyAttempt{}, errors.New("anthropic credentials unavailable")
		}
	}

	authKind := "api_key"
	if strings.TrimSpace(account.GetCredential("access_token")) != "" {
		authKind = "oauth"
	}
	call := FakeClaudeSupplyCall{AccountID: account.ID, Requested: model, ActualModel: model, Protocol: f.Protocol, AuthKind: authKind}
	return ClaudeSupplyAttempt{
		Platform: account.Platform, AccountID: account.ID, ActualModel: model,
		Send: func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			f.Mu.Lock()
			f.Calls = append(f.Calls, call)
			err := f.SendErr
			f.Mu.Unlock()
			return err
		},
	}, nil
}

func NewFakeAntigravityClaudeTransport() *FakeClaudeSupplyTransport {
	return &FakeClaudeSupplyTransport{Platform: PlatformAntigravity, Protocol: "antigravity-generateContent"}
}

func NewFakeAnthropicClaudeTransport() *FakeClaudeSupplyTransport {
	return &FakeClaudeSupplyTransport{Platform: PlatformAnthropic, Protocol: "anthropic-messages"}
}

var (
	ErrClaudeSupplyNativeAlreadySent = errors.New("native Claude request already sent")
	ErrClaudeSupplyNativeTransport   = errors.New("native Claude transport failed")
	ErrClaudeSupplyNativeStatus      = errors.New("native Claude returned a non-success status")
	ErrClaudeSupplyNativeResponse    = errors.New("native Claude response is invalid or incomplete")
)

const claudeSupplyNativeResponseLimit = 8 << 20

// ClaudeSupplyNativeResult is a bounded snapshot of the native response.
type ClaudeSupplyNativeResult struct {
	StatusCode       int
	Header           http.Header
	Body             []byte
	ResponseComplete bool
	Usage            *ClaudeUsage // Final token evidence, only for a complete response.
	ObservedUsage    *ClaudeUsage // Diagnostic only; may contain partial or preliminary counts.
	PartialUsage     *ClaudeUsage // Validated reasoning SSE counters, excluding unknown output.
}

// ClaudeSupplyNativeAdapter owns one request and allows at most one send.
type ClaudeSupplyNativeAdapter struct {
	upstream        HTTPUpstream
	body            []byte
	allowCustomBase bool
	reasoning       bool
	validateBaseURL func(string) (string, error)
	sent            atomic.Bool
	liveTextSink    func(string, []byte) error
	liveReadTimeout time.Duration

	mu     sync.Mutex
	result ClaudeSupplyNativeResult
}

func NewClaudeSupplyNativeAdapter(upstream HTTPUpstream, body []byte, allowCustomBase bool, validateBaseURL func(string) (string, error)) *ClaudeSupplyNativeAdapter {
	return &ClaudeSupplyNativeAdapter{
		upstream: upstream, body: bytes.Clone(body),
		allowCustomBase: allowCustomBase, validateBaseURL: validateBaseURL,
	}
}

func (a *ClaudeSupplyNativeAdapter) Prepare(_ context.Context, account *Account, model string) (ClaudeSupplyAttempt, error) {
	if a == nil || a.upstream == nil || account == nil || account.Platform != PlatformAnthropic ||
		account.ID <= 0 || strings.TrimSpace(model) == "" || account.IsCustomBaseURLEnabled() {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	stream, valid := claudeSupplyNativeRequestMode(a.body, model)
	if !valid {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}

	var credential string
	baseURL := account.GetCredential("base_url")
	oauth := account.Type == AccountTypeOAuth
	switch account.Type {
	case AccountTypeOAuth:
		if baseURL != "" {
			return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
		}
		credential = account.GetCredential("access_token")
	case AccountTypeAPIKey:
		if baseURL != "" && baseURL != "https://api.anthropic.com" && baseURL != "https://api.anthropic.com/" {
			if !a.allowCustomBase || a.validateBaseURL == nil {
				return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
			}
			validated, err := a.validateBaseURL(baseURL)
			if err != nil {
				return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
			}
			baseURL = validated
		}
		credential = account.GetCredential("api_key")
	default:
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	if credential == "" || strings.IndexFunc(credential, func(r rune) bool { return r <= ' ' || r >= 0x7f }) >= 0 {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	targetURL := claudeAPIURL
	if !oauth && baseURL != "" {
		targetURL = buildClaudeSupplyAnthropicMessagesURL(baseURL)
	}

	var proxyURL string
	if account.ProxyID != nil {
		if account.Proxy == nil || account.Proxy.ID != *account.ProxyID {
			return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
		}
		proxyURL = account.Proxy.URL()
		if proxyURL == "" {
			return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
		}
	}
	id, concurrency := account.ID, account.Concurrency
	var apiKeyAuth http.Header
	if a.reasoning && !oauth {
		apiKeyAuth = make(http.Header)
		setAnthropicAPIKeyAuthHeader(apiKeyAuth, account, credential, baseURL)
	}
	var svgSupplierHeader string
	return ClaudeSupplyAttempt{
		Platform: PlatformAnthropic, AccountID: id, ActualModel: model, captureBillingAccount: true,
		setSVGSupplierHeader: func(name string) { svgSupplierHeader = name },
		Send: func(ctx context.Context) error {
			if !a.sent.CompareAndSwap(false, true) {
				return ErrClaudeSupplyNativeAlreadySent
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodPost, targetURL, bytes.NewReader(a.body))
			if err != nil {
				return ErrClaudeSupplyNativeTransport
			}
			req.GetBody = nil
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("anthropic-version", "2023-06-01")
			if stream {
				req.Header.Set("Accept", "text/event-stream")
			}
			if oauth {
				req.Header.Set("Authorization", "Bearer "+credential)
				req.Header.Set("anthropic-beta", claude.BetaOAuth)
			} else if apiKeyAuth != nil {
				for key, values := range apiKeyAuth {
					req.Header[key] = values
				}
			} else {
				req.Header.Set("x-api-key", credential)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			resp, doErr := a.upstream.Do(req, proxyURL, id, concurrency)
			if stream && a.liveTextSink != nil {
				return a.captureLiveText(ctx, resp, doErr, model, svgSupplierHeader)
			}
			return a.capture(ctx, resp, doErr, stream)
		},
	}, nil
}

func claudeSupplyNativeRequestMode(body []byte, model string) (stream, valid bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false, false
	}
	var hasModel, hasStream bool
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return false, false
		}
		switch key {
		case "model":
			var actual string
			if hasModel || dec.Decode(&actual) != nil || actual != model {
				return false, false
			}
			hasModel = true
		case "stream":
			var value *bool
			if hasStream || dec.Decode(&value) != nil || value == nil {
				return false, false
			}
			stream, hasStream = *value, true
		default:
			var value json.RawMessage
			if dec.Decode(&value) != nil {
				return false, false
			}
		}
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return false, false
	}
	_, err := dec.Token()
	return stream, hasModel && err == io.EOF
}

func (a *ClaudeSupplyNativeAdapter) Result() ClaudeSupplyNativeResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	result := a.result
	result.Header = result.Header.Clone()
	result.Body = bytes.Clone(result.Body)
	if result.Usage != nil {
		usage := *result.Usage
		result.Usage = &usage
	}
	if result.ObservedUsage != nil {
		usage := *result.ObservedUsage
		result.ObservedUsage = &usage
	}
	if result.PartialUsage != nil {
		usage := *result.PartialUsage
		result.PartialUsage = &usage
	}
	return result
}

func (a *ClaudeSupplyNativeAdapter) capture(ctx context.Context, resp *http.Response, doErr error, stream bool) error {
	var result ClaudeSupplyNativeResult
	defer func() {
		a.mu.Lock()
		a.result = result
		a.mu.Unlock()
	}()
	if resp != nil {
		result.StatusCode = resp.StatusCode
		result.Header = resp.Header.Clone()
		if resp.Body != nil {
			defer resp.Body.Close()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if doErr != nil {
		return ErrClaudeSupplyNativeTransport
	}
	if resp == nil {
		return ErrClaudeSupplyNativeResponse
	}

	var readErr error
	if resp.Body != nil {
		result.Body, readErr = io.ReadAll(io.LimitReader(resp.Body, claudeSupplyNativeResponseLimit+1))
	}
	tooLarge := len(result.Body) > claudeSupplyNativeResponseLimit
	if tooLarge {
		result.Body = result.Body[:claudeSupplyNativeResponseLimit]
	}
	if result.StatusCode < 200 || result.StatusCode >= 300 {
		if err := ctx.Err(); err != nil {
			return err
		}
		return ErrClaudeSupplyNativeStatus
	}
	var usage claudeSupplyNativeUsage
	var complete bool
	if stream {
		complete = claudeSupplyNativeSSE(result.Body, &usage)
	} else {
		message := claudeSupplyNativeObject(result.Body)
		complete = message.kind() == "message"
		if complete {
			usage.observe(message, true)
		}
	}
	if usage.seen {
		result.ObservedUsage = &usage.counts
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if readErr != nil || tooLarge || !complete {
		return ErrClaudeSupplyNativeResponse
	}
	result.ResponseComplete = true
	if !usage.invalid && usage.input && usage.finalOutput {
		result.Usage = &usage.counts
	}
	return nil
}

func claudeSupplyNativeSSE(body []byte, usage *claudeSupplyNativeUsage) bool {
	body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
	var event string
	var eventSet bool
	var data strings.Builder
	var started, deltas, stopped bool
	blocks := make(map[int]bool) // True while open; retain stopped indices to reject reuse.
	var openBlocks int
	for len(body) != 0 {
		end := bytes.IndexAny(body, "\r\n")
		if end < 0 {
			return false // EOF cannot terminate a line or dispatch a frame.
		}
		line := body[:end]
		if body[end] == '\r' && end+1 < len(body) && body[end+1] == '\n' {
			end++
		}
		body = body[end+1:]
		if len(line) != 0 {
			field, value, _ := bytes.Cut(line, []byte(":"))
			value = bytes.TrimPrefix(value, []byte(" "))
			switch string(field) {
			case "event":
				event, eventSet = string(value), true
			case "data":
				data.Write(value)
				data.WriteByte('\n')
			}
			continue
		}
		if data.Len() == 0 {
			if eventSet {
				return false
			}
			continue
		}
		frame := claudeSupplyNativeObject([]byte(data.String()[:data.Len()-1]))
		kind := frame.kind()
		if !eventSet || kind == "" || event != kind {
			return false
		}
		event, eventSet = "", false
		data.Reset()
		if kind == "ping" {
			continue
		}
		if stopped || kind == "error" {
			return false
		}
		switch kind {
		case "message_start":
			message := claudeSupplyNativeObject(frame["message"])
			content := message["content"]
			if started || message.kind() != "message" || len(content) < 2 || content[0] != '[' ||
				len(bytes.TrimSpace(content[1:len(content)-1])) != 0 {
				return false
			}
			started = true
			usage.observe(message, false)
		case "content_block_start", "content_block_delta", "content_block_stop":
			index, valid := claudeSupplyNativeNonnegativeInt(frame["index"])
			if !started || deltas || !valid {
				return false
			}
			open, seen := blocks[index]
			if kind == "content_block_start" {
				if seen {
					return false
				}
				blocks[index] = true
				openBlocks++
			} else if !open {
				return false
			} else if kind == "content_block_stop" {
				blocks[index] = false
				openBlocks--
			}
		case "message_delta":
			delta := frame["delta"]
			if !started || openBlocks != 0 || len(delta) == 0 || delta[0] != '{' {
				return false
			}
			deltas = true
			usage.observe(frame, true)
		case "message_stop":
			if !deltas {
				return false
			}
			stopped = true
		}
	}
	return stopped && !eventSet && data.Len() == 0
}

// SetLiveTextSink configures the request-local customer delivery callback before dispatch.
// A nil sink leaves the existing buffered capture behavior unchanged.
func (a *ClaudeSupplyNativeAdapter) SetLiveTextSink(sink func(string, []byte) error) {
	a.liveTextSink = sink
}

// claudeSupplyLiveBody owns a live response body. Closing it interrupts a
// blocked upstream read without moving protocol parsing or client writes to a goroutine.
type claudeSupplyLiveBody struct {
	io.ReadCloser
	idle     time.Duration
	once     sync.Once
	closeErr error
}

var errClaudeSupplyLiveIdle = errors.New("Claude supply live read timed out")

func watchClaudeSupplyLiveBody(ctx context.Context, body io.ReadCloser, idle time.Duration) (*claudeSupplyLiveBody, func()) {
	b := &claudeSupplyLiveBody{ReadCloser: body, idle: idle}
	stop := context.AfterFunc(ctx, func() { _ = b.Close() })
	return b, func() {
		stop()
		_ = b.Close()
	}
}

func (b *claudeSupplyLiveBody) Close() error {
	b.once.Do(func() { b.closeErr = b.ReadCloser.Close() })
	return b.closeErr
}

func (b *claudeSupplyLiveBody) Read(p []byte) (int, error) {
	if b.idle <= 0 {
		return b.ReadCloser.Read(p)
	}
	// Scope the timer to the underlying read, not downstream writes or frame processing.
	expired := make(chan struct{})
	timer := time.AfterFunc(b.idle, func() {
		_ = b.Close()
		close(expired)
	})
	n, err := b.ReadCloser.Read(p)
	if !timer.Stop() {
		<-expired
		return 0, errClaudeSupplyLiveIdle
	}
	return n, err
}

func (a *ClaudeSupplyNativeAdapter) captureLiveText(ctx context.Context, resp *http.Response, doErr error, model, svgSupplierHeader string) error {
	var result ClaudeSupplyNativeResult
	defer func() {
		a.mu.Lock()
		a.result = result
		a.mu.Unlock()
	}()
	var body *claudeSupplyLiveBody
	if resp != nil {
		result.StatusCode = resp.StatusCode
		if resp.Body != nil {
			var stop func()
			body, stop = watchClaudeSupplyLiveBody(ctx, resp.Body, a.liveReadTimeout)
			defer stop()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if doErr != nil {
		return ErrClaudeSupplyNativeTransport
	}
	if resp == nil || resp.Body == nil {
		return ErrClaudeSupplyNativeResponse
	}
	if resp.StatusCode != http.StatusOK {
		return ErrClaudeSupplyNativeStatus
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "text/event-stream" {
		return ErrClaudeSupplyNativeResponse
	}
	s := claudeSupplyNativeLiveText{ctx: ctx, model: model, sink: a.liveTextSink, open: -1, trackPartial: a.reasoning}
	if a.reasoning {
		if id := strings.TrimSpace(resp.Header.Get("x-request-id")); id != "" {
			result.Header = make(http.Header)
			result.Header.Set("x-request-id", id)
		}
	}
	if err := s.read(body); err != nil {
		result.PartialUsage = s.partialUsage
		return err
	}
	// Keep only the configured supplier attribution for SVG settlement.
	// The live sink does not receive upstream headers.
	if svgSupplierHeader != "" {
		if id := strings.TrimSpace(resp.Header.Get(svgSupplierHeader)); id != "" {
			result.Header = make(http.Header)
			result.Header.Set(svgSupplierHeader, id)
		}
	}
	result.ResponseComplete = true
	result.Usage = &s.usage.counts
	return nil
}

type claudeSupplyNativeLiveText struct {
	ctx            context.Context
	model          string
	sink           func(string, []byte) error
	usage          claudeSupplyNativeUsage
	started        bool
	text           bool
	stopped        bool
	open, next     int
	visibleIndex   int
	thinking       bool
	thinkingSigned bool
	final          map[string]any
	trackPartial   bool
	partialUsage   *ClaudeUsage
}

func (s *claudeSupplyNativeLiveText) snapshotPartialUsage() {
	if !s.trackPartial || !s.usage.input || s.usage.invalid {
		return
	}
	counts := s.usage.counts
	if !s.usage.finalOutput {
		// message_start output is preliminary, not evidence of delivered output.
		counts.OutputTokens = 0
	}
	s.partialUsage = &counts
}

func (s *claudeSupplyNativeLiveText) read(body io.Reader) error {
	r := bufio.NewReader(io.LimitReader(body, claudeSupplyNativeResponseLimit+1))
	var event string
	var data strings.Builder
	total := 0
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		line, err := r.ReadString('\n')
		if ctxErr := s.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err == io.EOF && line == "" {
			break
		}
		firstLine := total == 0
		total += len(line)
		if err != nil || total > claudeSupplyNativeResponseLimit {
			return ErrClaudeSupplyNativeResponse
		}
		line = strings.TrimSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\r")
		if firstLine {
			line = strings.TrimPrefix(line, string([]byte{0xef, 0xbb, 0xbf}))
		}
		if line == "" {
			if event == "" && data.Len() == 0 {
				continue
			}
			if event == "" || data.Len() == 0 {
				return ErrClaudeSupplyNativeResponse
			}
			frame := claudeSupplyNativeObject([]byte(data.String()[:data.Len()-1]))
			if frame.kind() != event {
				return ErrClaudeSupplyNativeResponse
			}
			if err := s.frame(event, frame); err != nil {
				return err
			}
			event = ""
			data.Reset()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			if event != "" || value == "" {
				return ErrClaudeSupplyNativeResponse
			}
			event = value
		case "data":
			data.WriteString(value)
			data.WriteByte('\n')
		default:
			return ErrClaudeSupplyNativeResponse
		}
	}
	if !s.stopped || event != "" || data.Len() != 0 || s.usage.invalid || !s.usage.input || !s.usage.finalOutput {
		return ErrClaudeSupplyNativeResponse
	}
	if err := s.emit("message_delta", s.final); err != nil {
		return err
	}
	return s.emit("message_stop", map[string]any{"type": "message_stop"})
}

func (s *claudeSupplyNativeLiveText) emit(kind string, payload map[string]any) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ErrClaudeSupplyNativeResponse
	}
	return s.sink(kind, encoded)
}

func claudeSupplyLiveUsage(frame claudeSupplyNativeFields, required string) (map[string]int, bool) {
	fields := claudeSupplyNativeObject(frame["usage"])
	ret := make(map[string]int)
	for _, key := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		if raw, present := fields[key]; present {
			value, ok := claudeSupplyNativeNonnegativeInt(raw)
			if !ok {
				return nil, false
			}
			ret[key] = value
		}
	}
	_, present := ret[required]
	return ret, present
}

func claudeSupplyLiveString(raw json.RawMessage) (string, bool) {
	var value *string
	if !utf8.Valid(raw) || json.Unmarshal(raw, &value) != nil || value == nil {
		return "", false
	}
	return *value, true
}

func (s *claudeSupplyNativeLiveText) frame(kind string, frame claudeSupplyNativeFields) error {
	if kind == "ping" {
		return nil
	}
	if s.stopped || (s.final != nil && kind != "message_stop") {
		return ErrClaudeSupplyNativeResponse
	}
	payload := map[string]any{"type": kind}
	switch kind {
	case "message_start":
		m := claudeSupplyNativeObject(frame["message"])
		id, _ := claudeSupplyLiveString(m["id"])
		actual, _ := claudeSupplyLiveString(m["model"])
		role, _ := claudeSupplyLiveString(m["role"])
		var content []json.RawMessage
		usage, ok := claudeSupplyLiveUsage(m, "input_tokens")
		if s.started || m.kind() != "message" || strings.TrimSpace(id) == "" || actual != s.model || role != "assistant" ||
			json.Unmarshal(m["content"], &content) != nil || content == nil || len(content) != 0 ||
			string(m["stop_reason"]) != "null" || string(m["stop_sequence"]) != "null" || !ok {
			return ErrClaudeSupplyNativeResponse
		}
		s.usage.observe(m, false)
		if s.usage.invalid {
			return ErrClaudeSupplyNativeResponse
		}
		s.snapshotPartialUsage()
		s.started = true
		payload["message"] = map[string]any{"id": id, "type": "message", "model": actual, "role": role, "content": content, "stop_reason": nil, "stop_sequence": nil, "usage": usage}
	case "content_block_start", "content_block_delta", "content_block_stop":
		index, ok := claudeSupplyNativeNonnegativeInt(frame["index"])
		if !s.started || !ok {
			return ErrClaudeSupplyNativeResponse
		}
		payload["index"] = index
		switch kind {
		case "content_block_start":
			block := claudeSupplyNativeObject(frame["content_block"])
			if s.trackPartial && block.kind() == "thinking" && s.open == -1 && index == s.next {
				if _, ok := claudeSupplyLiveString(block["thinking"]); !ok {
					return ErrClaudeSupplyNativeResponse
				}
				s.open, s.thinking = index, true
				s.thinkingSigned = false
				if raw, present := block["signature"]; present {
					value, ok := claudeSupplyLiveString(raw)
					if !ok || value != "" {
						return ErrClaudeSupplyNativeResponse
					}
				}
				return nil
			}
			text, ok := claudeSupplyLiveString(block["text"])
			if s.open != -1 || index != s.next || block.kind() != "text" || !ok {
				return ErrClaudeSupplyNativeResponse
			}
			s.open = index
			payload["index"] = s.visibleIndex
			s.text = s.text || strings.TrimSpace(text) != ""
			payload["content_block"] = map[string]any{"type": "text", "text": text}
		case "content_block_delta":
			delta := claudeSupplyNativeObject(frame["delta"])
			if s.thinking && index == s.open {
				switch delta.kind() {
				case "thinking_delta":
					if _, ok := claudeSupplyLiveString(delta["thinking"]); ok && !s.thinkingSigned {
						return nil
					}
				case "signature_delta":
					if value, ok := claudeSupplyLiveString(delta["signature"]); ok && strings.TrimSpace(value) != "" && !s.thinkingSigned {
						s.thinkingSigned = true
						return nil
					}
				}
				return ErrClaudeSupplyNativeResponse
			}
			text, ok := claudeSupplyLiveString(delta["text"])
			if index != s.open || delta.kind() != "text_delta" || !ok {
				return ErrClaudeSupplyNativeResponse
			}
			s.text = s.text || strings.TrimSpace(text) != ""
			payload["index"] = s.visibleIndex
			payload["delta"] = map[string]any{"type": "text_delta", "text": text}
		case "content_block_stop":
			if index != s.open {
				return ErrClaudeSupplyNativeResponse
			}
			s.open = -1
			s.next++
			if s.thinking {
				if !s.thinkingSigned {
					return ErrClaudeSupplyNativeResponse
				}
				s.thinking = false
				return nil
			}
			payload["index"] = s.visibleIndex
			s.visibleIndex++
		}
	case "message_delta":
		delta := claudeSupplyNativeObject(frame["delta"])
		reason, _ := claudeSupplyLiveString(delta["stop_reason"])
		var sequence any
		if reason == "stop_sequence" {
			value, _ := claudeSupplyLiveString(delta["stop_sequence"])
			if value == "" {
				return ErrClaudeSupplyNativeResponse
			}
			sequence = value
		} else if (reason != "end_turn" && reason != "max_tokens" && reason != "refusal") || string(delta["stop_sequence"]) != "null" {
			return ErrClaudeSupplyNativeResponse
		}
		usage, ok := claudeSupplyLiveUsage(frame, "output_tokens")
		if !s.started || s.open != -1 || !s.text || !ok {
			return ErrClaudeSupplyNativeResponse
		}
		s.usage.observe(frame, true)
		if s.usage.invalid {
			return ErrClaudeSupplyNativeResponse
		}
		s.snapshotPartialUsage()
		payload["delta"] = map[string]any{"stop_reason": reason, "stop_sequence": sequence}
		payload["usage"] = usage
		s.final = payload
		return nil
	case "message_stop":
		if s.final == nil {
			return ErrClaudeSupplyNativeResponse
		}
		s.stopped = true
		return nil
	default:
		return ErrClaudeSupplyNativeResponse
	}
	return s.emit(kind, payload)
}

type claudeSupplyNativeFields map[string]json.RawMessage

// Duplicate keys are present but unusable. This lets usage validation reject
// ambiguous evidence without losing valid siblings or failing the protocol.
func claudeSupplyNativeObject(body []byte) claudeSupplyNativeFields {
	dec := json.NewDecoder(bytes.NewReader(body))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	fields := make(claudeSupplyNativeFields)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil
		}
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return nil
		}
		if _, duplicate := fields[key]; duplicate {
			value = nil
		}
		fields[key] = value
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	return fields
}

func (f claudeSupplyNativeFields) kind() string {
	var kind string
	if json.Unmarshal(f["type"], &kind) != nil {
		return ""
	}
	return kind
}

func claudeSupplyNativeNonnegativeInt(raw json.RawMessage) (int, bool) {
	var value *int
	if json.Unmarshal(raw, &value) != nil || value == nil || *value < 0 {
		return 0, false
	}
	return *value, true
}

type claudeSupplyNativeUsage struct {
	counts      ClaudeUsage
	seen        bool
	invalid     bool
	input       bool
	finalOutput bool
}

func (u *claudeSupplyNativeUsage) observe(message claudeSupplyNativeFields, finalOutput bool) {
	raw, present := message["usage"]
	if !present {
		return
	}
	fields := claudeSupplyNativeObject(raw)
	if fields == nil {
		u.invalid = true
		return
	}
	// Stream counters are cumulative snapshots, not increments.
	if u.counter(fields, "input_tokens", &u.counts.InputTokens) {
		u.input = true
	}
	if u.counter(fields, "output_tokens", &u.counts.OutputTokens) && finalOutput {
		u.finalOutput = true
	}
	u.counter(fields, "cache_creation_input_tokens", &u.counts.CacheCreationInputTokens)
	u.counter(fields, "cache_read_input_tokens", &u.counts.CacheReadInputTokens)
	if raw, present := fields["cache_creation"]; present && !bytes.Equal(raw, []byte("null")) {
		breakdown := claudeSupplyNativeObject(raw)
		if breakdown == nil {
			u.invalid = true
			return
		}
		u.counter(breakdown, "ephemeral_5m_input_tokens", &u.counts.CacheCreation5mTokens)
		u.counter(breakdown, "ephemeral_1h_input_tokens", &u.counts.CacheCreation1hTokens)
	}
}

func (u *claudeSupplyNativeUsage) counter(fields claudeSupplyNativeFields, key string, dest *int) bool {
	raw, present := fields[key]
	if !present {
		return false
	}
	value, valid := claudeSupplyNativeNonnegativeInt(raw)
	if !valid {
		u.invalid = true
		return false
	}
	*dest = value
	u.seen = true
	return true
}

var (
	ErrClaudeSupplyAntigravityAlreadySent = errors.New("claude supply antigravity request already sent")
	ErrClaudeSupplyAntigravityTransport   = errors.New("claude supply antigravity transport failed")
	ErrClaudeSupplyAntigravityResponse    = errors.New("claude supply antigravity response capture failed")
	ErrClaudeSupplyAntigravityStatus      = errors.New("claude supply antigravity upstream returned a non-success status")
)

type ClaudeSupplyAntigravityResult struct {
	StatusCode   int
	Header       http.Header
	Body         []byte
	contentType  string
	accountID    int64
	model        string
	stream       bool
	LiveUsage    *ClaudeUsage
	PartialUsage *ClaudeUsage
}

// ClaudeSupplyAntigravityAdapter captures one raw upstream response per request.
type ClaudeSupplyAntigravityAdapter struct {
	identityProbe   bool
	reasoning       bool
	upstream        HTTPUpstream
	body            []byte
	sent            atomic.Bool
	mu              sync.Mutex
	result          *ClaudeSupplyAntigravityResult
	liveTextSink    func(string, []byte) error
	liveReadTimeout time.Duration
}

func NewClaudeSupplyAntigravityAdapter(upstream HTTPUpstream, body []byte) *ClaudeSupplyAntigravityAdapter {
	return &ClaudeSupplyAntigravityAdapter{upstream: upstream, body: bytes.Clone(body)}
}

func newIdentityAntigravityAdapter(upstream HTTPUpstream, body []byte) *ClaudeSupplyAntigravityAdapter {
	a := NewClaudeSupplyAntigravityAdapter(upstream, body)
	a.identityProbe = true
	return a
}

func (a *ClaudeSupplyAntigravityAdapter) Result() *ClaudeSupplyAntigravityResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.result == nil {
		return nil
	}
	result := *a.result
	result.Body = bytes.Clone(result.Body)
	result.Header = result.Header.Clone()
	if result.LiveUsage != nil {
		usage := *result.LiveUsage
		result.LiveUsage = &usage
	}
	if result.PartialUsage != nil {
		usage := *result.PartialUsage
		result.PartialUsage = &usage
	}
	return &result
}

func (a *ClaudeSupplyAntigravityAdapter) Prepare(ctx context.Context, account *Account, model string) (ClaudeSupplyAttempt, error) {
	if a == nil || a.upstream == nil || ctx == nil || account == nil || account.ID <= 0 ||
		account.Platform != PlatformAntigravity || account.Type != AccountTypeOAuth || account.ParentAccountID != nil ||
		len(account.GetHeaderOverrides()) != 0 || account.GetCredential("base_url") != "" || account.IsCustomBaseURLEnabled() {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}

	token := account.GetCredential("access_token")
	project := strings.TrimSpace(account.GetCredential("project_id"))
	if !claudeSupplyAntigravityVisibleASCII(token) || !claudeSupplyAntigravityVisibleASCII(project) ||
		!strings.HasPrefix(model, "claude-") || !claudeSupplyAntigravityVisibleASCII(model) {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	now := time.Now()
	expiresAt := account.GetCredentialAsTime("expires_at")
	if expiresAt == nil || !expiresAt.After(now) {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	expiry := *expiresAt
	id, concurrency := account.ID, account.Concurrency

	var proxy string
	if account.ProxyID != nil {
		p := account.Proxy
		if p == nil || p.ID <= 0 || p.ID != *account.ProxyID || p.Status != "active" ||
			p.IsExpired(now) || p.Port < 1 || p.Port > 65535 {
			return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
		}
		rawProxy := p.URL()
		normalized, parsed, err := proxyurl.Parse(rawProxy)
		if err != nil || parsed == nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(rawProxy, "#") {
			return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
		}
		proxy = normalized
	} else if account.Proxy != nil {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}

	base := resolveAntigravityForwardBaseURL(account)
	if base != "https://cloudcode-pa.googleapis.com" && base != "https://daily-cloudcode-pa.googleapis.com" {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	stream, valid := claudeSupplyNativeRequestMode(a.body, model)
	if !valid {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	var transformed []byte
	var err error
	switch {
	case a.reasoning:
		transformed, err = reasoningAntigravityBody(a.body, project, model)
	case a.identityProbe:
		// Retain the general parse check for the existing identity mode.
		var parsed antigravity.ClaudeRequest
		if json.Unmarshal(a.body, &parsed) != nil || len(parsed.Messages) == 0 {
			return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
		}
		var probe struct {
			MaxTokens int `json:"max_tokens"`
			Messages  []struct{ Role, Content string }
		}
		if json.Unmarshal(a.body, &probe) != nil || len(probe.Messages) != 1 || probe.Messages[0].Role != "user" || probe.MaxTokens <= 0 {
			return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
		}
		transformed, err = json.Marshal(map[string]any{"model": model, "project": project, "request": map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]string{"text": probe.Messages[0].Content}}}},
			"generationConfig": map[string]int{"maxOutputTokens": probe.MaxTokens},
		}})
	default:
		var parsed antigravity.ClaudeRequest
		if json.Unmarshal(a.body, &parsed) != nil || len(parsed.Messages) == 0 {
			return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
		}
		transformed, err = antigravity.TransformClaudeToGemini(&parsed, project, model)
	}
	if err != nil {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	var envelope struct {
		Model   string `json:"model"`
		Project string `json:"project"`
	}
	if err := json.Unmarshal(transformed, &envelope); err != nil || envelope.Model != model || envelope.Project != project {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	req, err := antigravity.NewAPIRequestWithURL(WithHTTPUpstreamRedirectsDisabled(ctx), base, "streamGenerateContent", token, transformed)
	if err != nil {
		return ClaudeSupplyAttempt{}, ErrClaudeSupplyUnavailable
	}
	if a.identityProbe {
		req.Header.Set("User-Agent", "Sub2API")
	}
	req.GetBody = nil

	return ClaudeSupplyAttempt{
		Platform:              PlatformAntigravity,
		AccountID:             id,
		ActualModel:           model,
		captureBillingAccount: true,
		Send: func(sendCtx context.Context) error {
			if !a.sent.CompareAndSwap(false, true) {
				return ErrClaudeSupplyAntigravityAlreadySent
			}
			if err := sendCtx.Err(); err != nil {
				return err
			}
			if !expiry.After(time.Now()) {
				return ErrClaudeSupplyUnavailable
			}
			resp, err := a.upstream.Do(req.WithContext(WithHTTPUpstreamRedirectsDisabled(sendCtx)), proxy, id, concurrency)
			if ctxErr := sendCtx.Err(); ctxErr != nil || err != nil {
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				if ctxErr := sendCtx.Err(); ctxErr != nil {
					return ctxErr
				}
				return ErrClaudeSupplyAntigravityTransport
			}
			if resp == nil || resp.Body == nil {
				return ErrClaudeSupplyAntigravityResponse
			}
			if stream && a.liveTextSink != nil {
				return a.captureLiveText(sendCtx, resp, id, model)
			}
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, claudeSupplyNativeResponseLimit+1))
			closeErr := resp.Body.Close()
			if err := sendCtx.Err(); err != nil {
				return err
			}
			if readErr != nil || closeErr != nil {
				return ErrClaudeSupplyAntigravityResponse
			}
			if len(body) > claudeSupplyNativeResponseLimit {
				return ErrClaudeSupplyAntigravityResponse
			}
			success := resp.StatusCode >= 200 && resp.StatusCode < 300
			a.mu.Lock()
			a.result = &ClaudeSupplyAntigravityResult{
				StatusCode: resp.StatusCode, Body: body, Header: resp.Header.Clone(), contentType: resp.Header.Get("Content-Type"),
				accountID: id, model: model, stream: stream,
			}
			a.mu.Unlock()
			if !success {
				return ErrClaudeSupplyAntigravityStatus
			}
			return nil
		},
	}, nil
}

// SetLiveTextSink only affects streaming requests on this request-local adapter.
func (a *ClaudeSupplyAntigravityAdapter) SetLiveTextSink(sink func(string, []byte) error) {
	a.liveTextSink = sink
}

func (a *ClaudeSupplyAntigravityAdapter) captureLiveText(ctx context.Context, resp *http.Response, accountID int64, model string) (captureErr error) {
	body, stop := watchClaudeSupplyLiveBody(ctx, resp.Body, a.liveReadTimeout)
	defer stop()
	if resp.StatusCode != http.StatusOK {
		return ErrClaudeSupplyAntigravityStatus
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "text/event-stream" {
		return ErrClaudeSupplyAntigravityResponse
	}
	s := claudeSupplyAGCollection{model: model, trackPartial: a.reasoning}
	if a.reasoning {
		defer func() {
			if captureErr == nil || !s.modelSeen || s.id == "" || s.partialUsage == nil {
				return
			}
			a.mu.Lock()
			a.result = &ClaudeSupplyAntigravityResult{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), accountID: accountID, model: model, stream: true, PartialUsage: s.partialUsage}
			a.mu.Unlock()
		}()
	}
	emit := func(kind string, fields map[string]any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		fields["type"] = kind
		payload, err := json.Marshal(fields)
		if err != nil {
			return ErrClaudeSupplyAntigravityResponse
		}
		return a.liveTextSink(kind, payload)
	}
	started := false
	emitText := func(delta string) error {
		if !started {
			if !s.modelSeen || s.id == "" || s.observedStart == nil || s.text.Len() == 0 {
				return nil
			}
			usage, _, ok := claudeSupplyAGLiveUsage(s.observedStart)
			if !ok {
				return ErrClaudeSupplyAntigravityResponse
			}
			if err := emit("message_start", map[string]any{"message": map[string]any{
				"type": "message", "role": "assistant", "id": s.id, "model": s.model,
				"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": usage,
			}}); err != nil {
				return err
			}
			if err := emit("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}}); err != nil {
				return err
			}
			started, delta = true, s.text.String()
		}
		if delta == "" {
			return nil
		}
		return emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": delta}})
	}
	err = s.read(ctx, body, func(delta string) error {
		// When the first usable frame is also terminal, validate the rest
		// of the stream and final usage before committing any output.
		if !started {
			if s.finish != "" {
				return nil
			}
			if s.modelSeen && s.id != "" && s.text.Len() != 0 && s.observedStart == nil {
				// Open the SSE channel without emitting unvalidated text or usage.
				if err := emit("ping", map[string]any{}); err != nil {
					return err
				}
				return ErrClaudeSupplyAntigravityResponse
			}
		}
		return emitText(delta)
	})
	if err != nil {
		return err
	}
	closeErr := body.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	if closeErr != nil || !s.modelSeen || s.id == "" || s.observedStart == nil || s.finish == "" || strings.TrimSpace(s.text.String()) == "" {
		return ErrClaudeSupplyAntigravityResponse
	}
	usage, final, ok := claudeSupplyAGLiveUsage(s.usage)
	if !ok {
		return ErrClaudeSupplyAntigravityResponse
	}
	if !started {
		if err := emitText(""); err != nil {
			return err
		}
	}
	stopReason := "end_turn"
	if s.finish == "MAX_TOKENS" {
		stopReason = "max_tokens"
	}
	if err := emit("content_block_stop", map[string]any{"index": 0}); err != nil {
		return err
	}
	if err := emit("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil}, "usage": usage}); err != nil {
		return err
	}
	if err := emit("message_stop", map[string]any{}); err != nil {
		return err
	}
	a.mu.Lock()
	a.result = &ClaudeSupplyAntigravityResult{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), accountID: accountID, model: model, stream: true, LiveUsage: final}
	a.mu.Unlock()
	return nil
}

func claudeSupplyAGLiveUsage(usage *claudeSupplyAGUsage) (map[string]int, *ClaudeUsage, bool) {
	if usage == nil || usage.Prompt == nil || *usage.Prompt < 0 || usage.Candidates == nil || *usage.Candidates < 0 || (usage.Thoughts != nil && *usage.Thoughts != 0) {
		return nil, nil, false
	}
	counts := &ClaudeUsage{InputTokens: *usage.Prompt, OutputTokens: *usage.Candidates}
	if usage.Cached != nil {
		if *usage.Cached < 0 || *usage.Cached > counts.InputTokens {
			return nil, nil, false
		}
		counts.CacheReadInputTokens = *usage.Cached
		counts.InputTokens -= *usage.Cached
	}
	fields := map[string]int{"input_tokens": counts.InputTokens, "output_tokens": counts.OutputTokens}
	if usage.Cached != nil {
		fields["cache_read_input_tokens"] = counts.CacheReadInputTokens
	}
	return fields, counts, true
}

// NonStreamingText projects one completed, explicitly identified AG text response.
// The snapshot belongs to this adapter and is bound to the successful dispatch.
func (a *ClaudeSupplyAntigravityAdapter) NonStreamingText(ctx context.Context, accountID int64, model string) (*antigravity.ClaudeResponse, bool) {
	if a == nil || ctx.Err() != nil {
		return nil, false
	}
	snapshot := a.Result()
	if snapshot == nil || snapshot.stream || snapshot.accountID != accountID || snapshot.model != model || snapshot.StatusCode != http.StatusOK {
		return nil, false
	}
	media, _, err := mime.ParseMediaType(snapshot.contentType)
	if err != nil || media != "text/event-stream" {
		return nil, false
	}
	return collectClaudeSupplyAGText(ctx, snapshot.Body, model)
}

type claudeSupplyAGUsage struct {
	Prompt     *int `json:"promptTokenCount"`
	Candidates *int `json:"candidatesTokenCount"`
	Cached     *int `json:"cachedContentTokenCount"`
	Thoughts   *int `json:"thoughtsTokenCount"`
}

type claudeSupplyAGFrame struct {
	Response   json.RawMessage      `json:"response"`
	Model      *string              `json:"modelVersion"`
	ID         *string              `json:"responseId"`
	Error      json.RawMessage      `json:"error"`
	Feedback   json.RawMessage      `json:"promptFeedback"`
	Usage      *claudeSupplyAGUsage `json:"usageMetadata"`
	Candidates []struct {
		Index   int    `json:"index"`
		Finish  string `json:"finishReason"`
		Content *struct {
			Role  string `json:"role"`
			Parts []struct {
				Text                *string         `json:"text"`
				Thought             bool            `json:"thought"`
				Signature           json.RawMessage `json:"thoughtSignature"`
				Function            json.RawMessage `json:"functionCall"`
				FunctionResult      json.RawMessage `json:"functionResponse"`
				Inline              json.RawMessage `json:"inlineData"`
				File                json.RawMessage `json:"fileData"`
				ExecutableCode      json.RawMessage `json:"executableCode"`
				CodeExecutionResult json.RawMessage `json:"codeExecutionResult"`
			} `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
}

type claudeSupplyAGCollection struct {
	model, id, finish string
	modelSeen         bool
	text              strings.Builder
	usage             *claudeSupplyAGUsage
	observedStart     *claudeSupplyAGUsage
	trackPartial      bool
	partialUsage      *ClaudeUsage
}

func (s *claudeSupplyAGCollection) identify(frame *claudeSupplyAGFrame) bool {
	if frame.Error != nil || frame.Feedback != nil {
		return false
	}
	if frame.Model != nil {
		if *frame.Model != s.model {
			return false
		}
		s.modelSeen = true
	}
	if frame.ID != nil {
		if !claudeSupplyAntigravityVisibleASCII(*frame.ID) || len(*frame.ID) > 200 || (s.id != "" && s.id != *frame.ID) {
			return false
		}
		s.id = *frame.ID
	}
	return true
}

func (s *claudeSupplyAGCollection) appendFrame(data []byte) (accepted bool) {
	var frame claudeSupplyAGFrame
	if jsonv2.Unmarshal(data, &frame) != nil || !s.identify(&frame) {
		return false
	}
	if frame.Response != nil {
		if frame.Candidates != nil || frame.Usage != nil {
			return false
		}
		inner := frame.Response
		frame = claudeSupplyAGFrame{}
		if jsonv2.Unmarshal(inner, &frame) != nil || frame.Response != nil || !s.identify(&frame) {
			return false
		}
	}
	if s.trackPartial && frame.Usage != nil && s.modelSeen && s.id != "" {
		defer func() {
			if accepted {
				if _, counts, ok := claudeSupplyAGLiveUsage(frame.Usage); ok {
					// Each frame is a cumulative snapshot, not a token increment.
					s.partialUsage = counts
				}
			}
		}()
	}
	if s.finish != "" {
		if len(frame.Candidates) != 0 || s.usage != nil || frame.Usage == nil {
			return false
		}
		s.usage = frame.Usage
		return true
	}
	if s.observedStart == nil && frame.Usage != nil && frame.Usage.Prompt != nil && frame.Usage.Candidates != nil {
		s.observedStart = frame.Usage
	}
	if len(frame.Candidates) == 0 {
		return frame.Usage != nil // Early counts never become final usage.
	}
	if len(frame.Candidates) != 1 || frame.Candidates[0].Index != 0 {
		return false
	}
	candidate := frame.Candidates[0]
	if candidate.Content != nil {
		if role := candidate.Content.Role; role != "" && role != "model" {
			return false
		}
		for _, part := range candidate.Content.Parts {
			if part.Text == nil || part.Thought || part.Signature != nil || part.Function != nil || part.FunctionResult != nil ||
				part.Inline != nil || part.File != nil || part.ExecutableCode != nil || part.CodeExecutionResult != nil {
				return false
			}
			s.text.WriteString(*part.Text)
		}
	}
	switch candidate.Finish {
	case "":
		return candidate.Content != nil && len(candidate.Content.Parts) != 0
	case "STOP", "MAX_TOKENS":
		s.finish, s.usage = candidate.Finish, frame.Usage
		return true
	default:
		return false
	}
}

func collectClaudeSupplyAGText(ctx context.Context, body []byte, model string) (*antigravity.ClaudeResponse, bool) {
	s := claudeSupplyAGCollection{model: model}
	if err := s.read(ctx, bytes.NewReader(body), nil); err != nil {
		return nil, false
	}
	return s.complete()
}

// read accepts only complete AG data frames. afterFrame runs before reading the
// next frame, letting a selected live request flush only validated text.
func (s *claudeSupplyAGCollection) read(ctx context.Context, body io.Reader, afterFrame func(string) error) error {
	r := bufio.NewReader(io.LimitReader(body, claudeSupplyNativeResponseLimit+1))
	var data string
	var pending, done bool
	total := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := r.ReadString('\n')
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err == io.EOF && line == "" {
			break
		}
		total += len(line)
		if err != nil || total > claudeSupplyNativeResponseLimit {
			return ErrClaudeSupplyAntigravityResponse
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if !pending {
				continue
			}
			if data == "[DONE]" && !done && s.finish != "" {
				done = true
			} else {
				previous := s.text.Len()
				if done || !s.appendFrame([]byte(data)) {
					return ErrClaudeSupplyAntigravityResponse
				}
				if afterFrame != nil {
					if err := afterFrame(s.text.String()[previous:]); err != nil {
						return err
					}
				}
			}
			pending = false
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		value, ok := strings.CutPrefix(line, "data:")
		if !ok || pending {
			return ErrClaudeSupplyAntigravityResponse
		}
		data, pending = strings.TrimSpace(value), true
	}
	if pending {
		return ErrClaudeSupplyAntigravityResponse
	}
	return ctx.Err()
}

func (s *claudeSupplyAGCollection) complete() (*antigravity.ClaudeResponse, bool) {
	text, usage := s.text.String(), s.usage
	if !s.modelSeen || s.id == "" || s.finish == "" || strings.TrimSpace(text) == "" ||
		usage == nil || usage.Prompt == nil || *usage.Prompt < 0 || usage.Candidates == nil || *usage.Candidates < 0 || (usage.Thoughts != nil && *usage.Thoughts != 0) {
		return nil, false
	}
	cached := 0
	if usage.Cached != nil {
		cached = *usage.Cached
		if cached < 0 || cached > *usage.Prompt {
			return nil, false
		}
	}
	merged := antigravity.GeminiResponse{
		Candidates: []antigravity.GeminiCandidate{{FinishReason: s.finish, Content: &antigravity.GeminiContent{
			Role: "model", Parts: []antigravity.GeminiPart{{Text: text}},
		}}},
		UsageMetadata: &antigravity.GeminiUsageMetadata{PromptTokenCount: *usage.Prompt, CandidatesTokenCount: *usage.Candidates, CachedContentTokenCount: cached},
	}
	// The bare processor preserves text bytes; the legacy Transform wrapper rewrites identity.
	return antigravity.NewNonStreamingProcessor().Process(&merged, s.id, s.model), true
}

func claudeSupplyAntigravityVisibleASCII(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '!' || value[i] > '~' {
			return false
		}
	}
	return true
}
