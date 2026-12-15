package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var errClaudeSupplyStorage = infraerrors.New(http.StatusServiceUnavailable, "CLAUDE_SUPPLY_STORAGE_UNAVAILABLE", "Claude supply admission storage is unavailable")

type ClaudeSupplyFailureBoundary struct {
	Boundary    string `json:"boundary"`
	EvidenceRef string `json:"evidence_ref"`
}

type ClaudeSupplyAdmission struct {
	AccountID        int64                        `json:"account_id"`
	Model            string                       `json:"model"`
	Revision         int64                        `json:"revision"`
	State            string                       `json:"state"`
	Effective        bool                         `json:"effective"`
	Platform         string                       `json:"platform,omitempty"`
	AuthType         string                       `json:"auth_type,omitempty"`
	AuthorizationRef string                       `json:"authorization_ref,omitempty"`
	Order            *int                         `json:"order,omitempty"`
	ExpiresAt        *time.Time                   `json:"expires_at,omitempty"`
	FailureBoundary  *ClaudeSupplyFailureBoundary `json:"failure_boundary,omitempty"`
	ApprovedBy       int64                        `json:"approved_by,omitempty"`
	ChangedAt        *time.Time                   `json:"changed_at,omitempty"`
	ObservedAt       *time.Time                   `json:"observed_at,omitempty"`
}

type claudeSupplyRecord struct {
	ClaudeSupplyAdmission
	Binding string `json:"binding,omitempty"`
}

func claudeSupplySupported(a *Account) bool {
	return a != nil && a.ID > 0 &&
		(a.Platform == PlatformAnthropic || a.Platform == PlatformAntigravity) &&
		(a.Type == AccountTypeOAuth || a.Type == AccountTypeAPIKey)
}

// claudeSupplyBinding binds admission and any observation to the actual endpoint
// and auth instance, independent of name, scheduling, mappings, and synced Extra.
// Credential rotation requires a new approval and, where required, fresh proof.
func (s *SettingService) claudeSupplyBinding(a *Account) string {
	if s == nil || s.cfg == nil || s.cfg.JWT.Secret == "" || !claudeSupplySupported(a) ||
		a.CreatedAt.IsZero() || a.ParentAccountID != nil || len(a.GetHeaderOverrides()) != 0 {
		return ""
	}
	base := a.GetBaseURL()
	credential := strings.TrimSpace(a.GetCredential("api_key"))
	project := ""
	if a.Platform == PlatformAntigravity {
		base = strings.TrimRight(strings.TrimSpace(a.GetCredential("base_url")), "/")
		if a.Type == AccountTypeOAuth {
			base = resolveAntigravityForwardBaseURL(a)
			project = strings.TrimSpace(a.GetCredential("project_id"))
			if project == "" {
				return ""
			}
		} else if !strings.HasSuffix(strings.ToLower(base), "/antigravity") {
			return ""
		}
	}
	if a.Type == AccountTypeOAuth {
		credential = strings.TrimSpace(a.GetCredential("access_token"))
		if a.Platform == PlatformAnthropic {
			base = "https://api.anthropic.com"
		}
	}
	u, err := url.Parse(strings.TrimSpace(base))
	if credential == "" || err != nil || u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	proxyID, proxyURL := "", ""
	if a.ProxyID != nil {
		if a.Proxy == nil || a.Proxy.ID != *a.ProxyID || a.Proxy.Host == "" || a.Proxy.Port <= 0 {
			return ""
		}
		proxyID, proxyURL = strconv.FormatInt(*a.ProxyID, 10), a.Proxy.URL()
	}
	mac := hmac.New(sha256.New, []byte(s.cfg.JWT.Secret))
	for _, value := range []string{
		"claude-supply-binding-v1", strconv.FormatInt(a.ID, 10), a.CreatedAt.UTC().Format(time.RFC3339Nano),
		a.Platform, a.Type, u.String(), proxyID, proxyURL, project, credential,
		a.GetCredential("refresh_token"), a.GetCredential("account_uuid"), a.GetCredential("org_uuid"),
		a.GetCredential("email"), a.GetCredential("sub"),
	} {
		_, _ = fmt.Fprintf(mac, "%d:", len(value))
		_, _ = mac.Write([]byte(value))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *SettingService) readClaudeSupplySetting(ctx context.Context, key string) (*string, error) {
	if s == nil || s.settingRepo == nil {
		return nil, errClaudeSupplyStorage
	}
	raw, err := s.settingRepo.GetValue(ctx, key)
	if errors.Is(err, ErrSettingNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, errClaudeSupplyStorage.WithCause(err)
	}
	return &raw, nil
}

func validClaudeSupplyBinding(value string) bool {
	if len(value) != sha256.Size*2 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func claudeSupplyAccountAdmissionKey(accountID int64) string {
	return "claude_supply_account:" + strconv.FormatInt(accountID, 10)
}

func (s *SettingService) loadClaudeSupplyAccountAdmission(ctx context.Context, accountID int64) (claudeSupplyRecord, *string, error) {
	record := claudeSupplyRecord{ClaudeSupplyAdmission: ClaudeSupplyAdmission{AccountID: accountID, State: "absent"}}
	raw, err := s.readClaudeSupplySetting(ctx, claudeSupplyAccountAdmissionKey(accountID))
	if err != nil || raw == nil {
		return record, raw, err
	}
	var stored claudeSupplyRecord
	if json.Unmarshal([]byte(*raw), &stored) != nil || stored.AccountID != accountID || stored.Model != "" ||
		stored.Revision <= 0 || stored.ApprovedBy <= 0 || stored.ChangedAt == nil ||
		(stored.State != "enabled" && stored.State != "disabled" && stored.State != "revoked") {
		return record, nil, errClaudeSupplyStorage
	}
	stored.Effective = false
	stored.ObservedAt = nil
	return stored, raw, nil
}

func claudeSupplyTextValid(value string) bool {
	return len(value) > 0 && len(value) <= 512 && strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) < 0
}

func claudeSupplyAdmissionEligible(record claudeSupplyRecord, platform string, now time.Time) bool {
	return record.State == "enabled" && record.Order != nil && *record.Order >= 0 &&
		claudeSupplyTextValid(record.AuthorizationRef) && record.Platform == platform &&
		(record.ExpiresAt == nil || record.ExpiresAt.IsZero() || now.Before(*record.ExpiresAt))
}
