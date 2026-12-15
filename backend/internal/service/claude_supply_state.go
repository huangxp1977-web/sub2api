package service

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"math"
	"net/http"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var errClaudeSupplyStateConflict = infraerrors.New(http.StatusConflict, "CLAUDE_SUPPLY_STATE_CONFLICT", "Supply qualification changed or cannot be updated; reload its status")

type claudeSupplyCreateStore interface {
	CreateClaudeSupply(ctx context.Context, account *Account, key, next string) (bool, error)
}

// SetClaudeSupplyEnabled changes only the explicit shared-supply qualification.
// It does not change or reserve the account's ordinary scheduling state.
func (s *SettingService) SetClaudeSupplyEnabled(ctx context.Context, a *Account, revision int64, enabled bool, reviewed string, actorID int64) error {
	if s == nil || s.settingRepo == nil {
		return errClaudeSupplyStorage
	}
	if a == nil || a.ID <= 0 || revision < 0 || revision == math.MaxInt64 || actorID <= 0 {
		return errClaudeSupplyStateConflict
	}
	record, raw, err := s.loadClaudeSupplyAccountAdmission(ctx, a.ID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if revision != record.Revision || record.State == "revoked" ||
		(record.ExpiresAt != nil && !record.ExpiresAt.IsZero() && !now.Before(*record.ExpiresAt)) {
		return errClaudeSupplyStateConflict
	}
	if enabled {
		binding := s.claudeSupplyBinding(a)
		version := s.claudeSupplyReviewVersion(a, binding)
		if version == "" || !hmac.Equal([]byte(reviewed), []byte(version)) {
			return errClaudeSupplyStateConflict
		}
		if raw != nil && (record.Platform != a.Platform || record.AuthType != a.Type ||
			(record.State != "disabled" && record.Binding != binding)) {
			return errClaudeSupplyStateConflict
		}
		if record.State == "enabled" {
			return nil // Existing valid legacy records keep their original expiry until a separate migration.
		}
		if raw == nil {
			order := 0
			record.Platform, record.AuthType, record.Binding = a.Platform, a.Type, binding
			record.AuthorizationRef, record.Order = "admin_shared_supply_review", &order
		}
		record.Binding = binding // Explicit approval of the current snapshot, including a rotated credential.
		record.State = "enabled"
	} else {
		if raw == nil {
			return errClaudeSupplyStateConflict
		}
		if record.State == "disabled" {
			return nil
		}
		record.State = "disabled"
	}
	record.Revision, record.ApprovedBy, record.ChangedAt = revision+1, actorID, &now
	// Preserve legacy expiry through disabling and re-enabling. New records
	// have no expiry; only the separate migration can clear a legacy expiry.
	next, err := json.Marshal(record)
	if err != nil {
		return errClaudeSupplyStorage.WithCause(err)
	}
	key := claudeSupplyAccountAdmissionKey(a.ID)
	var changed bool
	if raw == nil {
		store, ok := s.settingRepo.(claudeSupplyCreateStore)
		if !ok {
			return errClaudeSupplyStorage
		}
		changed, err = store.CreateClaudeSupply(ctx, a, key, string(next))
	} else {
		store, ok := s.settingRepo.(claudeSupplyRebindStore)
		if !ok {
			return errClaudeSupplyStorage
		}
		changed, err = store.CompareAndSetClaudeSupply(ctx, a, key, *raw, string(next))
	}
	if err != nil {
		return errClaudeSupplyStorage.WithCause(err)
	}
	if !changed {
		return errClaudeSupplyStateConflict
	}
	return nil
}
