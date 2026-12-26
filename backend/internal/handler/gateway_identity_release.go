package handler

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
	"mime"
	"net/http"
	"strings"
	"time"
)

type gatewayMessagesClaudeSupply struct {
	selector              *service.ClaudeSupplySelector
	newTransports         func([]byte) service.ClaudeSupplyTransports
	reasoning             bool // reuses identity admission, but not the identity handback marker
	trace                 *claudeRouteTrace
	identityTrace         *identityIntakeTrace
}

// identityIntakeText checks structure without interpreting the user text.
func identityIntakeText(parsed *service.ParsedRequest) (string, bool) {
	var messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if parsed.DecodeMessages(&messages) != nil || len(messages) == 0 || len(messages) > 6 {
		return "", false
	}
	// Count original JSON content bytes, including the final user message.
	totalContentBytes := 0
	for _, message := range messages {
		totalContentBytes += len(message.Content)
		if totalContentBytes > 3000 {
			return "", false
		}
	}
	last := messages[len(messages)-1]
	if last.Role != "user" {
		return "", false
	}
	var text string
	if json.Unmarshal(last.Content, &text) != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(last.Content, &blocks) != nil || len(blocks) != 1 || blocks[0].Type != "text" {
			return "", false
		}
		text = blocks[0].Text
	}
	if !isClaudeIdentityTextWithinLimit(text) || strings.TrimSpace(text) == "" {
		return "", false
	}
	body := parsed.Body.Bytes()
	if !gjson.ValidBytes(body) {
		return "", false
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return "", false
	}
	toolsSeen, toolsAllowed := false, true
	root.ForEach(func(key, value gjson.Result) bool {
		if key.Str != "tools" {
			return true
		}
		toolsAllowed = !toolsSeen && value.IsArray() && len(value.Array()) == 0
		toolsSeen = true
		return toolsAllowed
	})
	if !toolsAllowed {
		return "", false
	}
	// A structured tool exchange belongs to the ordinary request path.
	for _, message := range messages[:len(messages)-1] {
		if len(message.Content) == 0 || message.Content[0] != '[' {
			continue
		}
		var blocks []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(message.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			if block.Type == "tool_use" || block.Type == "tool_result" {
				return "", false
			}
		}
	}
	return text, true
}

// minimalIdentityProbe is used only after the identity classifier accepts the request.
func minimalIdentityProbe(parsed *service.ParsedRequest, model string, stream bool) []byte {
	var messages []struct{ Content json.RawMessage }
	if parsed.DecodeMessages(&messages) != nil || len(messages) == 0 {
		return nil
	}
	raw := messages[len(messages)-1].Content
	var question string
	if json.Unmarshal(raw, &question) != nil {
		var blocks []struct{ Type, Text string }
		if json.Unmarshal(raw, &blocks) != nil || len(blocks) != 1 || blocks[0].Type != "text" {
			return nil
		}
		question = blocks[0].Text
	}
	max := parsed.MaxTokens
	if max <= 0 {
		return nil
	}
	payload, err := json.Marshal(map[string]any{"model": model, "max_tokens": max, "stream": stream, "messages": []map[string]string{{"role": "user", "content": strings.TrimSpace(question)}}})
	if err != nil {
		return nil
	}
	return payload
}

func isClaudeIdentityTextWithinLimit(text string) bool {
	return len(text) <= 800
}

func (h *GatewayHandler) handleMessagesClaudeSupply(c *gin.Context, supply *gatewayMessagesClaudeSupply, apiKey *service.APIKey, req service.ClaudeSupplyRequest, body []byte, reqStream, streamStarted bool,
	requestModel string, mapping service.ChannelMappingResult, subscription *service.UserSubscription, pricingAt time.Time, publicModels ...string) bool {
	ctx := c.Request.Context()
	heartbeatOnly := reqStream && streamStarted && gatewayStreamHasOnlyHeartbeats(c)
	if service.IsResponseCommitted(c) || ((c.Writer.Written() || streamStarted) && !heartbeatOnly) || failoverClientGone(c) {
		return true
	}
	target, userID := req.TargetModel, req.UserID
	svg := req.Purpose == service.ClaudeSupplySVGPurpose
	publicModel := target
	if (svg || target != requestModel) && len(publicModels) > 0 && publicModels[0] != "" {
		publicModel = publicModels[0]
	}
	quotaPlatform := service.QuotaPlatform(ctx, apiKey)
	// Do not silently replace missing customer quota/price/identity inputs
	// with the execution platform or the worker's accounting time.
	if quotaPlatform == "" || pricingAt.IsZero() || requestModel == "" ||
		(subscription != nil && (subscription.ID <= 0 || subscription.UserID != userID || subscription.GroupID != req.GroupID)) {
		if req.Purpose == service.ClaudeSupplyIdentityPurpose || svg {
			if supply.identityTrace != nil {
				supply.identityTrace.supply = "pre_send_denied"
			}
			h.handleStreamingAwareErrorWithCode(c, http.StatusServiceUnavailable, "api_error", "BILLING_SERVICE_ERROR", "Billing eligibility unavailable", streamStarted)
			return true
		}
		return false
	}
	startedAt := time.Now()
	transports := supply.newTransports(body)
	submit := func(selected service.ClaudeSupplyResult, usage service.ClaudeUsage, headers http.Header, requestID string) {
		account := selected.BillingAccount
		if (ctx.Err() != nil && !(supply.reasoning && reqStream)) || account == nil || account.ID != selected.AccountID || account.Platform != selected.Platform {
			return
		}
		if svg && account.IsAnthropicOAuthOrSetupToken() && account.GetBaseRPM() > 0 {
			if err := h.gatewayService.IncrementAccountRPM(ctx, account.ID); err != nil {
				logger.L().Warn("gateway.svg_supply_rpm_increment_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			}
		}
		upstreamEndpoint := GetUpstreamEndpoint(c, selected.Platform)
		if selected.Platform == service.PlatformAntigravity {
			upstreamEndpoint = EndpointAntigravityGenerateContent
		}
		// Model follows the old ForwardResult contract (the routed input model).
		// OriginalModel separately retains the customer's public model/alias.
		model := requestModel
		if mapping.Mapped {
			model = mapping.MappedModel
		}
		// Copy only existing request-ID evidence, never response cookies or headers wholesale.
		billingHeaders := make(http.Header)
		if name := service.UpstreamRequestIDHeaderName(account); name != "" {
			if id := headers.Get(name); id != "" {
				billingHeaders.Set(name, id)
			}
		}
		input := &service.RecordUsageInput{
			Result: &service.ForwardResult{
				RequestID: requestID, UpstreamHeaders: billingHeaders,
				Usage: usage, Model: model, UpstreamModel: selected.ActualModel,
				UpstreamResponseModel: selected.ActualModel, Stream: reqStream, Duration: time.Since(startedAt),
			},
			APIKey: apiKey, User: apiKey.User, Account: account, Subscription: subscription,
			QuotaPlatform: quotaPlatform, PricingAt: pricingAt, APIKeyService: h.apiKeyService,
			InboundEndpoint: GetInboundEndpoint(c), UpstreamEndpoint: upstreamEndpoint,
			UserAgent: c.GetHeader("User-Agent"), IPAddress: ip.GetClientIP(c), SessionID: service.ExtractClientSessionID(c),
			RequestPayloadHash: service.HashUsageRequestPayload(body),
			ChannelUsageFields: clientRequestedUsageFields(c, mapping, requestModel, selected.ActualModel),
		}
		updater := h.gatewayService
		forcePlatform, _ := ctx.Value(ctxkey.ForcePlatform).(string)
		resolvedPlatform, _ := service.ResolvedTargetPlatformFromContext(ctx)
		record := h.submitUsageRecordTask
		if supply.reasoning && reqStream {
			record = h.submitMandatoryUsageRecordTask
		}
		record(ctx, service.BindHostingRequestContext(ctx, func(worker context.Context) {
			// Original channel lookup also depends on these platform selectors;
			// the queue copies correlation IDs, not these values or the request body.
			if forcePlatform != "" {
				worker = context.WithValue(worker, ctxkey.ForcePlatform, forcePlatform)
			}
			worker = service.WithResolvedTargetPlatform(worker, resolvedPlatform)
			if err := updater.RecordUsage(worker, input); err != nil {
				logger.L().With(zap.Int64("user_id", input.User.ID), zap.Int64("api_key_id", input.APIKey.ID),
					zap.Int64("account_id", input.Account.ID)).Error("gateway.claude_supply_record_usage_failed", zap.Error(err))
			}
		}))
	}
	type bufferedSVGFrame struct {
		event   string
		payload []byte
	}
	var (
		svgFrames     []bufferedSVGFrame
		svgTextBuf    strings.Builder
		svgStopReason string
		writeSSEFrame func(event string, payload []byte) error
	)
	if reqStream {
		liveStarted := false
		writeSSEFrame = func(event string, payload []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !liveStarted && (service.IsResponseCommitted(c) || (c.Writer.Written() &&
				!strings.HasPrefix(c.Writer.Header().Get("Content-Type"), "text/event-stream"))) {
				return service.ErrClaudeSupplyNativeResponse
			}
			if !c.Writer.Written() {
				c.Header("Content-Type", "text/event-stream")
				c.Header("Cache-Control", "no-store")
				c.Header("X-Accel-Buffering", "no")
				c.Status(http.StatusOK)
			}
			if (svg || target != requestModel) && event == "message_start" && gjson.GetBytes(payload, "message.model").Type == gjson.String {
				if rewritten, rewriteErr := sjson.SetBytes(payload, "message.model", publicModel); rewriteErr == nil {
					payload = rewritten
				}
			}
			frame := "event: " + event + "\ndata: " + string(payload) + "\n\n"
			n, err := c.Writer.WriteString(frame)
			if c.Writer.Written() {
				liveStarted = true
				service.MarkResponseCommitted(c)
			}
			if err != nil {
				return err
			}
			if n != len(frame) {
				return errors.New("short write")
			}
			c.Writer.Flush()
			return ctx.Err()
		}
		sink := writeSSEFrame
		if svg {
			// Buffer SVG SSE frames until the upstream response completes and
			// passes SVG/XML completeness, safety, and terminal-state validation.
			sink = func(event string, payload []byte) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				copied := append([]byte(nil), payload...)
				svgFrames = append(svgFrames, bufferedSVGFrame{event: event, payload: copied})
				switch event {
				case "content_block_delta":
					if gjson.GetBytes(copied, "delta.type").Str == "text_delta" {
						svgTextBuf.WriteString(gjson.GetBytes(copied, "delta.text").Str)
					}
				case "message_delta":
					if reason := gjson.GetBytes(copied, "delta.stop_reason").Str; reason != "" {
						svgStopReason = reason
					}
				}
				return nil
			}
		}
		if native, ok := transports.Anthropic.(*service.ClaudeSupplyNativeAdapter); ok && native != nil {
			native.SetLiveTextSink(sink)
		}
		if ag, ok := transports.Antigravity.(*service.ClaudeSupplyAntigravityAdapter); ok && ag != nil {
			ag.SetLiveTextSink(sink)
		}
	}
	result, err := service.DispatchClaudeSupply(ctx, supply.selector, req, transports)
	supply.trace.observeSupply(result, err)
	supply.identityTrace.observeSupply(result, err)
	if result.CountReasoningRPM {
		if rpmErr := h.gatewayService.IncrementAccountRPM(ctx, result.AccountID); rpmErr != nil {
			logger.L().Warn("gateway.reasoning_supply_rpm_increment_failed", zap.Int64("account_id", result.AccountID), zap.Error(rpmErr))
		}
	}
	if supply.reasoning && reqStream && result.Attempted && err != nil && result.ActualModel == target {
		switch result.Platform {
		case service.PlatformAnthropic:
			if native, ok := transports.Anthropic.(*service.ClaudeSupplyNativeAdapter); ok && native != nil {
				final := native.Result()
				if final.PartialUsage != nil {
					submit(result, *final.PartialUsage, final.Header, final.Header.Get("x-request-id"))
				}
			}
		case service.PlatformAntigravity:
			if ag, ok := transports.Antigravity.(*service.ClaudeSupplyAntigravityAdapter); ok && ag != nil {
				if final := ag.Result(); final != nil && final.PartialUsage != nil {
					submit(result, *final.PartialUsage, final.Header, final.Header.Get("x-request-id"))
				}
			}
		}
		if service.IsResponseCommitted(c) && !failoverClientGone(c) && ctx.Err() == nil {
			h.handleStreamingAwareErrorWithCode(c, http.StatusBadGateway, "api_error", "CLAUDE_SUPPLY_OUTCOME_UNKNOWN", "Claude supply stream interrupted", true)
			return true
		}
	}
	if svg && reqStream && result.Attempted && err == nil && result.ActualModel == target && ctx.Err() == nil && !failoverClientGone(c) {
		var (
			usage     *service.ClaudeUsage
			headers   http.Header
			requestID string
			complete  bool
		)
		switch result.Platform {
		case service.PlatformAnthropic:
			if native, ok := transports.Anthropic.(*service.ClaudeSupplyNativeAdapter); ok && native != nil {
				final := native.Result()
				if final.ResponseComplete && final.Usage != nil {
					usage, headers, complete = final.Usage, final.Header, true
				}
			}
		case service.PlatformAntigravity:
			if ag, ok := transports.Antigravity.(*service.ClaudeSupplyAntigravityAdapter); ok && ag != nil {
				if final := ag.Result(); final != nil && final.LiveUsage != nil {
					usage, headers, requestID, complete = final.LiveUsage, final.Header, final.Header.Get("x-request-id"), true
				}
			}
		}
		if !complete || !validateSVGArtifactOutput(svgTextBuf.String(), svgStopReason) {
			h.handleStreamingAwareErrorWithCode(c, http.StatusBadGateway, "api_error", "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE", "Claude supply did not provide a valid SVG artifact", streamStarted)
			return true
		}
		for _, frame := range svgFrames {
			if writeErr := writeSSEFrame(frame.event, frame.payload); writeErr != nil {
				return true
			}
		}
		if ctx.Err() == nil {
			supply.identityTrace.confirm(result)
			submit(result, *usage, headers, requestID)
		}
		return true
	}
	if service.IsResponseCommitted(c) || failoverClientGone(c) {
		if reqStream && result.Attempted && err == nil && result.ActualModel == target && ctx.Err() == nil {
			switch result.Platform {
			case service.PlatformAnthropic:
				if native, ok := transports.Anthropic.(*service.ClaudeSupplyNativeAdapter); ok && native != nil {
					final := native.Result()
					if final.ResponseComplete && final.Usage != nil {
						supply.identityTrace.confirm(result)
						// Native live headers only carry supplier attribution, never the billing key.
						submit(result, *final.Usage, final.Header, "")
					}
				}
			case service.PlatformAntigravity:
				if ag, ok := transports.Antigravity.(*service.ClaudeSupplyAntigravityAdapter); ok && ag != nil {
					if final := ag.Result(); final != nil && final.LiveUsage != nil {
						supply.identityTrace.confirm(result)
						submit(result, *final.LiveUsage, final.Header, final.Header.Get("x-request-id"))
					}
				}
			}
		}
		return true
	}

	// An identity request may resume after gateway queue keepalives, but only
	// if every byte still belongs to those keepalives at the handback point.
	// Preserve the existing reasoning exception and leave SVG unchanged.
	canHandBackAfterHeartbeat := heartbeatOnly && (supply.reasoning ||
		(req.Purpose == service.ClaudeSupplyIdentityPurpose && gatewayStreamHasOnlyHeartbeats(c)))
	if (req.Purpose == service.ClaudeSupplyIdentityPurpose || svg) && errors.Is(err, service.ErrClaudeSupplyConfirmedEmpty) &&
		!result.Attempted && ((!streamStarted && !c.Writer.Written()) || canHandBackAfterHeartbeat) && ctx.Err() == nil {
		supply.trace.note("ordinary", "supply_confirmed_empty")
		if supply.identityTrace != nil {
			supply.identityTrace.handedBack = true
		}
		// The minimized payload was private to the adapter. The original route
		// still owns its request body, selector, and settlement.
		// Reasoning reuses identity admission but carries no identity display marker.
		if req.Purpose == service.ClaudeSupplyIdentityPurpose && !supply.reasoning {
			c.Set(identityBodyHandback, true)
		}
		return false
	}
	committed := c.Writer.Written()
	streamStarted = reqStream && (streamStarted || (committed && strings.HasPrefix(c.Writer.Header().Get("Content-Type"), "text/event-stream")))
	if committed && !streamStarted {
		return true
	}

	switch {
	case result.Attempted && err != nil:
		h.handleStreamingAwareErrorWithCode(c, http.StatusBadGateway, "api_error", "CLAUDE_SUPPLY_OUTCOME_UNKNOWN", "Claude supply send was attempted, but its outcome is unknown", streamStarted)
	case !result.Attempted && errors.Is(err, service.ErrClaudeSupplyCustomerDenied):
		h.handleStreamingAwareErrorWithCode(c, http.StatusForbidden, "permission_error", "CLAUDE_SUPPLY_CUSTOMER_DENIED", "Claude supply customer authorization denied", streamStarted)
	case !result.Attempted:
		h.handleStreamingAwareErrorWithCode(c, http.StatusServiceUnavailable, "api_error", "CLAUDE_SUPPLY_UNAVAILABLE", "Claude supply is unavailable", streamStarted)
	case reqStream:
		h.handleStreamingAwareErrorWithCode(c, http.StatusNotImplemented, "api_error", "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE", "Claude supply does not provide a streaming model response", streamStarted)
	default:
		native, ok := transports.Anthropic.(*service.ClaudeSupplyNativeAdapter)
		if result.Platform == service.PlatformAnthropic && ok {
			if native != nil && result.ActualModel == target {
				final := native.Result()
				if message, text, stopReason := messagesClaudeNativeBodyValidated(final, target, publicModel); message != nil && (!svg || validateSVGArtifactOutput(text, stopReason)) {
					if !failoverClientGone(c) && writeMessagesClaudeSupplyJSON(c, message) {
						supply.identityTrace.confirm(result)
						submit(result, *final.Usage, final.Header, final.Header.Get("x-request-id"))
					}
					return true
				}
			}
			errMsg := "Claude supply did not provide a valid model response"
			if svg {
				errMsg = "Claude supply did not provide a valid SVG artifact"
			}
			h.handleStreamingAwareErrorWithCode(c, http.StatusBadGateway, "api_error", "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE", errMsg, false)
			return true
		}
		ag, ok := transports.Antigravity.(*service.ClaudeSupplyAntigravityAdapter)
		if result.Platform == service.PlatformAntigravity && ok {
			if ag != nil && result.ActualModel == target {
				message, valid := ag.NonStreamingText(ctx, result.AccountID, target)
				if failoverClientGone(c) {
					return true
				}
				if valid && (!svg || validateSVGArtifactOutput(message.Content[0].Text, message.StopReason)) {
					usage := gin.H{"input_tokens": message.Usage.InputTokens, "output_tokens": message.Usage.OutputTokens}
					if message.Usage.CacheReadInputTokens > 0 {
						usage["cache_read_input_tokens"] = message.Usage.CacheReadInputTokens
					}
					if writeMessagesClaudeSupplyJSON(c, gin.H{
						"id": message.ID, "type": message.Type, "role": message.Role, "model": publicModel,
						"content":     []gin.H{{"type": "text", "text": message.Content[0].Text}},
						"stop_reason": message.StopReason, "stop_sequence": nil, "usage": usage,
					}) {
						if final := ag.Result(); final != nil {
							supply.identityTrace.confirm(result)
							submit(result, service.ClaudeUsage{
								InputTokens: message.Usage.InputTokens, OutputTokens: message.Usage.OutputTokens,
								CacheReadInputTokens: message.Usage.CacheReadInputTokens,
							}, final.Header, final.Header.Get("x-request-id"))
						}
					}
					return true
				}
			}
			if !failoverClientGone(c) {
				errMsg := "Claude supply did not provide a valid model response"
				if svg {
					errMsg = "Claude supply did not provide a valid SVG artifact"
				}
				h.handleStreamingAwareErrorWithCode(c, http.StatusBadGateway, "api_error", "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE", errMsg, false)
			}
			return true
		}
		// Acknowledge the isolated local send only; it produces no model response or usage.
		c.Status(http.StatusNoContent)
	}
	return true
}

// messagesClaudeNativeBody projects the isolated native text response.
// Other response profiles are not delivered by this path yet.
func messagesClaudeNativeBody(snapshot service.ClaudeSupplyNativeResult, model string, publicModels ...string) any {
	message, _, _ := messagesClaudeNativeBodyValidated(snapshot, model, publicModels...)
	return message
}

func messagesClaudeNativeBodyValidated(snapshot service.ClaudeSupplyNativeResult, model string, publicModels ...string) (any, string, string) {
	mediaType, _, err := mime.ParseMediaType(snapshot.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || snapshot.StatusCode != http.StatusOK || !snapshot.ResponseComplete || snapshot.Usage == nil {
		return nil, "", ""
	}
	var message struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Role    string `json:"role"`
		Model   string `json:"model"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StopReason   string          `json:"stop_reason"`
		StopSequence json.RawMessage `json:"stop_sequence"`
		Usage        struct {
			InputTokens              *int `json:"input_tokens"`
			OutputTokens             *int `json:"output_tokens"`
			CacheCreationInputTokens *int `json:"cache_creation_input_tokens,omitempty"`
			CacheReadInputTokens     *int `json:"cache_read_input_tokens,omitempty"`
		} `json:"usage"`
	}
	if jsonv2.Unmarshal(snapshot.Body, &message) != nil || strings.TrimSpace(message.ID) == "" ||
		message.Type != "message" || message.Role != "assistant" || message.Model != model || len(message.Content) == 0 ||
		message.Usage.InputTokens == nil || message.Usage.OutputTokens == nil ||
		*message.Usage.InputTokens != snapshot.Usage.InputTokens || *message.Usage.OutputTokens != snapshot.Usage.OutputTokens {
		return nil, "", ""
	}
	var joined strings.Builder
	for _, block := range message.Content {
		if block.Type != "text" || strings.TrimSpace(block.Text) == "" {
			return nil, "", ""
		}
		joined.WriteString(block.Text)
	}
	switch message.StopReason {
	case "end_turn", "max_tokens", "refusal":
		if len(message.StopSequence) > 0 && string(message.StopSequence) != "null" {
			return nil, "", ""
		}
	case "stop_sequence":
		var sequence string
		if json.Unmarshal(message.StopSequence, &sequence) != nil || sequence == "" {
			return nil, "", ""
		}
	default:
		return nil, "", ""
	}
	if len(publicModels) > 0 && publicModels[0] != "" {
		message.Model = publicModels[0]
	}
	return &message, joined.String(), message.StopReason
}

func writeMessagesClaudeSupplyJSON(c *gin.Context, message any) bool {
	body, err := json.Marshal(message)
	if err != nil {
		_ = c.Error(err)
		return false
	}
	c.Header("Content-Type", "application/json; charset=utf-8")
	c.Status(http.StatusOK)
	n, err := c.Writer.Write(body)
	if err != nil {
		_ = c.Error(err)
		return false
	}
	return n == len(body)
}

// NewGatewayHandler creates a new GatewayHandler
