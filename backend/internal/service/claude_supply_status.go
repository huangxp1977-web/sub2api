package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"net/http"
	"time"
)

// ClaudeSupplyStatus exposes eligibility metadata without disclosing the binding or credentials.
type ClaudeSupplyStatus struct {
	AccountID      int64  `json:"account_id"`
	State          string `json:"state"`
	Revision       int64  `json:"revision"`
	BindingCurrent bool   `json:"binding_current"`
	ReviewVersion  string `json:"review_version,omitempty"`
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
