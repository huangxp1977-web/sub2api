package service

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

const ClaudeSupplyIdentityPurpose = "identity-model-query"
const ClaudeSupplySVGPurpose = "svg-output"

// SVG snapshot reads recheck ordinary authorization without projecting cash data.
// This scope is only set inside a request-local SVG selector.
type svgSupplyAuthReadKey struct{}

func IsSVGSupplyAuthRead(ctx context.Context) bool {
	v, _ := ctx.Value(svgSupplyAuthReadKey{}).(bool)
	return v
}

// ClaudeIdentitySupplyTarget does not use wildcard or cross-platform mappings to admit aliases.
func ClaudeIdentitySupplyTarget(requested string, mapping ChannelMappingResult) string {
	if strings.HasPrefix(requested, "claude-") {
		if !mapping.Mapped || mapping.MappedModel == requested {
			return requested
		}
		return ""
	}
	if requested != "" && mapping.Mapped && mapping.ExactAnthropicAlias &&
		strings.HasPrefix(mapping.MappedModel, "claude-") && !strings.ContainsAny(mapping.MappedModel, "*?") {
		return mapping.MappedModel
	}
	return ""
}

// NewAutomaticIdentitySupply uses ordinary eligibility only, not customer purpose grants.
// The selector requires an account admitted to the unified anti-fool supply pool and exact target.
func (s *GatewayService) NewAutomaticIdentitySupply(keys *APIKeyService, subscriptions *SubscriptionService, billing *BillingCacheService, ingressKey *APIKey, clientIP string, original *UserSubscription, originalBody []byte, requestedModel string) (*ClaudeSupplySelector, func([]byte) ClaudeSupplyTransports) {
	return s.newAutomaticClaudeSupply(keys, subscriptions, billing, ingressKey, clientIP, original, originalBody, ClaudeSupplyIdentityPurpose, requestedModel, false)
}

// NewReasoningSupply uses existing identity admissions, not identity payloads.
func (s *GatewayService) NewReasoningSupply(keys *APIKeyService, subscriptions *SubscriptionService, billing *BillingCacheService, ingressKey *APIKey, clientIP string, original *UserSubscription, reasoningBody []byte, requestedModel string) (*ClaudeSupplySelector, func([]byte) ClaudeSupplyTransports) {
	// The reused policy does not support Simple mode or managed subscriptions.
	// Decline before classification so ordinary admission and billing stay in charge.
	if s == nil || ingressKey == nil || (s.cfg != nil && s.cfg.RunMode == config.RunModeSimple) ||
		(billing != nil && billing.cfg != nil && billing.cfg.RunMode == config.RunModeSimple) {
		return nil, nil
	}
	if original != nil {
		scopes, err := fulfillment.ScopesForUser(ingressKey.UserID)
		if err != nil {
			return nil, nil
		}
		for _, scope := range scopes {
			if scope.SubscriptionID == original.ID {
				return nil, nil
			}
		}
	}
	return s.newAutomaticClaudeSupply(keys, subscriptions, billing, ingressKey, clientIP, original, reasoningBody, ClaudeSupplyIdentityPurpose, requestedModel, true)
}

// NewSVGSupply reuses ordinary eligibility and the existing upstream account admission.
func (s *GatewayService) NewSVGSupply(keys *APIKeyService, subscriptions *SubscriptionService, billing *BillingCacheService, ingressKey *APIKey, clientIP string, original *UserSubscription, svgBody []byte, requestedModel string) (*ClaudeSupplySelector, func([]byte) ClaudeSupplyTransports) {
	return s.newAutomaticClaudeSupply(keys, subscriptions, billing, ingressKey, clientIP, original, svgBody, ClaudeSupplySVGPurpose, requestedModel, false)
}

func (s *GatewayService) newAutomaticClaudeSupply(keys *APIKeyService, subscriptions *SubscriptionService, billing *BillingCacheService, ingressKey *APIKey, clientIP string, original *UserSubscription, originalBody []byte, purpose, requestedModel string, reasoning bool) (*ClaudeSupplySelector, func([]byte) ClaudeSupplyTransports) {
	if s == nil || s.accountRepo == nil || s.groupRepo == nil || s.concurrencyService == nil || s.settingService == nil || s.httpUpstream == nil || keys == nil || billing == nil || ingressKey == nil || ingressKey.Key == "" {
		return nil, nil
	}
	policy := func(ctx context.Context, req ClaudeSupplyRequest, _ *APIKey, _ *User, _ *Group) error {
		// Bypass positive auth caches. The repository also hydrates AllowedGroups.
		key, err := keys.apiKeyRepo.GetByKeyForAuth(ctx, ingressKey.Key)
		if err != nil || key == nil || key.ID != req.APIKeyID || key.UserID != req.UserID || key.GroupID == nil || *key.GroupID != req.GroupID ||
			key.User == nil || key.User.ID != req.UserID || key.Group == nil || key.Group.ID != req.GroupID ||
			!key.IsActive() || key.IsExpired() || key.IsQuotaExhausted() || !key.User.IsActive() || !key.Group.IsActive() ||
			key.Group.Platform != PlatformAnthropic || req.Purpose != purpose || (reasoning && requestedModel != req.TargetModel) ||
			(key.Group.ModelAllowlistEnabled() && !key.Group.ModelAllowlist.Allows(req.TargetModel)) {
			return ErrClaudeSupplyCustomerDenied
		}
		group, err := s.groupRepo.GetByIDLite(ctx, req.GroupID)
		if err != nil || group == nil || group.ID != req.GroupID || !group.IsActive() || group.Platform != PlatformAnthropic ||
			(group.ModelAllowlistEnabled() && !group.ModelAllowlist.Allows(req.TargetModel)) ||
			group.IsSubscriptionType() != key.Group.IsSubscriptionType() ||
			group.ClaudeCodeOnly || group.RequireOAuthOnly || group.RequirePrivacySet || group.ProfitControlEnabled {
			return ErrClaudeSupplyCustomerDenied
		}
		if purpose == ClaudeSupplyIdentityPurpose && requestedModel != req.TargetModel &&
			((key.Group.ModelAllowlistEnabled() && !key.Group.ModelAllowlist.Allows(requestedModel)) ||
				(group.ModelAllowlistEnabled() && !group.ModelAllowlist.Allows(requestedModel))) {
			return ErrClaudeSupplyCustomerDenied
		}
		if purpose == ClaudeSupplySVGPurpose && (group.SubscriptionType != ingressKey.Group.SubscriptionType ||
			(group.ModelAllowlistEnabled() && !group.ModelAllowlist.Allows(requestedModel)) ||
			!key.User.CanBindGroup(group.ID, group.IsExclusive) && !group.IsSubscriptionType()) {
			return ErrClaudeSupplyCustomerDenied
		}
		key.Group = group
		if len(key.IPWhitelist) != 0 || len(key.IPBlacklist) != 0 {
			keys.compileAPIKeyIPRules(key)
			if allowed, _ := ip.CheckIPRestrictionWithCompiledRules(clientIP, key.CompiledIPWhitelist, key.CompiledIPBlacklist); !allowed {
				return ErrClaudeSupplyCustomerDenied
			}
		}
		model := req.TargetModel
		if requestedModel != "" {
			model = requestedModel
		}
		if !s.freshClaudeSupplyChannelAllows(ctx, req.GroupID, model, req.TargetModel, purpose == ClaudeSupplySVGPurpose) {
			return ErrClaudeSupplyCustomerDenied
		}
		if ctx.Err() != nil {
			return ErrClaudeSupplyCustomerDenied
		}
		if original != nil {
			scopes, scopeErr := fulfillment.ScopesForUser(req.UserID)
			if scopeErr != nil {
				return ErrClaudeSupplyCustomerDenied
			}
			for _, scope := range scopes {
				if scope.SubscriptionID == original.ID {
					return ErrClaudeSupplyCustomerDenied
				}
			}
		}
		var current *UserSubscription
		if key.Group.IsSubscriptionType() {
			if original == nil || subscriptions == nil || s.userSubRepo == nil {
				return ErrClaudeSupplyCustomerDenied
			}
			current, err = s.userSubRepo.GetActiveByUserIDAndGroupID(ctx, req.UserID, req.GroupID)
			if err != nil || current == nil || current.ID != original.ID || current.UserID != req.UserID || current.GroupID != req.GroupID {
				return ErrClaudeSupplyCustomerDenied
			}
			if maintain, err := subscriptions.ValidateAndCheckLimits(current, key.Group); maintain || err != nil {
				return ErrClaudeSupplyCustomerDenied
			}
			// A send needs remaining quota, even though the shared validator permits equality.
			if (key.Group.HasDailyLimit() && current.DailyUsageUSD >= *key.Group.DailyLimitUSD) ||
				(key.Group.HasWeeklyLimit() && current.WeeklyUsageUSD >= *key.Group.WeeklyLimitUSD) ||
				(key.Group.HasMonthlyLimit() && current.MonthlyUsageUSD >= *key.Group.MonthlyLimitUSD) {
				return ErrClaudeSupplyCustomerDenied
			}
		} else if original != nil || !key.User.CanBindGroup(key.Group.ID, key.Group.IsExclusive) {
			return ErrClaudeSupplyCustomerDenied
		}
		// Ingress already consumed the RPM admission token. Rechecking must not increment it.
		return billing.checkFreshIdentityQuota(ctx, key, current)
	}
	var input struct {
		Thinking *antigravity.ThinkingConfig
		System   json.RawMessage `json:"system"`
	}
	if json.Unmarshal(originalBody, &input) != nil {
		return nil, nil
	}
	selector := NewClaudeSupplySelector(s.accountRepo, keys, s.concurrencyService, s.settingService, policy, nil)
	selector.hostingKey, selector.hostingSubscription, selector.hostingGateway = ingressKey, original, s
	selector.reasoning = reasoning
	selector.reasoningNativeOnly = reasoning && input.System != nil
	selector.identityThinkingLevel = geminiThinkingLevelFromClaudeThinking(input.Thinking)
	selector.identityThinkingEnabled = input.Thinking != nil && (input.Thinking.Type == "enabled" || input.Thinking.Type == "adaptive")
	var liveReadTimeout time.Duration
	if s.cfg != nil && s.cfg.Gateway.StreamDataIntervalTimeout > 0 {
		liveReadTimeout = time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	return selector, func(body []byte) ClaudeSupplyTransports {
		ag := NewClaudeSupplyAntigravityAdapter(s.httpUpstream, body)
		ag.identityProbe = purpose == ClaudeSupplyIdentityPurpose && !reasoning
		ag.reasoning = reasoning
		native := NewClaudeSupplyNativeAdapter(s.httpUpstream, body, ag.identityProbe || reasoning, s.validateUpstreamBaseURL)
		native.reasoning = reasoning
		ag.liveReadTimeout, native.liveReadTimeout = liveReadTimeout, liveReadTimeout
		return ClaudeSupplyTransports{Antigravity: ag, Anthropic: native}
	}
}

func (s *GatewayService) freshIdentityChannelAllows(ctx context.Context, groupID int64, model string) bool {
	return s.freshClaudeSupplyChannelAllows(ctx, groupID, model, model, false)
}

func (s *GatewayService) freshClaudeSupplyChannelAllows(ctx context.Context, groupID int64, model, target string, svg bool) bool {
	if s.channelService == nil {
		return model == target
	}
	channels, err := s.channelService.repo.ListAll(ctx)
	if err != nil {
		return false
	}
	cache := populateChannelCache(channels, map[int64]string{groupID: PlatformAnthropic})
	channel := cache.channelByGroupID[groupID]
	if channel == nil || !channel.IsActive() {
		return model == target
	}
	lookup := &channelLookup{cache: cache, channel: channel, platform: PlatformAnthropic}
	mapping := resolveMapping(lookup, groupID, model)
	if !svg && model != target {
		if ClaudeIdentitySupplyTarget(model, mapping) != target {
			return false
		}
		if mapping.BillingModelSource == BillingModelSourceRequested && checkRestricted(lookup, groupID, model) {
			return false
		}
	}
	if mapping.Mapped && mapping.MappedModel != target || !mapping.Mapped && model != target {
		return false
	}
	billingModel := target
	if svg {
		if restrictedModel := billingModelForRestriction(mapping.BillingModelSource, model, target); restrictedModel != "" {
			billingModel = restrictedModel
		}
	}
	return !checkRestricted(lookup, groupID, billingModel)
}

func (s *BillingCacheService) checkFreshIdentityQuota(ctx context.Context, key *APIKey, sub *UserSubscription) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if sub == nil {
		if key.Group.SubscriptionType != "" && key.Group.SubscriptionType != SubscriptionTypeStandard {
			return ErrClaudeSupplyCustomerDenied
		}
		if s.userPlatformQuotaRepo == nil {
			return ErrClaudeSupplyCustomerDenied
		}
		// Ordinary admission already handled the independent cash contract.
		if !IsSVGSupplyAuthRead(ctx) {
			if s.userRepo == nil {
				return ErrClaudeSupplyCustomerDenied
			}
			balance, err := s.getUserBalanceFromDB(ctx, key.UserID)
			if err != nil || s.balanceBelowEligibilityThreshold(balance) {
				return ErrClaudeSupplyCustomerDenied
			}
		}
		quota, err := s.userPlatformQuotaRepo.GetByUserPlatform(ctx, key.UserID, PlatformAnthropic)
		if err != nil {
			return ErrClaudeSupplyCustomerDenied
		}
		if quota != nil {
			now := time.Now()
			daily, weekly, monthly := quota.DailyUsageUSD, quota.WeeklyUsageUSD, quota.MonthlyUsageUSD
			if quotaWindowExpired(quota.DailyWindowStart, timezone.StartOfDay(now)) {
				daily = 0
			}
			if quotaWindowExpired(quota.WeeklyWindowStart, timezone.StartOfWeek(now)) {
				weekly = 0
			}
			if monthlyQuotaWindowExpired(quota.MonthlyWindowStart, now) {
				monthly = 0
			}
			if s.cfg != nil && s.cfg.Database.UserPlatformQuotaFlusherEnabled &&
				(quota.DailyLimitUSD != nil || quota.WeeklyLimitUSD != nil || quota.MonthlyLimitUSD != nil) {
				if s.cache == nil {
					return ErrClaudeSupplyCustomerDenied
				}
				entry, ok, err := s.cache.GetUserPlatformQuotaCache(ctx, key.UserID, PlatformAnthropic)
				if err != nil || !ok || entry == nil || entry.SchemaVersion != UserPlatformQuotaCacheSchemaV1 {
					return ErrClaudeSupplyCustomerDenied
				}
				if !quotaWindowExpired(entry.DailyWindowStart, timezone.StartOfDay(now)) {
					daily = math.Max(daily, entry.DailyUsageUSD)
				}
				if !quotaWindowExpired(entry.WeeklyWindowStart, timezone.StartOfWeek(now)) {
					weekly = math.Max(weekly, entry.WeeklyUsageUSD)
				}
				if !monthlyQuotaWindowExpired(entry.MonthlyWindowStart, now) {
					monthly = math.Max(monthly, entry.MonthlyUsageUSD)
				}
			}
			if (quota.DailyLimitUSD != nil && daily >= *quota.DailyLimitUSD) || (quota.WeeklyLimitUSD != nil && weekly >= *quota.WeeklyLimitUSD) || (quota.MonthlyLimitUSD != nil && monthly >= *quota.MonthlyLimitUSD) {
				return ErrClaudeSupplyCustomerDenied
			}
		}
	}
	if key.HasRateLimits() {
		if s.apiKeyRateLimitLoader == nil {
			return ErrClaudeSupplyCustomerDenied
		}
		data, err := s.apiKeyRateLimitLoader.GetRateLimitData(ctx, key.ID)
		if err != nil || data == nil {
			return ErrClaudeSupplyCustomerDenied
		}
		if (key.RateLimit5h > 0 && !IsWindowExpired(data.Window5hStart, RateLimitWindow5h) && data.Usage5h >= key.RateLimit5h) ||
			(key.RateLimit1d > 0 && !IsWindowExpired(data.Window1dStart, RateLimitWindow1d) && data.Usage1d >= key.RateLimit1d) ||
			(key.RateLimit7d > 0 && !IsWindowExpired(data.Window7dStart, RateLimitWindow7d) && data.Usage7d >= key.RateLimit7d) {
			return ErrClaudeSupplyCustomerDenied
		}
	}
	return ctx.Err()
}
