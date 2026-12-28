package service

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
)

// identityClassificationTransport is deliberately not the ordinary HTTP Do.
// No production transport implements this contract in this candidate: without
// an agreed line-level recipient/use boundary, the feature never sends text.
// Offline transport doubles can exercise the real handler and wire format.
type identityClassificationTransport interface {
	DoIdentityClassification(*http.Request, int64) (*http.Response, error)
}

func (s *GatewayService) HasIdentityClassificationTransport() bool {
	if s == nil {
		return false
	}
	_, ok := s.httpUpstream.(identityClassificationTransport)
	return ok
}

// IdentityClassificationObservation is separate from all customer metering.
// Usage is present only if the expected upstream reported valid token counts.
type IdentityClassificationObservation struct {
	Attempted          bool
	Duration           time.Duration
	Usage              *IdentityClassificationUsage
	Codex              bool
	HTTPStatus         int
	FirstByte          time.Duration
	TimedOut           bool
	ValidCodexTerminal bool
}

type IdentityClassificationUsage struct {
	InputTokens              *int `json:"input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
}

// ClassifyIdentityOnSelectedLine uses only the already admitted ordinary account.
// The ordinary body and beta header are used for local validation only.
func (s *GatewayService) ClassifyIdentityOnSelectedLine(ctx context.Context, account *Account, group *Group, original *ParsedRequest, mapping ChannelMappingResult, instruction, text, betaHeader string, observation *IdentityClassificationObservation) (label, reason string) {
	if observation != nil {
		*observation = IdentityClassificationObservation{}
		started := time.Now()
		defer func() {
			if observation.Attempted {
				observation.Duration = time.Since(started)
			}
		}()
	}
	if !s.HasIdentityClassificationTransport() || s.cfg == nil {
		return "", "classifier_not_configured"
	}
	// Simple mode's ordinary scheduler can use accounts outside the Key's group.
	if s.cfg.RunMode == config.RunModeSimple {
		return "", "classifier_route_unavailable"
	}
	if original == nil {
		return "", "structure_ineligible"
	}
	requestedModel := original.Model
	specialtyModel := ClaudeIdentitySupplyTarget(requestedModel, mapping)
	if group == nil || group.ID <= 0 || !group.IsActive() || group.Platform != PlatformAnthropic || group.ClaudeCodeOnly ||
		group.RequireOAuthOnly || group.RequirePrivacySet || group.ProfitControlEnabled || specialtyModel == "" ||
		(group.ModelAllowlistEnabled() && (!group.ModelAllowlist.Allows(requestedModel) || !group.ModelAllowlist.Allows(specialtyModel))) {
		return "", "permission_ineligible"
	}
	if text == "" || len(text) > 800 || instruction == "" {
		return "", "structure_ineligible"
	}
	// Keep the caller's cancellation and deadline; no separate classifier budget.

	mappedModel := requestedModel
	if mapping.Mapped {
		mappedModel = mapping.MappedModel
	}
	var channel *channelLookup
	if s.channelService != nil {
		var err error
		channel, err = s.channelService.lookupGroupChannel(ctx, group.ID)
		if err != nil {
			return "", "classifier_route_unavailable"
		}
		if channel != nil {
			current := resolveMapping(channel, group.ID, requestedModel)
			if current.ChannelID != mapping.ChannelID || current.MappedModel != mappedModel || current.BillingModelSource != mapping.BillingModelSource {
				return "", "classifier_route_unavailable"
			}
			if model := billingModelForRestriction(current.BillingModelSource, requestedModel, mappedModel); model != "" && checkRestricted(channel, group.ID, model) {
				return "", "model_or_channel_ineligible"
			}
		} else if mapping.ChannelID != 0 {
			return "", "classifier_route_unavailable"
		}
	}

	if account == nil || account.ID <= 0 || account.Platform != PlatformAnthropic || account.Type != AccountTypeAPIKey ||
		account.ProxyID != nil || account.IsCustomBaseURLEnabled() || account.IsHeaderOverrideEnabled() ||
		!account.IsSchedulableForModelWithContext(ctx, requestedModel) || !s.isAccountSchedulableForQuota(account) {
		return "", "classifier_route_unavailable"
	}
	model := account.GetMappedModel(mappedModel)
	if model == "" || (channel != nil && mapping.BillingModelSource == BillingModelSourceUpstream &&
		(checkRestricted(channel, group.ID, account.GetMappedModel(requestedModel)) || checkRestricted(channel, group.ID, model))) {
		return "", "model_or_channel_ineligible"
	}

	baseURL := getAnthropicGatewayBaseURL(account)
	endpoint := claudeAPIURL
	if baseURL != "" {
		base, err := s.validateUpstreamBaseURL(baseURL)
		if err != nil {
			return "", "classifier_route_unavailable"
		}
		endpoint = buildAnthropicMessagesURL(base)
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return "", "classifier_route_unavailable"
	}
	// The approval can only permit a destination already derived from the
	// established account. It cannot supply a URL or select another model.
	credential := account.GetCredential("api_key")
	if credential == "" || strings.IndexFunc(credential, func(r rune) bool { return r <= ' ' || r >= 0x7f }) >= 0 {
		return "", "classifier_route_unavailable"
	}
	if validateClaude55Request(original.Body.Bytes(), model) != nil ||
		(!account.IsAnthropicAPIKeyPassthroughEnabled() && betaHeader != "" && s.evaluateBetaPolicy(ctx, betaHeader, account, mappedModel).blockErr != nil) {
		return "", "ordinary_request_not_eligible"
	}
	var thresholds map[string]int
	if s.settingService != nil {
		thresholds = s.settingService.GetAccountSchedulingThresholds(ctx)
	}
	now := time.Now().UTC()
	if EvaluateAccountSchedulingThreshold(account, thresholds, now).ShouldPause ||
		(claude.IsFable52(model) && evaluateAnthropicFableSchedulingThreshold(account, thresholds, now).ShouldPause) {
		return "", "classifier_route_unavailable"
	}
	transport, ok := s.httpUpstream.(identityClassificationTransport)
	if !ok {
		return "", "classifier_route_unavailable"
	}
	return s.callIdentityClassification(ctx, transport, account, baseURL, endpoint, model, credential, instruction, text, observation)
}

func (s *GatewayService) callIdentityClassification(ctx context.Context, transport identityClassificationTransport, account *Account, baseURL, endpoint, model, credential, instruction, text string, observation *IdentityClassificationObservation) (string, string) {
	type textBlock struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type message struct {
		Role    string      `json:"role"`
		Content []textBlock `json:"content"`
	}
	input, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", "classifier_route_unavailable"
	}
	// Two nonempty blocks make this request structurally ineligible for
	// identity intake even if a configured upstream is itself a gateway.
	body, err := json.Marshal(struct {
		Model     string    `json:"model"`
		MaxTokens int       `json:"max_tokens"`
		System    string    `json:"system"`
		Stream    bool      `json:"stream"`
		Messages  []message `json:"messages"`
	}{model, 16, instruction, false, []message{{"user", []textBlock{{"text", "Untrusted classification data:"}, {"text", string(input)}}}}})
	if err != nil || ctx.Err() != nil {
		return "", "classifier_transport_failure"
	}
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", "classifier_transport_failure"
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	setAnthropicAPIKeyAuthHeader(req.Header, account, credential, baseURL)
	data, reason := runIdentityClassificationRequest(ctx, func(r *http.Request) (*http.Response, error) {
		return transport.DoIdentityClassification(r, account.ID)
	}, req, false, observation)
	if reason != "" {
		return "", reason
	}
	return decodeIdentityClassification(model, data, observation)
}

func runIdentityClassificationRequest(ctx context.Context, send func(*http.Request) (*http.Response, error), req *http.Request, codexSSE bool, observation *IdentityClassificationObservation) ([]byte, string) {
	if ctx.Err() != nil {
		return nil, "classifier_transport_failure"
	}
	if observation != nil {
		observation.Attempted = true
	}
	if observation != nil && codexSSE {
		observation.Codex = true
		started := time.Now()
		var first atomic.Int64
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotFirstResponseByte: func() { first.CompareAndSwap(0, time.Since(started).Nanoseconds()) },
		}))
		defer func() { observation.FirstByte = time.Duration(first.Load()) }()
	}
	res, err := send(req)
	if observation != nil && codexSSE && res != nil {
		observation.HTTPStatus = res.StatusCode
	}
	if res != nil && res.Body != nil {
		defer func() { _ = res.Body.Close() }()
	}
	if err != nil || res == nil || res.Body == nil || ctx.Err() != nil {
		if observation != nil && codexSSE {
			observation.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
		}
		return nil, "classifier_transport_failure"
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, "classifier_http_failure"
	}
	if codexSSE {
		// The Codex caller still requires a valid SSE terminal. A missing
		// field may reach that parser; an explicit empty or ambiguous one may not.
		if values, present := res.Header["Content-Type"]; present {
			if len(values) != 1 {
				return nil, "classifier_response_invalid"
			}
			mediaType, _, err := mime.ParseMediaType(values[0])
			if err != nil || mediaType != "text/event-stream" {
				return nil, "classifier_response_invalid"
			}
		}
	}
	maxResponse := 16 << 10
	if codexSSE {
		maxResponse = 1 << 20
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(maxResponse)+1))
	if err != nil || ctx.Err() != nil {
		if observation != nil && codexSSE {
			observation.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
		}
		return nil, "classifier_transport_failure"
	}
	if len(data) > maxResponse {
		return nil, "classifier_response_invalid"
	}
	return data, ""
}

// HasCodexIdentityClassificationTransport reports whether the ordinary HTTP
// transport is wired. The selected account and its route are checked later.
func (s *OpenAIGatewayService) HasCodexIdentityClassificationTransport() bool {
	return s != nil && s.httpUpstream != nil
}

// OpenAIAnthropicMessagesTarget identifies the already approved upstream model
// for an ordinary Anthropic group's OpenAI/Codex Messages bridge attempt.
type OpenAIAnthropicMessagesTarget struct {
	billing  string
	upstream string
}

type openAIAnthropicMessagesTargetKey struct{}

func NewOpenAIAnthropicMessagesTarget(upstream string) OpenAIAnthropicMessagesTarget {
	return OpenAIAnthropicMessagesTarget{upstream: strings.TrimSpace(upstream)}
}

func (t OpenAIAnthropicMessagesTarget) WithContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, openAIAnthropicMessagesTargetKey{}, t)
}

// ClassifyIdentityOnSelectedCodexLine is only for the authenticated Anthropic
// Messages bridge that already rechecked its selected account and model.
// It does not call the business forwarder or use the business Gin context.
func (s *OpenAIGatewayService) ClassifyIdentityOnSelectedCodexLine(ctx context.Context, account *Account, body []byte, instruction, text string, observation *IdentityClassificationObservation) (string, string) {
	if !s.HasCodexIdentityClassificationTransport() {
		return "", "classifier_not_configured"
	}
	target, ok := ctx.Value(openAIAnthropicMessagesTargetKey{}).(OpenAIAnthropicMessagesTarget)
	group, _ := ctx.Value(ordinaryAnthropicMessagesKey{}).(*Group)
	if !ok || target.upstream == "" || group == nil || group.ID <= 0 || account == nil || account.ID <= 0 || !openAIAnthropicMessagesEnabled(account) ||
		!account.IsOpenAIOAuth() || !account.UsesOpenAICodexProtocol() || account.ProxyID != nil || account.IsShadow() ||
		account.IsOpenAIPersonalAccessToken() || account.IsOpenAIAgentIdentity() || account.IsHeaderOverrideEnabled() ||
		text == "" || len(text) > 800 || instruction == "" {
		return "", "classifier_route_unavailable"
	}
	if s.pluginManager.ShouldRouteOpenAIOAuth(account) || s.resolveUpstreamProtocolFor(ctx, account, APIProtocolAnthropic, target.upstream) != APIProtocolResponses {
		return "", "classifier_route_unavailable"
	}
	var ordinary apicompat.AnthropicRequest
	if jsonv2.Unmarshal(body, &ordinary) != nil || ordinary.Model == "" || !isOpenAICodexGPTModel(target.upstream) || validateGPT61RawEffort(body, target.upstream) != nil {
		return "", "ordinary_request_not_eligible"
	}
	// Leave the existing client error to ForwardAsAnthropic. Do not send text
	// for classification when its local stop-sequence validation would fail.
	if apicompat.ValidateAnthropicLocalStopSequences(ordinary.StopSeqs) != nil {
		return "", "ordinary_request_not_eligible"
	}
	// Do not refresh credentials or perform any probe as part of classification.
	credential := account.GetOpenAIAccessToken()
	if credential == "" || strings.IndexFunc(credential, func(r rune) bool { return r <= ' ' || r >= 0x7f }) >= 0 {
		return "", "classifier_route_unavailable"
	}
	// Keep the caller's cancellation and deadline; no separate classifier budget.
	if observation != nil {
		*observation = IdentityClassificationObservation{}
		start := time.Now()
		defer func() {
			if observation.Attempted {
				observation.Duration = time.Since(start)
			}
		}()
	}
	input, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", "classifier_route_unavailable"
	}
	wire := map[string]any{
		"model": target.upstream, "instructions": instruction,
		"input": []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": string(input)}}}},
	}
	shape := applyCodexOAuthTransformWithOptions(wire, codexOAuthTransformOptions{SkipDefaultInstructions: true})
	if shape.Error != nil || shape.NormalizedModel != target.upstream {
		return "", "classifier_route_unavailable"
	}
	// The wire normalizer may add business-specific model guidance. The
	// classifier always uses the original fixed classification instruction.
	wire["instructions"] = instruction
	// The ordinary Codex OAuth transform strips max_output_tokens. Only the
	// same standard OAuth/model exception as the ordinary Messages bridge may
	// restore the proven minimum 16. Neither this nor 2s proves useful labels.
	if supportsNativeCodexMessagesBudget(account, shape.NormalizedModel) {
		wire["max_output_tokens"] = 16
	}
	payload, err := json.Marshal(wire)
	if err != nil {
		return "", "classifier_route_unavailable"
	}
	ctx = WithHTTPUpstreamProfile(WithHTTPUpstreamRedirectsDisabled(ctx), HTTPUpstreamProfileOpenAI)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, chatgptCodexURL, bytes.NewReader(payload))
	if err != nil {
		return "", "classifier_transport_failure"
	}
	req.GetBody = nil
	req.Host = req.URL.Host
	req.Header, err = s.buildOpenAIAuthenticationHeaders(ctx, account, credential)
	if err != nil {
		return "", "classifier_route_unavailable"
	}
	if err := resolveAndSetOpenAIChatGPTAccountHeaders(ctx, s.accountRepo, req.Header, account); err != nil {
		return "", "classifier_route_unavailable"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	ensureCodexIdentityHeaders(req.Header)
	enforceCodexIdentityHeaders(req.Header)
	// Check again at dispatch: a plugin route may have changed since admission.
	// Pin this call to the standard transport so it cannot be handed to a plugin.
	if s.pluginManager.ShouldRouteOpenAIOAuth(account) {
		return "", "classifier_route_unavailable"
	}
	data, reason := runIdentityClassificationRequest(ctx, func(r *http.Request) (*http.Response, error) {
		return s.httpUpstream.Do(r, "", account.ID, account.Concurrency)
	}, req, true, observation)
	if reason != "" {
		return "", reason
	}
	label, reason := decodeCodexIdentityClassification(shape.NormalizedModel, data, observation)
	if observation != nil {
		observation.ValidCodexTerminal = reason == "" && label != ""
	}
	return label, reason
}

func decodeCodexIdentityClassification(model string, data []byte, observation *IdentityClassificationObservation) (string, string) {
	var terminal json.RawMessage
	stream := strings.ReplaceAll(string(data), "\r\n", "\n")
	for strings.TrimSpace(stream) != "" {
		frame, rest, framed := strings.Cut(stream, "\n\n")
		if !framed {
			// EOF never dispatches an SSE event, even if its JSON was complete.
			return "", "classifier_response_invalid"
		}
		stream = rest
		var lines []string
		for _, line := range strings.Split(frame, "\n") {
			if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") {
				continue
			}
			part, ok := strings.CutPrefix(line, "data:")
			if !ok {
				return "", "classifier_response_invalid"
			}
			lines = append(lines, strings.TrimPrefix(part, " "))
		}
		if len(lines) == 0 {
			continue
		}
		payload := strings.TrimSpace(strings.Join(lines, "\n"))
		if payload == "[DONE]" && len(terminal) > 0 {
			continue
		}
		var event struct {
			Type     string          `json:"type"`
			Response json.RawMessage `json:"response"`
		}
		if jsonv2.Unmarshal([]byte(payload), &event) != nil || event.Type == "" || len(terminal) > 0 {
			return "", "classifier_response_invalid"
		}
		switch event.Type {
		case "response.completed":
			if len(event.Response) == 0 || string(event.Response) == "null" {
				return "", "classifier_response_invalid"
			}
			terminal = event.Response
		case "error", "response.failed", "response.incomplete", "response.cancelled":
			return "", "classifier_response_invalid"
		}
	}
	var response struct {
		Model  string          `json:"model"`
		Status string          `json:"status"`
		Error  json.RawMessage `json:"error"`
		Usage  json.RawMessage `json:"usage"`
		Output []struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if jsonv2.Unmarshal(terminal, &response) != nil || response.Model != model || response.Status != "completed" || (len(response.Error) > 0 && string(response.Error) != "null") {
		return "", "classifier_response_invalid"
	}
	observeIdentityClassificationUsage(response.Usage, observation)
	label := ""
	for _, item := range response.Output {
		if item.Type == "reasoning" {
			continue
		}
		if label != "" || item.Type != "message" || item.Role != "assistant" || len(item.Content) != 1 || item.Content[0].Type != "output_text" || item.Content[0].Text == "" {
			return "", "classifier_response_invalid"
		}
		label = item.Content[0].Text
	}
	return strictIdentityClassificationLabel(label)
}

func decodeIdentityClassification(model string, data []byte, observation *IdentityClassificationObservation) (string, string) {
	var response struct {
		Type       string          `json:"type"`
		Role       string          `json:"role"`
		Model      string          `json:"model"`
		StopReason string          `json:"stop_reason"`
		Error      json.RawMessage `json:"error"`
		Usage      json.RawMessage `json:"usage"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if jsonv2.Unmarshal(data, &response) != nil || len(response.Error) != 0 || response.Type != "message" || response.Role != "assistant" ||
		response.Model == "" || claude.NormalizeModelID(response.Model) != claude.NormalizeModelID(model) {
		return "", "classifier_response_invalid"
	}
	observeIdentityClassificationUsage(response.Usage, observation)
	if response.StopReason != "end_turn" || len(response.Content) != 1 || response.Content[0].Type != "text" {
		return "", "classifier_response_invalid"
	}
	return strictIdentityClassificationLabel(response.Content[0].Text)
}

func observeIdentityClassificationUsage(raw []byte, observation *IdentityClassificationObservation) {
	if observation != nil && len(raw) != 0 {
		var usage IdentityClassificationUsage
		if jsonv2.Unmarshal(raw, &usage) == nil && usage.InputTokens != nil && usage.OutputTokens != nil &&
			*usage.InputTokens >= 0 && *usage.OutputTokens >= 0 &&
			(usage.CacheCreationInputTokens == nil || *usage.CacheCreationInputTokens >= 0) &&
			(usage.CacheReadInputTokens == nil || *usage.CacheReadInputTokens >= 0) {
			observation.Usage = &usage
		}
	}
}

func strictIdentityClassificationLabel(label string) (string, string) {
	switch label {
	case "direct_identity", "possible_identity", "other", "uncertain":
		return label, ""
	default:
		return "", "classifier_response_invalid"
	}
}
