package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// ClaudeSupplyStatus exposes eligibility metadata without disclosing the binding or credentials.
type ClaudeSupplyStatus struct {
	AccountID      int64  `json:"account_id"`
	State          string `json:"state"`
	Revision       int64  `json:"revision"`
	BindingCurrent bool   `json:"binding_current"`
	ReviewVersion  string `json:"review_version,omitempty"`
}

type claudeSupplyRebindStore interface {
	CompareAndSetClaudeSupply(ctx context.Context, account *Account, key, expected, next string) (bool, error)
}

var errClaudeSupplyRebindConflict = infraerrors.New(http.StatusConflict, "CLAUDE_SUPPLY_REBIND_CONFLICT", "Supply authorization has changed or cannot be rebound")

func (s *SettingService) ClaudeSupplyStatus(ctx context.Context, a *Account) (ClaudeSupplyStatus, error) {
	if a == nil || a.ID <= 0 {
		return ClaudeSupplyStatus{}, errClaudeSupplyRebindConflict
	}
	record, _, err := s.loadClaudeSupplyAccountAdmission(ctx, a.ID)
	if err != nil {
		return ClaudeSupplyStatus{}, err
	}
	binding := s.claudeSupplyBinding(a)
	return ClaudeSupplyStatus{AccountID: a.ID, State: record.State, Revision: record.Revision, BindingCurrent: binding != "" && record.Binding == binding && record.AuthType == a.Type && record.Platform == a.Platform, ReviewVersion: s.claudeSupplyReviewVersion(a, binding)}, nil
}

// ReviewVersion binds an explicit human approval to the reviewed account snapshot;
// it discloses neither the credential nor the stored routing binding.
func (s *SettingService) claudeSupplyReviewVersion(a *Account, binding string) string {
	if binding == "" || a == nil || a.UpdatedAt.IsZero() || (a.ProxyID != nil && (a.Proxy == nil || a.Proxy.UpdatedAt.IsZero())) {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(s.cfg.JWT.Secret))
	_, _ = fmt.Fprintf(mac, "claude-supply-review-v1:%s:%s", binding, a.UpdatedAt.UTC().Format(time.RFC3339Nano))
	if a.Proxy != nil {
		_, _ = fmt.Fprintf(mac, ":%s", a.Proxy.UpdatedAt.UTC().Format(time.RFC3339Nano))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// RebindClaudeSupply records fresh authorization by the reviewing administrator,
// for the same existing pool membership and scope. It never resurrects a record.
func (s *SettingService) RebindClaudeSupply(ctx context.Context, a *Account, expectedRevision int64, reviewed string, actorID int64) error {
	if s == nil || s.settingRepo == nil {
		return errClaudeSupplyStorage
	}
	if a == nil || a.ID <= 0 || expectedRevision <= 0 || expectedRevision == math.MaxInt64 || actorID <= 0 || !validClaudeSupplyBinding(reviewed) {
		return errClaudeSupplyRebindConflict
	}
	record, raw, err := s.loadClaudeSupplyAccountAdmission(ctx, a.ID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if raw == nil || record.Revision != expectedRevision || !claudeSupplyAdmissionEligible(record, a.Platform, now) || record.AuthType != a.Type || !validClaudeSupplyBinding(record.Binding) {
		return errClaudeSupplyRebindConflict
	}
	binding := s.claudeSupplyBinding(a)
	version := s.claudeSupplyReviewVersion(a, binding)
	if version == "" || !hmac.Equal([]byte(reviewed), []byte(version)) {
		return errClaudeSupplyRebindConflict
	}
	if binding == record.Binding {
		return nil
	}
	// Preserve every field not involved in a refresh, including legacy and future
	// fields, rather than reserializing a projected admission struct.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*raw), &fields); err != nil || fields == nil {
		return errClaudeSupplyStorage
	}
	for k, v := range map[string]any{"binding": binding, "revision": expectedRevision + 1, "changed_at": now, "approved_by": actorID} {
		item, err := json.Marshal(v)
		if err != nil {
			return errClaudeSupplyStorage.WithCause(err)
		}
		fields[k] = item
	}
	next, err := json.Marshal(fields)
	if err != nil {
		return errClaudeSupplyStorage.WithCause(err)
	}
	store, ok := s.settingRepo.(claudeSupplyRebindStore)
	if !ok {
		return errClaudeSupplyStorage
	}
	changed, err := store.CompareAndSetClaudeSupply(ctx, a, claudeSupplyAccountAdmissionKey(a.ID), *raw, string(next))
	if err != nil {
		return errClaudeSupplyStorage.WithCause(err)
	}
	if !changed {
		return errClaudeSupplyRebindConflict
	}
	return nil
}
