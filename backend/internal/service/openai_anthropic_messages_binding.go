package service

import (
	"context"
	"errors"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// OpenAIAnthropicMessagesEnabledKey is the persisted account opt-in.
const OpenAIAnthropicMessagesEnabledKey = "openai_anthropic_messages_enabled"

func openAIAnthropicMessagesEnabled(account *Account) bool {
	if account == nil || account.Platform != PlatformOpenAI || (account.Type != AccountTypeOAuth && account.Type != AccountTypeAPIKey) {
		return false
	}
	enabled, _ := account.Extra[OpenAIAnthropicMessagesEnabledKey].(bool)
	return enabled
}

// ValidateOpenAIAnthropicMessagesExtra checks the type before any account write.
func ValidateOpenAIAnthropicMessagesExtra(platform string, extra map[string]any) error {
	if value, ok := extra[OpenAIAnthropicMessagesEnabledKey]; platform == PlatformOpenAI && ok {
		if _, valid := value.(bool); !valid {
			return infraerrors.BadRequest("INVALID_OPENAI_ANTHROPIC_MESSAGES_ENABLED", "openai_anthropic_messages_enabled must be a boolean")
		}
	}
	return nil
}

// preserveOpenAIAnthropicMessagesExtra modifies an owned replacement map, not a patch.
func preserveOpenAIAnthropicMessagesExtra(account *Account, extra map[string]any) {
	if account.Platform != PlatformOpenAI {
		return
	}
	if _, supplied := extra[OpenAIAnthropicMessagesEnabledKey]; !supplied {
		if old, ok := account.Extra[OpenAIAnthropicMessagesEnabledKey].(bool); ok {
			extra[OpenAIAnthropicMessagesEnabledKey] = old
		}
	}
}

func effectiveOrdinaryMessagesBindings(account *Account, replacement *[]int64) []int64 {
	if replacement != nil {
		return *replacement
	}
	if len(account.GroupIDs) > 0 {
		return account.GroupIDs
	}
	ids := make([]int64, 0, len(account.AccountGroups))
	for _, binding := range account.AccountGroups {
		ids = append(ids, binding.GroupID)
	}
	return ids
}

type ordinaryMessagesGroupReader interface {
	GetByIDLite(context.Context, int64) (*Group, error)
}

// All validations in one bulk request see the same group and avoid repeated DB reads.
type ordinaryMessagesGroupCache struct {
	repo   GroupRepository
	groups map[int64]*Group
}

func (c *ordinaryMessagesGroupCache) GetByIDLite(ctx context.Context, id int64) (*Group, error) {
	if group, ok := c.groups[id]; ok {
		return group, nil
	}
	if c.repo == nil {
		return nil, errors.New("group repository not configured")
	}
	group, err := c.repo.GetByIDLite(ctx, id)
	if err == nil {
		c.groups[id] = group
	}
	return group, err
}

// The proposed account retains its previous binding metadata. Permit pausing
// those bindings without removing them, but never create a new one without opt-in.
func validateOrdinaryAnthropicOpenAIBindings(ctx context.Context, groups ordinaryMessagesGroupReader, account *Account, groupIDs []int64) error {
	if account == nil || account.Platform != PlatformOpenAI || len(groupIDs) == 0 {
		return nil
	}
	enabled := openAIAnthropicMessagesEnabled(account)
	for _, id := range groupIDs {
		existing := account.matchesSchedulingGroup(&id)
		if existing && (!enabled || account.Type == AccountTypeOAuth) {
			continue
		}
		if groups == nil {
			return errors.New("group repository not configured")
		}
		group, err := groups.GetByIDLite(ctx, id)
		if err != nil {
			return err
		}
		if group == nil {
			return ErrGroupNotFound
		}
		if group.Platform != PlatformAnthropic {
			continue
		}
		if !enabled {
			return infraerrors.BadRequest("OPENAI_ANTHROPIC_MESSAGES_NOT_ENABLED", "enable Messages compatibility before adding this OpenAI account to an Anthropic group")
		}
		if group.RequireOAuthOnly && account.Type != AccountTypeOAuth {
			return infraerrors.BadRequest("ANTHROPIC_GROUP_OAUTH_ONLY", "This Anthropic group requires OAuth accounts")
		}
	}
	return nil
}
