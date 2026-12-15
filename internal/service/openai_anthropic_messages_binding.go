package service

import (
	"context"
	"maps"
	"slices"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const openAIAnthropicMessagesEnabledKey = "openai_anthropic_messages_enabled"

// IsOpenAIAnthropicMessagesEnabled reports the account's explicit opt-in, not group membership.
func (a *Account) IsOpenAIAnthropicMessagesEnabled() bool {
	if a == nil || a.Platform != PlatformOpenAI || (a.Type != AccountTypeOAuth && a.Type != AccountTypeAPIKey) {
		return false
	}
	enabled, _ := a.Extra[openAIAnthropicMessagesEnabledKey].(bool)
	return enabled
}

func validateOpenAIAnthropicMessagesExtra(platform string, extra map[string]any) error {
	if v, ok := extra[openAIAnthropicMessagesEnabledKey]; platform == PlatformOpenAI && ok {
		if _, ok := v.(bool); !ok {
			return infraerrors.BadRequest("INVALID_OPENAI_ANTHROPIC_MESSAGES_ENABLED", "openai_anthropic_messages_enabled must be a boolean")
		}
	}
	return nil
}

// preserveOpenAIAnthropicMessagesExtra handles APIs where a supplied Extra map
// replaces the stored map rather than applying a patch.
func preserveOpenAIAnthropicMessagesExtra(account *Account, extra map[string]any) map[string]any {
	if account.Platform != PlatformOpenAI {
		return extra
	}
	if _, supplied := extra[openAIAnthropicMessagesEnabledKey]; supplied {
		return extra
	}
	if old, ok := account.Extra[openAIAnthropicMessagesEnabledKey].(bool); ok {
		if extra == nil {
			extra = make(map[string]any, 1)
		} else {
			extra = maps.Clone(extra)
		}
		extra[openAIAnthropicMessagesEnabledKey] = old
	}
	return extra
}

func (s *adminServiceImpl) filterOpenAIAnthropicGroupCopies(ctx context.Context, platform string, groupID int64, ids []int64) ([]int64, error) {
	if platform != PlatformAnthropic || len(ids) == 0 {
		return ids, nil
	}
	accounts, err := s.accountRepo.GetByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	allowed := make(map[int64]bool, len(accounts))
	for _, account := range accounts {
		if account != nil {
			allowed[account.ID] = account.Platform != PlatformOpenAI || account.IsOpenAIAnthropicMessagesEnabled() ||
				(groupID > 0 && slices.Contains(account.GroupIDs, groupID))
		}
	}
	filtered := make([]int64, 0, len(ids))
	for _, id := range ids {
		if allowed[id] {
			filtered = append(filtered, id)
		}
	}
	return filtered, nil
}

func validateOpenAIAnthropicMessagesBindings(ctx context.Context, groups GroupRepository, account *Account, groupIDs []int64) error {
	if account.Platform != PlatformOpenAI {
		return nil
	}
	for _, groupID := range groupIDs {
		if slices.Contains(account.GroupIDs, groupID) {
			continue
		}
		if groups == nil {
			return ErrGroupNotFound
		}
		group, err := groups.GetByID(ctx, groupID)
		if err != nil {
			return err
		}
		if group == nil {
			return ErrGroupNotFound
		}
		if group.Platform != PlatformAnthropic {
			continue
		}
		if !account.IsOpenAIAnthropicMessagesEnabled() {
			return infraerrors.BadRequest("OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED", "enable Messages compatibility before adding this OpenAI account to an Anthropic group")
		}
		if group.RequireOAuthOnly && account.Type != AccountTypeOAuth {
			return infraerrors.BadRequest("GROUP_REQUIRES_OAUTH", "this group only accepts OAuth accounts")
		}
	}
	return nil
}
