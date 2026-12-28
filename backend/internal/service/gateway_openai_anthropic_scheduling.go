package service

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/tidwall/gjson"
)

// This opt-in is scoped to the registered Messages handler and the original
// ordinary Anthropic group. It never enables OpenAI in a fallback group.
type ordinaryAnthropicMessagesKey struct{}
type ordinaryAnthropicMessagesPublicModelKey struct{}

// WithOrdinaryAnthropicMessagesPublicModel carries the requested alias for the
// response; account selection, the actual provider model, and pricing stay separate.
func WithOrdinaryAnthropicMessagesPublicModel(ctx context.Context, model string) context.Context {
	return context.WithValue(ctx, ordinaryAnthropicMessagesPublicModelKey{}, model)
}

func ordinaryAnthropicMessagesPublicModel(ctx context.Context, fallback string) string {
	if model, _ := ctx.Value(ordinaryAnthropicMessagesPublicModelKey{}).(string); model != "" {
		return model
	}
	return fallback
}

func WithOrdinaryAnthropicMessages(ctx context.Context, group *Group, requestedModel string) context.Context {
	if group == nil || group.ID <= 0 || group.Platform != PlatformAnthropic || !group.IsActive() || strings.TrimSpace(requestedModel) == "" {
		return ctx
	}
	return context.WithValue(ctx, ordinaryAnthropicMessagesKey{}, group)
}

func ordinaryAnthropicOpenAIGroup(ctx context.Context, groupID int64) *Group {
	if forced, _ := ctx.Value(ctxkey.ForcePlatform).(string); forced != "" {
		return nil
	}
	group, _ := ctx.Value(ordinaryAnthropicMessagesKey{}).(*Group)
	if group == nil || group.ID != groupID || GenericCompositePoolActive(ctx) {
		return nil
	}
	return group
}

func ordinaryAnthropicOpenAISelectionGroup(ctx context.Context) *Group {
	group, _ := ctx.Value(ctxkey.Group).(*Group)
	if group == nil || group.Platform != PlatformAnthropic {
		return nil
	}
	return ordinaryAnthropicOpenAIGroup(ctx, group.ID)
}

func ordinaryAnthropicOpenAIAccount(group *Group, account *Account) bool {
	if group == nil || !openAIAnthropicMessagesEnabled(account) || !account.IsSchedulable() ||
		(group.RequireOAuthOnly && account.Type != AccountTypeOAuth) ||
		(group.RequirePrivacySet && !account.IsPrivacySet()) ||
		account.GetCredential("api_protocol") == APIProtocolAnthropic || !account.matchesSchedulingGroup(&group.ID) {
		return false
	}
	return true
}

// ordinaryAnthropicOpenAIModel requires an exact account mapping to GPT, even
// for Claude-named aliases. Neither a wildcard nor the account's default
// support for unmapped names authorizes this bridge.
func ordinaryAnthropicOpenAIModel(account *Account, model string) bool {
	model = strings.TrimSpace(model)
	if model == "" || !account.IsModelSupported(model) {
		return false
	}
	mapped, exact := account.GetModelMapping()[model]
	if !exact || !isOpenAICodexGPTModel(mapped) {
		return false
	}
	// Match the actual Messages bridge mapping order: normalize the inbound
	// name, then apply the account mapping and the provider's normalization.
	forwardModel := resolveOpenAIForwardModel(account, NormalizeOpenAICompatRequestedModel(model), "")
	return normalizeOpenAIModelForUpstream(account, forwardModel) == normalizeOpenAIModelForUpstream(account, mapped)
}

// ResolveOrdinaryAnthropicOpenAIUpstreamModel returns the normalized OpenAI
// outbound model for an authorized ordinary-Anthropic bridge account, or ""
// when the account does not explicitly map the requested model to Codex GPT.
func ResolveOrdinaryAnthropicOpenAIUpstreamModel(account *Account, outboundRequestModel string) string {
	outboundRequestModel = strings.TrimSpace(outboundRequestModel)
	if account == nil || outboundRequestModel == "" || !ordinaryAnthropicOpenAIModel(account, outboundRequestModel) {
		return ""
	}
	forwardModel := resolveOpenAIForwardModel(account, NormalizeOpenAICompatRequestedModel(outboundRequestModel), "")
	return normalizeOpenAIModelForUpstream(account, forwardModel)
}

func (s *GatewayService) ordinaryAnthropicMessagesChannelModel(ctx context.Context, groupID int64, model string) string {
	if s.channelService != nil {
		if mapping := s.channelService.ResolveChannelMapping(ctx, groupID, model); mapping.Mapped {
			return mapping.MappedModel
		}
	}
	return model
}

func (s *GatewayService) appendOrdinaryAnthropicOpenAIAccounts(ctx context.Context, accounts []Account, groupID *int64, platform string, forced bool) []Account {
	if forced || groupID == nil || platform != PlatformAnthropic || s.accountRepo == nil {
		return accounts
	}
	group := ordinaryAnthropicOpenAIGroup(ctx, *groupID)
	if group == nil {
		return accounts
	}
	bridgeAccounts, err := s.accountRepo.ListSchedulableByGroupIDAndPlatform(ctx, *groupID, PlatformOpenAI)
	if err != nil || len(bridgeAccounts) == 0 {
		return accounts // do not break native scheduling if the OpenAI lookup fails
	}
	accounts = slices.Clone(accounts)
	for _, account := range bridgeAccounts {
		if ordinaryAnthropicOpenAIAccount(group, &account) {
			accounts = append(accounts, account)
		}
	}
	return accounts
}

// ValidateOrdinaryAnthropicMessagesFields rejects fields with no top-level
// representation in the bridge. Native Anthropic requests keep their usual
// handling; raw inner payloads and dynamic tool schemas are not altered here.
// context_management is accepted because Claude Code CLI sends it by default on
// initial requests and ForwardAsAnthropic safely ignores it when unmarshaling
// into apicompat.AnthropicRequest.
func ValidateOrdinaryAnthropicMessagesFields(body []byte) error {
	var fieldErr error
	gjson.ParseBytes(body).ForEach(func(key, _ gjson.Result) bool {
		switch key.String() {
		case "model", "max_tokens", "system", "messages", "tools", "stream", "temperature", "top_p", "stop_sequences", "thinking", "tool_choice", "metadata", "output_config", "cache_control", "context_management":
			return true
		default:
			fieldErr = fmt.Errorf("unsupported Messages field %q on this OpenAI bridge", truncateString(key.String(), 96))
			return false
		}
	})
	return fieldErr
}

// RecheckOrdinaryAnthropicOpenAI rereads account state instead of treating a
// previous scheduler/cache result as permission to send an upstream request.
func (s *GatewayService) RecheckOrdinaryAnthropicOpenAI(ctx context.Context, groupID, accountID int64, publicModel, outboundRequestModel string) (*Account, bool) {
	group := ordinaryAnthropicOpenAIGroup(ctx, groupID)
	if group == nil || s.accountRepo == nil {
		return nil, false
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil || !ordinaryAnthropicOpenAIAccount(group, account) || strings.TrimSpace(publicModel) == "" ||
		s.ordinaryAnthropicMessagesChannelModel(ctx, groupID, publicModel) != outboundRequestModel ||
		!ordinaryAnthropicOpenAIModel(account, outboundRequestModel) ||
		!account.IsSchedulableForModelWithContext(ctx, outboundRequestModel) || !s.isAccountSchedulableForQuota(account) ||
		s.checkChannelPricingRestriction(ctx, &groupID, publicModel) ||
		s.isStickyAccountUpstreamRestricted(ctx, &groupID, account, publicModel) {
		return nil, false
	}
	return account, true
}
