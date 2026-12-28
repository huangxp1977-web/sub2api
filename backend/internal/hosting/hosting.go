// Package hosting implements the Sub2API account-hosting runtime for the
// three production tables hosting.card, hosting.card_window and
// hosting.usage_attribution (spec 594) and the window linkage behaviour
// (spec 593). It is a new isolated candidate; production wiring is applied
// only through the optional HostingRuntime set on existing services.
package hosting

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// WindowKind is the two independent quota periods recorded on a card.
type WindowKind string

const (
	Window5h WindowKind = "5h"
	Window7d WindowKind = "7d"
)

// Fixed period lengths; 5h = 5 hours, 7d = 168 hours (spec 593 3.1).
const (
	Period5h = 5 * time.Hour
	Period7d = 168 * time.Hour
)

// SourceType identifies which trigger produced the window event.
type SourceType string

const (
	SourceAttribution SourceType = "usage_attribution"
	SourceOfficial    SourceType = "official_usage"
)

// CoverageStatus mirrors hosting.card_window.coverage_status.
type CoverageStatus string

const (
	CoverageUnverified CoverageStatus = "unverified"
	CoverageVerified   CoverageStatus = "verified"
)

// AttributionStatus mirrors hosting.usage_attribution.status.
type AttributionStatus string

const (
	AttrAssigned AttributionStatus = "assigned"
	AttrPending  AttributionStatus = "pending"
)

// billingTypeHosting mirrors service.BillingTypeHosting without importing internal/service.
const billingTypeHosting = 2

// Card is the customer-card entity row.
type Card struct {
	CardID         int64      `json:"card_id"`
	UserID         int64      `json:"user_id"`
	Ordinal        int        `json:"ordinal"`
	PlanCode       *string    `json:"plan_code,omitempty"`
	EffectiveAt    time.Time  `json:"effective_at"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	EvidenceRef    string     `json:"evidence_ref"`
	IsCurrent      bool       `json:"is_current"`
	BoundAccountID *int64     `json:"bound_account_id,omitempty"`
}

// CardWindow is one 5h or 7d window row.
type CardWindow struct {
	WindowID       int64          `json:"window_id"`
	CardID         int64          `json:"card_id"`
	WindowKind     WindowKind     `json:"window_kind"`
	StartsAt       time.Time      `json:"starts_at"`
	EndsAt         time.Time      `json:"ends_at"`
	CapacityUSD    *float64       `json:"capacity_usd,omitempty"`
	CoverageStatus CoverageStatus `json:"coverage_status"`
	EvidenceRef    string         `json:"evidence_ref"`
}

// PolicyVersion is one published quota policy version. Versions are
// append-only: new versions start from the next published_at and apply to
// windows whose starts_at >= effective_at (spec 593 5.2/5.3).
type PolicyVersion struct {
	PolicyID      int64     `json:"policy_id"`
	PlanCode      string    `json:"plan_code"`
	Capacity5hUSD float64   `json:"capacity_5h_usd"`
	Capacity7dUSD float64   `json:"capacity_7d_usd"`
	EffectiveAt   time.Time `json:"effective_at"`
	PublishedAt   time.Time `json:"published_at"`
	PublishedBy   string    `json:"published_by"`
	EvidenceRef   string    `json:"evidence_ref"`
}

// Event is the unified window-trigger event (spec 593 4.1).
type Event struct {
	EventID     string     `json:"event_id"`
	SourceType  SourceType `json:"source_type"`
	CardID      int64      `json:"card_id"`
	WindowKind  WindowKind `json:"window_kind"` // one kind per event; "both" handled by two events
	EventTime   time.Time  `json:"event_time"`
	ResetAt     *time.Time `json:"reset_at,omitempty"` // official events only
	EvidenceRef string     `json:"evidence_ref"`
	RuleVersion string     `json:"rule_version"`
}

// WindowResult reports what EnsureCardWindows did.
type WindowResult struct {
	EventID    string     `json:"event_id"`
	CardID     int64      `json:"card_id"`
	WindowKind WindowKind `json:"window_kind"`
	Created    int        `json:"created"`
	Reused     int        `json:"reused"`
	Conflicts  int        `json:"conflicts"`
	Pending    int        `json:"pending"`
}

// Admission is the pre-request per-card quota check (spec 593 6.3).
type Admission struct {
	CardID         int64         `json:"card_id"`
	Expired        bool          `json:"expired"`
	ExpiresAt      *time.Time    `json:"expires_at,omitempty"`
	Allowed        bool          `json:"allowed"`
	Blocked        []BlockReason `json:"blocked,omitempty"`
	FiveHour       *WindowState  `json:"five_hour,omitempty"`
	SevenDay       *WindowState  `json:"seven_day,omitempty"`
	PendingReasons []string      `json:"pending_reasons,omitempty"`
}

// BlockReason identifies the gate that refused the next request.
type BlockReason string

const (
	BlockCardNotFound   BlockReason = "card_not_found"
	BlockExpired        BlockReason = "card_expired"
	BlockNoWindow       BlockReason = "window_missing_or_pending"
	BlockNoCapacity     BlockReason = "capacity_unverified"
	BlockFiveExhausted  BlockReason = "5h_exhausted"
	BlockSevenExhausted BlockReason = "7d_exhausted"
)

// WindowState is the live state of one window on a card.
type WindowState struct {
	Kind         WindowKind     `json:"kind"`
	StartsAt     time.Time      `json:"starts_at"`
	EndsAt       time.Time      `json:"ends_at"`
	CapacityUSD  *float64       `json:"capacity_usd,omitempty"`
	UsedUSD      float64        `json:"used_usd"`
	RemainingUSD float64        `json:"remaining_usd"`
	Coverage     CoverageStatus `json:"coverage"`
	Pending      bool           `json:"pending"`
}

var (
	ErrCardNotFound           = errors.New("hosting card not found")
	ErrCardExpired            = errors.New("hosting card expired")
	ErrAttributionConflict    = errors.New("hosting attribution conflict")
	ErrWindowConflict         = errors.New("hosting window boundary conflict")
	ErrWindowAlreadySaved     = errors.New("hosting window already exists with same boundary")
	ErrNoPolicy               = errors.New("no quota policy version applies")
	ErrUsageNotInCardInterval = errors.New("usage not in card effective interval")
	ErrInvalidEvent           = errors.New("invalid window event")
)

// BeijingLocation is the fixed Asia/Shanghai offset; the deployment uses
// +08:00 year-round and the DB expression '(x AT TIME ZONE 'Asia/Shanghai')'
// resolves to UTC+08:00.
var BeijingLocation = time.FixedZone("Asia/Shanghai", 8*3600)

// BeijingCalendarMonthExpiry computes
//
//	expires_at = (effective_at AT TIME ZONE 'Asia/Shanghai' + interval '1 month')
//	             AT TIME ZONE 'Asia/Shanghai'
//
// PostgreSQL clamps the day-of-month to the target month length (Jan 31
// + 1 month = Feb 28/29). The half-open validity is [effective_at, expires_at).
func BeijingCalendarMonthExpiry(effective time.Time) time.Time {
	in := effective.In(BeijingLocation)
	y, m, d := in.Date()
	h, min, s, ns := in.Hour(), in.Minute(), in.Second(), in.Nanosecond()
	// Go normalizes day overflow; PG clamps. Use first-of-month math to clamp.
	firstOfNext := time.Date(y, m+1, 1, 0, 0, 0, 0, BeijingLocation)
	lastDay := firstOfNext.AddDate(0, 1, -1).Day()
	if d > lastDay {
		d = lastDay
	}
	exp := time.Date(y, m+1, d, h, min, s, ns, BeijingLocation)
	return exp.UTC()
}

// Period returns the fixed period for a window kind.
func Period(kind WindowKind) (time.Duration, error) {
	switch kind {
	case Window5h:
		return Period5h, nil
	case Window7d:
		return Period7d, nil
	default:
		return 0, fmt.Errorf("%w: unknown window_kind %q", ErrInvalidEvent, kind)
	}
}

// ValidateCardInterval returns ErrCardExpired when now is outside the card's
// half-open valid interval; a nil expires_at means expiry is unproven and the
// card must NOT be treated as valid for admission (spec 594 2.1 fails-closed).
func ValidateCardInterval(card Card, now time.Time) error {
	if now.Before(card.EffectiveAt) {
		return fmt.Errorf("%w: effective_at in future", ErrCardExpired)
	}
	if card.ExpiresAt == nil {
		return fmt.Errorf("%w: expiry unproven", ErrCardExpired)
	}
	if !now.Before(*card.ExpiresAt) {
		return fmt.Errorf("%w: now >= expires_at", ErrCardExpired)
	}
	return nil
}

// ValidateAttributionGuard enforces the same checks as the DB trigger
// hosting.check_usage_attribution (spec 594 7) so the runtime fails fast
// before writing; the DB remains the final authority.
func ValidateAttributionGuard(usageUserID int64, usageAt time.Time, card Card) error {
	if usageUserID != card.UserID {
		return ErrUsageNotInCardInterval
	}
	if usageAt.Before(card.EffectiveAt) {
		return ErrUsageNotInCardInterval
	}
	if card.ExpiresAt != nil && !usageAt.Before(*card.ExpiresAt) {
		return ErrUsageNotInCardInterval
	}
	return nil
}

// Runtime is the hosting wiring entry point. It should be attached to
// AccountUsageService, RateLimitService and SubscriptionService via
// SetHostingRuntime; when nil those services keep their existing behaviour.
type Runtime struct {
	qu Querier
}

// NewRuntime creates a hosting runtime bound to the given DB surface.
// *dbent.Client (raw driver surface) and *sql.DB both satisfy Querier.
func NewRuntime(q Querier) *Runtime {
	return &Runtime{qu: q}
}

// Querier is declared in repo.go; kept referenced here for godoc clarity.
var _ = context.Background
