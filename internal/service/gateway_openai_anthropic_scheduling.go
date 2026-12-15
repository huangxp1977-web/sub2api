package service

import (
	"context"
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

const openAIAnthropicMessagesGroupKey ctxkey.Key = "ctx_openai_anthropic_messages_group"

// WithOpenAIAnthropicMessagesScheduling scopes the opt-in to one authenticated group.
func WithOpenAIAnthropicMessagesScheduling(ctx context.Context, groupID int64) context.Context {
	return context.WithValue(ctx, openAIAnthropicMessagesGroupKey, groupID)
}

func openAIAnthropicMessagesPublicModel(ctx context.Context, fallback string) string {
	if id, _ := ctx.Value(openAIAnthropicMessagesGroupKey).(int64); id > 0 {
		if public, ok := RequestedPublicModelFromContext(ctx); ok {
			return public
		}
	}
	return fallback
}

type OpenAIAnthropicMessagesTarget struct {
	billing, upstream string
}

type openAIAnthropicMessagesTargetKey struct{}

// ResolveOpenAIAnthropicMessagesTarget resolves account mappings before provider
// normalization and rejects unconfigured Claude aliases. The approval and the
// outgoing request must use the same resolved target.
func (a *Account) ResolveOpenAIAnthropicMessagesTarget(model string) (OpenAIAnthropicMessagesTarget, bool) {
	if !a.IsOpenAIAnthropicMessagesEnabled() || !a.IsModelSupported(model) {
		return OpenAIAnthropicMessagesTarget{}, false
	}
	billing, _ := a.ResolveMappedModel(model)
	upstream := normalizeOpenAIModelForUpstream(a, billing)
	if !isOpenAICodexGPTModel(upstream) {
		return OpenAIAnthropicMessagesTarget{}, false
	}
	return OpenAIAnthropicMessagesTarget{billing: billing, upstream: upstream}, true
}

func (t OpenAIAnthropicMessagesTarget) WithContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, openAIAnthropicMessagesTargetKey{}, t)
}

func resolveAnthropicMessagesForwardModels(ctx context.Context, account *Account, normalizedModel, defaultMappedModel string) (billing, upstream string) {
	if target, ok := ctx.Value(openAIAnthropicMessagesTargetKey{}).(OpenAIAnthropicMessagesTarget); ok {
		return target.billing, target.upstream
	}
	billing = resolveOpenAIForwardModel(account, normalizedModel, defaultMappedModel)
	return billing, normalizeOpenAIModelForUpstream(account, billing)
}

func (s *GatewayService) openAIAnthropicMessagesTargetForChannel(ctx context.Context, account *Account, groupID int64, requestedModel string) (OpenAIAnthropicMessagesTarget, bool) {
	mapping, _ := s.ResolveChannelMappingAndRestrict(ctx, &groupID, requestedModel)
	if mapping.Mapped {
		requestedModel = mapping.MappedModel
	}
	return account.ResolveOpenAIAnthropicMessagesTarget(requestedModel)
}

func (s *GatewayService) ApproveOpenAIAnthropicMessagesTarget(ctx context.Context, account *Account, groupID int64, wireModel string) (OpenAIAnthropicMessagesTarget, bool) {
	target, ok := account.ResolveOpenAIAnthropicMessagesTarget(wireModel)
	if !ok || (s.needsUpstreamChannelRestrictionCheck(ctx, &groupID) && s.channelService.IsModelRestricted(ctx, groupID, target.upstream)) {
		return OpenAIAnthropicMessagesTarget{}, false
	}
	return target, true
}

func openAIAnthropicMessagesAllowed(ctx context.Context, groupID *int64, platform string, forced bool) bool {
	if forced || platform != PlatformAnthropic || groupID == nil || *groupID <= 0 {
		return false
	}
	if platform, _ := ctx.Value(ctxkey.ForcePlatform).(string); platform != "" {
		return false
	}
	allowedGroupID, _ := ctx.Value(openAIAnthropicMessagesGroupKey).(int64)
	return allowedGroupID == *groupID
}

func scopeOpenAIAnthropicMessagesGroup(ctx context.Context, groupID *int64, platform string, forced bool) context.Context {
	if id, _ := ctx.Value(openAIAnthropicMessagesGroupKey).(int64); id > 0 && !openAIAnthropicMessagesAllowed(ctx, groupID, platform, forced) {
		return WithOpenAIAnthropicMessagesScheduling(ctx, 0)
	}
	return ctx
}

func (s *GatewayService) isOpenAIAnthropicMessagesCandidate(ctx context.Context, groupID *int64, platform string, forced bool, account *Account) bool {
	if !account.IsOpenAIAnthropicMessagesEnabled() || !openAIAnthropicMessagesAllowed(ctx, groupID, platform, forced) || !s.isAccountInGroup(account, groupID) {
		return false
	}
	if paused, _ := shouldAutoPauseOpenAIAccountByQuota(ctx, account); paused {
		return false
	}
	return parentHealthyForShadow(account, func(id int64) *Account {
		parent, err := s.accountRepo.GetByID(ctx, id)
		if err != nil {
			return nil
		}
		return parent
	})
}

func (s *GatewayService) appendOpenAIAnthropicMessagesAccounts(ctx context.Context, accounts []Account, groupID *int64, platform string, forced bool) []Account {
	if !openAIAnthropicMessagesAllowed(ctx, groupID, platform, forced) {
		return accounts
	}
	openAI, err := s.accountRepo.ListSchedulableByGroupIDAndPlatform(ctx, *groupID, PlatformOpenAI)
	if err != nil {
		// A failure to read optional OpenAI supply must not block native supply.
		slog.WarnContext(ctx, "openai_anthropic_messages_accounts_unavailable", "group_id", *groupID, "error", err)
		return accounts
	}
	for i := range openAI {
		if s.isOpenAIAnthropicMessagesCandidate(ctx, groupID, platform, forced, &openAI[i]) {
			accounts = append(accounts, openAI[i])
		}
	}
	return accounts
}

// RecheckOpenAIAnthropicMessagesAccount uses persistent state even when the
// normal selector returned a cached or sticky candidate.
func (s *GatewayService) RecheckOpenAIAnthropicMessagesAccount(ctx context.Context, groupID int64, accountID int64) (*Account, error) {
	if !openAIAnthropicMessagesAllowed(ctx, &groupID, PlatformAnthropic, false) || s.groupRepo == nil {
		return nil, ErrNoAvailableAccounts
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if !s.isOpenAIAnthropicMessagesCandidate(ctx, &groupID, PlatformAnthropic, false, account) || !account.IsSchedulable() {
		return nil, ErrNoAvailableAccounts
	}
	group, err := s.groupRepo.GetByIDLite(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if group == nil || group.Platform != PlatformAnthropic || (group.RequireOAuthOnly && account.Type != AccountTypeOAuth) ||
		(group.RequirePrivacySet && !account.IsPrivacySet()) {
		return nil, ErrNoAvailableAccounts
	}
	return account, nil
}
