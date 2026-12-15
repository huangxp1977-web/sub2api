package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type ClaudeSupplyAccountReader interface {
	ListByPlatform(context.Context, string) ([]Account, error)
	GetByID(context.Context, int64) (*Account, error)
}

type ClaudeSupplyAPIKeyReader interface {
	GetByIDForAuth(context.Context, int64) (*APIKey, error)
}

type ClaudeSupplySlotAcquirer interface {
	AcquireAccountSlot(context.Context, int64, int) (*AcquireResult, error)
}

// ErrClaudeSupplyConfirmedEmpty is not interchangeable with unavailable storage or transport.
var errSVGSupplyCandidateExpired = errors.New("SVG supply candidate confirmed expired before send")

var ErrClaudeSupplyConfirmedEmpty = errors.New("Claude supply inventory checked and empty for target")

type ClaudeSupplyRequest struct {
	APIKeyID, UserID, GroupID int64
	TargetModel, Purpose      string
}

// ClaudeSupplyCustomerPolicy must independently re-read current membership and
// subscription, model, IP, and billing policy using the ingress IDs. It must
// neither use a cached permit nor mutate authorization state.
type ClaudeSupplyCustomerPolicy func(context.Context, ClaudeSupplyRequest, *APIKey, *User, *Group) error

type ClaudeSupplyFailureState uint8

const (
	ClaudeSupplyFailureUnknown ClaudeSupplyFailureState = iota
	ClaudeSupplyFailureHealthy
	ClaudeSupplyFailureActive
)

type ClaudeSupplyFailureStatus struct {
	State ClaudeSupplyFailureState
	ClaudeSupplyFailureBoundary
}

// ClaudeSupplyFailureGate independently checks each approved boundary without
// making another upstream request.
type ClaudeSupplyFailureGate func(context.Context, ClaudeSupplyFailureBoundary) (ClaudeSupplyFailureStatus, error)

// ClaudeSupplyPrepare is read-only: it freezes transport, auth, and model for
// Send without doing network I/O or refreshing tokens.
type ClaudeSupplyPrepare func(context.Context, *Account, string) (ClaudeSupplyAttempt, error)

type ClaudeSupplyAttempt struct {
	Platform              string
	AccountID             int64
	ActualModel           string
	Send                  func(context.Context) error
	captureBillingAccount bool
	setSVGSupplierHeader  func(string)
}

type ClaudeSupplyResult struct {
	HostingObservation HostingUsageObservation
	Attempted          bool
	Platform           string
	AccountID          int64
	ActualModel        string
	BillingAccount     *Account // Detached, credential-free projection of the final checked account.
	CountReasoningRPM  bool     // Successful forward on a final account with account RPM enabled.
}

func claudeSupplyBillingAccount(account *Account) *Account {
	snapshot := &Account{ID: account.ID, Name: account.Name, Platform: account.Platform, Type: account.Type}
	if account.RateMultiplier != nil {
		rate := *account.RateMultiplier
		snapshot.RateMultiplier = &rate
	}
	// Only scalar properties read by RecordUsage's cache classification,
	// account-quota command/notifications and upstream request ID attribution.
	keys := []string{
		"cache_ttl_override_enabled", "cache_ttl_override_target", AccountExtraUpstreamRequestIDHeader,
		"quota_limit", "quota_used", "quota_daily_limit", "quota_daily_used", "quota_weekly_limit", "quota_weekly_used",
		"quota_notify_daily_enabled", "quota_notify_daily_threshold", "quota_notify_daily_threshold_type",
		"quota_notify_weekly_enabled", "quota_notify_weekly_threshold", "quota_notify_weekly_threshold_type",
		"quota_notify_total_enabled", "quota_notify_total_threshold", "quota_notify_total_threshold_type",
	}
	for _, key := range keys {
		value := account.Extra[key]
		switch value.(type) {
		case string, bool, int, int64, float32, float64, json.Number:
			if snapshot.Extra == nil {
				snapshot.Extra = make(map[string]any)
			}
			snapshot.Extra[key] = value
		}
	}
	return snapshot
}

var (
	ErrClaudeSupplyUnavailable    = infraerrors.New(http.StatusServiceUnavailable, "CLAUDE_SUPPLY_UNAVAILABLE", "No qualified Claude supply is available")
	ErrClaudeSupplyCustomerDenied = infraerrors.Forbidden("CLAUDE_SUPPLY_CUSTOMER_DENIED", "Claude supply customer authorization denied")
)

type ClaudeSupplySelector struct {
	hostingKey              *APIKey
	hostingSubscription     *UserSubscription
	hostingGateway          *GatewayService
	accounts                ClaudeSupplyAccountReader
	keys                    ClaudeSupplyAPIKeyReader
	slots                   ClaudeSupplySlotAcquirer
	settings                *SettingService
	customerPolicy          ClaudeSupplyCustomerPolicy
	failureGate             ClaudeSupplyFailureGate
	identityThinkingLevel   string
	identityThinkingEnabled bool
	reasoning               bool // request-local mode using the existing identity admission
	reasoningNativeOnly     bool // Antigravity's reasoning wire format cannot preserve system instructions
}

func NewClaudeSupplySelector(accounts ClaudeSupplyAccountReader, keys ClaudeSupplyAPIKeyReader, slots ClaudeSupplySlotAcquirer, settings *SettingService, customerPolicy ClaudeSupplyCustomerPolicy, failureGate ClaudeSupplyFailureGate) *ClaudeSupplySelector {
	return &ClaudeSupplySelector{
		accounts: accounts, keys: keys, slots: slots, settings: settings,
		customerPolicy: customerPolicy, failureGate: failureGate,
	}
}

type claudeSupplyCandidate struct {
	platform     string
	id           int64
	order        int
	raw          string
	svgDiscovery svgSupplyExpiryBaseline
}

func (c claudeSupplyCandidate) matchesAttempt(attempt ClaudeSupplyAttempt, model string) bool {
	return attempt.Send != nil && attempt.AccountID == c.id && attempt.Platform == c.platform && attempt.ActualModel == model
}

type svgSupplyExpiryBaseline struct {
	accountType string
	concurrency int
	binding     string
}

func (s *ClaudeSupplySelector) Dispatch(ctx context.Context, req ClaudeSupplyRequest, prepare ClaudeSupplyPrepare) (ClaudeSupplyResult, error) {
	if ctx == nil || s == nil || s.accounts == nil || s.keys == nil || s.slots == nil || s.settings == nil || prepare == nil {
		return ClaudeSupplyResult{}, ErrClaudeSupplyUnavailable
	}
	if req.APIKeyID <= 0 || req.UserID <= 0 || req.GroupID <= 0 ||
		!claudeSupplyModelPattern.MatchString(req.TargetModel) || !claudeSupplyTextValid(req.Purpose) {
		return ClaudeSupplyResult{}, ErrClaudeSupplyCustomerDenied
	}
	if req.Purpose == ClaudeSupplySVGPurpose {
		ctx = context.WithValue(ctx, svgSupplyAuthReadKey{}, true)
	}
	if err := s.authorizeCustomer(ctx, req); err != nil {
		return ClaudeSupplyResult{}, err
	}

	confirmedEmpty := req.Purpose == ClaudeSupplyIdentityPurpose || req.Purpose == ClaudeSupplySVGPurpose
	for _, platform := range []string{PlatformAntigravity, PlatformAnthropic} {
		if err := ctx.Err(); err != nil {
			return ClaudeSupplyResult{}, err
		}
		if platform == PlatformAntigravity && s.reasoningNativeOnly {
			continue
		}
		candidates, reliable := s.discover(ctx, req, platform)
		confirmedEmpty = confirmedEmpty && reliable && (len(candidates) == 0 || req.Purpose == ClaudeSupplySVGPurpose)
		for _, candidate := range candidates {
			if err := ctx.Err(); err != nil {
				return ClaudeSupplyResult{}, err
			}
			result, err := s.tryCandidate(ctx, req, candidate, prepare)
			if err == errSVGSupplyCandidateExpired && !result.Attempted {
				continue
			}
			confirmedEmpty = false
			if result.Attempted || err != nil {
				return result, err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return ClaudeSupplyResult{}, err
	}
	if confirmedEmpty {
		if err := s.authorizeCustomer(ctx, req); err != nil {
			return ClaudeSupplyResult{}, err
		}
		return ClaudeSupplyResult{}, ErrClaudeSupplyConfirmedEmpty
	}
	return ClaudeSupplyResult{}, ErrClaudeSupplyUnavailable
}

func (s *ClaudeSupplySelector) authorizeCustomer(ctx context.Context, req ClaudeSupplyRequest) error {
	if s.customerPolicy == nil || ctx.Err() != nil {
		return ErrClaudeSupplyCustomerDenied
	}
	key, err := s.keys.GetByIDForAuth(ctx, req.APIKeyID)
	if err != nil || key == nil || key.ID != req.APIKeyID || key.UserID != req.UserID ||
		key.GroupID == nil || *key.GroupID != req.GroupID ||
		key.User == nil || key.User.ID != req.UserID || key.Group == nil || key.Group.ID != req.GroupID ||
		!key.IsActive() || !key.User.IsActive() || !key.Group.IsActive() ||
		(key.ExpiresAt != nil && !time.Now().Before(*key.ExpiresAt)) ||
		(key.Quota > 0 && key.QuotaUsed >= key.Quota) {
		return ErrClaudeSupplyCustomerDenied
	}
	if err := s.customerPolicy(ctx, req, key, key.User, key.Group); err != nil {
		return ErrClaudeSupplyCustomerDenied
	}
	return nil
}

func (s *ClaudeSupplySelector) discover(ctx context.Context, req ClaudeSupplyRequest, platform string) ([]claudeSupplyCandidate, bool) {
	accounts, err := s.accounts.ListByPlatform(ctx, platform)
	if err != nil {
		return nil, false
	}
	reliable := true
	seen := make(map[int64]struct{}, len(accounts))
	var candidates []claudeSupplyCandidate
	for _, account := range accounts {
		if account.ID <= 0 || account.Platform != platform {
			continue
		}
		if _, ok := seen[account.ID]; ok {
			continue
		}
		seen[account.ID] = struct{}{}
		if req.Purpose == ClaudeSupplySVGPurpose && !s.svgSupplyAccountAllowed(ctx, &account, req) {
			continue
		}
		record, raw, err := s.settings.loadClaudeSupplyAccountAdmission(ctx, account.ID)
		if err != nil {
			reliable = false
			continue
		}
		if (req.Purpose == ClaudeSupplyIdentityPurpose || req.Purpose == ClaudeSupplySVGPurpose) && record.State == "enabled" &&
			(record.Order == nil || *record.Order < 0 ||
				record.Platform != platform || record.AuthType != account.Type || record.Binding == "" ||
				!claudeSupplyTextValid(record.AuthorizationRef)) {
			reliable = false
			continue
		}
		if raw == nil || !claudeSupplyAdmissionEligible(record, platform, time.Now()) {
			continue
		}
		if s.reasoning && !validClaudeSupplyBinding(record.Binding) {
			reliable = false
			continue
		}
		if (req.Purpose == ClaudeSupplyIdentityPurpose || req.Purpose == ClaudeSupplySVGPurpose) && !identityModelMappingReadable(&account) {
			reliable = false
			continue
		}
		if (req.Purpose == ClaudeSupplyIdentityPurpose || req.Purpose == ClaudeSupplySVGPurpose) && !s.identityModelMatches(&account, req.TargetModel) {
			continue
		}
		if s.reasoning && s.settings.claudeSupplyBinding(&account) != record.Binding {
			// Only skip a conclusively mismatched binding. Recheck the live
			// account and record; a failed read is not a confirmed empty pool.
			fresh, readErr := s.accounts.GetByID(ctx, account.ID)
			_, freshRaw, admissionErr := s.settings.loadClaudeSupplyAccountAdmission(ctx, account.ID)
			freshBinding := s.settings.claudeSupplyBinding(fresh)
			if readErr != nil || fresh == nil || fresh.ID != account.ID || fresh.Platform != platform || fresh.Type != account.Type ||
				admissionErr != nil || freshRaw == nil || *freshRaw != *raw || freshBinding == "" || freshBinding == record.Binding {
				reliable = false
			}
			continue
		}
		if s.reasoning && !s.reasoningSupplyAccountAllowed(ctx, &account, req) {
			continue
		}
		if s.reasoning && reasoningSupplyTransportUnsupported(&account) {
			// Only a confirmed incompatibility counts toward an empty pool. A failed
			// or inconsistent read leaves availability unknown.
			fresh, readErr := s.accounts.GetByID(ctx, account.ID)
			freshAdmission, freshRaw, admissionErr := s.settings.loadClaudeSupplyAccountAdmission(ctx, account.ID)
			if readErr != nil || fresh == nil || fresh.ID != account.ID || fresh.Platform != platform || fresh.Type != account.Type ||
				admissionErr != nil || freshRaw == nil || *freshRaw != *raw || !claudeSupplyAdmissionEligible(freshAdmission, platform, time.Now()) ||
				s.settings.claudeSupplyBinding(&account) != record.Binding || s.settings.claudeSupplyBinding(fresh) != record.Binding ||
				!s.identityModelMatches(fresh, req.TargetModel) || !reasoningSupplyTransportUnsupported(fresh) {
				reliable = false
			}
			continue
		}
		// The plain native adapter cannot use configured custom bases. This is a
		// definite inventory exclusion, not a generic Prepare or reload failure.
		if req.Purpose == ClaudeSupplySVGPurpose && platform == PlatformAnthropic && svgNativeBaseUnsupported(&account) {
			fresh, readErr := s.accounts.GetByID(ctx, account.ID)
			freshAdmission, freshRaw, admissionErr := s.settings.loadClaudeSupplyAccountAdmission(ctx, account.ID)
			if readErr != nil || fresh == nil || fresh.ID != account.ID || fresh.Platform != platform || fresh.Type != account.Type ||
				admissionErr != nil || freshRaw == nil || *freshRaw != *raw || !claudeSupplyAdmissionEligible(freshAdmission, platform, time.Now()) ||
				s.settings.claudeSupplyBinding(&account) != record.Binding || s.settings.claudeSupplyBinding(fresh) != record.Binding ||
				!s.svgSupplyAccountAllowed(ctx, fresh, req) || !s.identityModelMatches(fresh, req.TargetModel) || !svgNativeBaseUnsupported(fresh) {
				reliable = false
			}
			continue
		}
		candidate := claudeSupplyCandidate{platform: platform, id: account.ID, order: *record.Order, raw: *raw}
		if req.Purpose == ClaudeSupplySVGPurpose {
			// Keep only qualification metadata, not credentials or the account snapshot.
			candidate.svgDiscovery = svgSupplyExpiryBaseline{account.Type, account.Concurrency, s.settings.claudeSupplyBinding(&account)}
		}
		candidates = append(candidates, candidate)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].order != candidates[j].order {
			return candidates[i].order < candidates[j].order
		}
		return candidates[i].id < candidates[j].id
	})
	return candidates, reliable
}

// SVG and reasoning are not sticky continuations. The same normal account
// limits apply at inventory discovery and every re-read.
func (s *ClaudeSupplySelector) svgSupplyAccountAllowed(ctx context.Context, account *Account, req ClaudeSupplyRequest) bool {
	return s.supplyAccountAllowed(ctx, account, req)
}

func (s *ClaudeSupplySelector) reasoningSupplyAccountAllowed(ctx context.Context, account *Account, req ClaudeSupplyRequest) bool {
	return s.supplyAccountAllowed(ctx, account, req)
}

func (s *ClaudeSupplySelector) supplyAccountAllowed(ctx context.Context, account *Account, req ClaudeSupplyRequest) bool {
	if !claudeSupplySupported(account) || !account.IsSchedulable() ||
		(account.Platform == PlatformAntigravity && !account.IsMixedSchedulingEnabled()) {
		return false
	}
	now := time.Now()
	if (account.ExpiresAt != nil && !now.Before(*account.ExpiresAt)) ||
		(account.ProxyID != nil && (account.Proxy == nil || !account.Proxy.IsActive() || account.Proxy.IsExpired(now))) {
		return false
	}
	if account.Type == AccountTypeOAuth {
		expiry := account.GetCredentialAsTime("expires_at")
		if expiry == nil || !now.Before(*expiry) || strings.TrimSpace(account.GetCredential("access_token")) == "" {
			return false
		}
	} else if strings.TrimSpace(account.GetCredential("api_key")) == "" {
		return false
	}
	g := s.hostingGateway
	return g != nil && g.isAccountSchedulableForModelSelection(ctx, account, req.TargetModel) &&
		g.isAccountSchedulableForQuota(account) && g.isAccountSchedulableForWindowCost(ctx, account, false) &&
		g.isAccountSchedulableForRPM(ctx, account, false)
}

// Mirrors the native adapter's immutable base-URL compatibility checks.
func svgNativeBaseUnsupported(account *Account) bool {
	if account.IsCustomBaseURLEnabled() {
		return true
	}
	base := account.GetCredential("base_url")
	return base != "" && (account.Type != AccountTypeAPIKey || base != "https://api.anthropic.com" && base != "https://api.anthropic.com/")
}

func claudeSupplyAdmissionEligible(record claudeSupplyRecord, platform string, now time.Time) bool {
	return record.State == "enabled" && record.Order != nil && *record.Order >= 0 &&
		claudeSupplyTextValid(record.AuthorizationRef) && record.Platform == platform &&
		(record.ExpiresAt == nil || record.ExpiresAt.IsZero() || now.Before(*record.ExpiresAt))
}

// A malformed configured mapping is unknown, not evidence of model absence.
func identityModelMappingReadable(account *Account) bool {
	raw, exists := account.Credentials["model_mapping"]
	if !exists {
		return true
	}
	mapping, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	for key, value := range mapping {
		target, ok := value.(string)
		if !ok || strings.TrimSpace(key) == "" || strings.TrimSpace(target) == "" {
			return false
		}
	}
	return true
}

func (s *ClaudeSupplySelector) identityModelMatches(account *Account, target string) bool {
	if !identityModelMappingReadable(account) || !account.IsModelSupported(target) {
		return false
	}
	if mapped, matched := account.ResolveMappedModel(target); matched && mapped != target {
		return false
	}
	if account.Platform != PlatformAntigravity {
		return true
	}
	mapped := (*AntigravityGatewayService)(nil).getMappedModelForThinkingLevel(account, target, s.identityThinkingLevel)
	return applyThinkingModelSuffix(mapped, s.identityThinkingEnabled) == target
}

func (s *ClaudeSupplySelector) qualify(ctx context.Context, req ClaudeSupplyRequest, candidate claudeSupplyCandidate, account *Account, final bool) string {
	if account == nil || account.ID != candidate.id || account.Platform != candidate.platform ||
		!claudeSupplySupported(account) || !account.IsSchedulable() ||
		(account.ExpiresAt != nil && !time.Now().Before(*account.ExpiresAt)) ||
		(account.ProxyID != nil && (account.Proxy == nil || account.Proxy.Status != StatusActive || account.Proxy.IsExpired(time.Now()))) {
		return ""
	}
	if req.Purpose == ClaudeSupplySVGPurpose &&
		(!s.svgSupplyAccountAllowed(ctx, account, req) || account.Platform == PlatformAnthropic && svgNativeBaseUnsupported(account)) {
		return ""
	}
	if s.reasoning && (reasoningSupplyTransportUnsupported(account) || !s.reasoningSupplyAccountAllowed(ctx, account, req)) {
		return ""
	}
	if (req.Purpose == ClaudeSupplyIdentityPurpose || req.Purpose == ClaudeSupplySVGPurpose) && !s.identityModelMatches(account, req.TargetModel) {
		return ""
	}
	if mapped, matched := account.ResolveMappedModel(req.TargetModel); matched && mapped != req.TargetModel {
		return ""
	}
	if account.isRateLimitActiveForKey(req.TargetModel) || account.isModelRateLimitedWithContext(ctx, req.TargetModel) {
		return ""
	}
	switch account.Type {
	case AccountTypeOAuth:
		expiresAt := account.GetCredentialAsTime("expires_at")
		if strings.TrimSpace(account.GetCredential("access_token")) == "" || expiresAt == nil || !time.Now().Before(*expiresAt) {
			return ""
		}
	case AccountTypeAPIKey:
		if strings.TrimSpace(account.GetCredential("api_key")) == "" {
			return ""
		}
		if account.Platform == PlatformAnthropic {
			base := account.GetBaseURL()
			if base != "https://api.anthropic.com" && base != "https://api.anthropic.com/" && req.Purpose != ClaudeSupplyIdentityPurpose && !s.reasoning {
				return ""
			}
		}
	default:
		return ""
	}

	binding := s.settings.claudeSupplyBinding(account)
	if binding == "" {
		return ""
	}
	record, raw, err := s.settings.loadClaudeSupplyAccountAdmission(ctx, candidate.id)
	now := time.Now()
	if err != nil || raw == nil || *raw != candidate.raw || !claudeSupplyAdmissionEligible(record, candidate.platform, now) ||
		record.Binding != binding || record.AuthType != account.Type {
		return ""
	}
	if boundary := record.FailureBoundary; boundary != nil {
		if !claudeSupplyTextValid(boundary.Boundary) || !claudeSupplyTextValid(boundary.EvidenceRef) || s.failureGate == nil {
			return ""
		}
		if final {
			status, err := s.failureGate(ctx, *boundary)
			if err != nil || status.State != ClaudeSupplyFailureHealthy || status.ClaudeSupplyFailureBoundary != *boundary {
				return ""
			}
		}
	}
	return binding
}

// Classify expiry only when the current snapshot passes every other check.
// The copy is only used to classify the rejection, never to dispatch.
func (s *ClaudeSupplySelector) svgSupplyConfirmedExpired(ctx context.Context, req ClaudeSupplyRequest, candidate claudeSupplyCandidate, checked svgSupplyExpiryBaseline, fresh *Account, readErr error) bool {
	if req.Purpose != ClaudeSupplySVGPurpose || readErr != nil || fresh == nil || checked.binding == "" ||
		fresh.Type != checked.accountType || fresh.Concurrency != checked.concurrency ||
		fresh.ExpiresAt == nil || time.Now().Before(*fresh.ExpiresAt) {
		return false
	}
	withoutExpiry := *fresh
	withoutExpiry.ExpiresAt = nil
	return s.qualify(ctx, req, candidate, &withoutExpiry, true) == checked.binding
}

func (s *ClaudeSupplySelector) tryCandidate(ctx context.Context, req ClaudeSupplyRequest, candidate claudeSupplyCandidate, prepare ClaudeSupplyPrepare) (ClaudeSupplyResult, error) {
	account, err := s.accounts.GetByID(ctx, candidate.id)
	if err != nil {
		return ClaudeSupplyResult{}, nil
	}
	binding := s.qualify(ctx, req, candidate, account, false)
	if binding == "" {
		if ctx.Err() == nil && s.svgSupplyConfirmedExpired(ctx, req, candidate, candidate.svgDiscovery, account, nil) {
			// This account has not reached Prepare yet. Verify the transport can
			// prepare it independently of expiry; discard the attempt without sending.
			attempt, err := prepare(ctx, account, req.TargetModel)
			if err == nil && candidate.matchesAttempt(attempt, req.TargetModel) {
				return ClaudeSupplyResult{}, errSVGSupplyCandidateExpired
			}
		}
		return ClaudeSupplyResult{}, nil
	}
	concurrency := account.Concurrency
	checked := svgSupplyExpiryBaseline{account.Type, concurrency, binding}
	slot, err := s.slots.AcquireAccountSlot(ctx, candidate.id, concurrency)
	if slot == nil || !slot.Acquired || slot.ReleaseFunc == nil {
		return ClaudeSupplyResult{}, nil
	}
	defer slot.ReleaseFunc()
	if err != nil || ctx.Err() != nil {
		return ClaudeSupplyResult{}, nil
	}

	attempt, err := prepare(ctx, account, req.TargetModel)
	if err != nil || !candidate.matchesAttempt(attempt, req.TargetModel) {
		return ClaudeSupplyResult{}, nil
	}
	var observation HostingUsageObservation
	if s.hostingGateway != nil {
		observation = s.hostingGateway.FreezeHostingUsageObservation(ctx, req.UserID, s.hostingKey, s.hostingSubscription, candidate.id).ForDispatch(req.UserID, s.hostingKey, s.hostingSubscription)
	}
	fresh, err := s.accounts.GetByID(ctx, candidate.id)
	if s.svgSupplyConfirmedExpired(ctx, req, candidate, checked, fresh, err) {
		return ClaudeSupplyResult{}, errSVGSupplyCandidateExpired
	}
	if err != nil || fresh == nil || fresh.Concurrency != concurrency || s.qualify(ctx, req, candidate, fresh, true) != binding {
		return ClaudeSupplyResult{}, nil
	}
	if err := s.authorizeCustomer(ctx, req); err != nil {
		return ClaudeSupplyResult{}, err
	}
	if req.Purpose == ClaudeSupplyIdentityPurpose || req.Purpose == ClaudeSupplySVGPurpose {
		// Customer authorization can perform multiple backing reads. Check the
		// selected account and its admission again after those reads complete.
		fresh, err = s.accounts.GetByID(ctx, candidate.id)
		if s.svgSupplyConfirmedExpired(ctx, req, candidate, checked, fresh, err) {
			return ClaudeSupplyResult{}, errSVGSupplyCandidateExpired
		}
		if err != nil || fresh == nil || fresh.Concurrency != concurrency || s.qualify(ctx, req, candidate, fresh, true) != binding {
			return ClaudeSupplyResult{}, ErrClaudeSupplyCustomerDenied
		}
	}
	if err := ctx.Err(); err != nil {
		return ClaudeSupplyResult{}, err
	}

	// Admission and customer authorization can block after the last account read.
	if fresh.ProxyID != nil && fresh.Proxy.IsExpired(time.Now()) {
		if req.Purpose == ClaudeSupplyIdentityPurpose || req.Purpose == ClaudeSupplySVGPurpose {
			return ClaudeSupplyResult{}, ErrClaudeSupplyCustomerDenied
		}
		return ClaudeSupplyResult{}, nil
	}

	// The fresh pre-send checks are not atomic with the subsequent network send.
	result := ClaudeSupplyResult{HostingObservation: observation, Attempted: true, Platform: attempt.Platform, AccountID: attempt.AccountID, ActualModel: attempt.ActualModel}
	var billingAccount *Account
	if attempt.captureBillingAccount {
		billingAccount = claudeSupplyBillingAccount(fresh)
		if req.Purpose == ClaudeSupplySVGPurpose && attempt.setSVGSupplierHeader != nil {
			attempt.setSVGSupplierHeader(UpstreamRequestIDHeaderName(billingAccount))
		}
	}
	if s.reasoning {
		if account.GetAnthropicAPIKeyAuthScheme() != fresh.GetAnthropicAPIKeyAuthScheme() {
			return ClaudeSupplyResult{}, ErrClaudeSupplyCustomerDenied
		}
		// Preserve the checked, credential-free attribution for interrupted streams.
		// Only independently validated transport usage can make it billable.
		result.BillingAccount = billingAccount
	}
	if err := attempt.Send(ctx); err != nil {
		return result, err
	}
	result.CountReasoningRPM = s.reasoning && fresh.IsAnthropicOAuthOrSetupToken() && fresh.GetBaseRPM() > 0
	result.BillingAccount = billingAccount
	return result, nil
}
