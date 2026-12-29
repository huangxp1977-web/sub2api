package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// AmountField is the one amount口径 used for both capacity and used
// (spec 593 9.2.3). The live deployment settles on actual_cost: reader380.sql
// and the seven runtime records use actual_cost; windows capacity_usd is the
// site-published standard and used = SUM(same field). Keep as a variable so
// a validated switch to total_cost is a one-line change, never silent.
var AmountField = "actual_cost"

// CheckAdmission runs the pre-request per-card gate used by online and DR
// paths (spec 593 6.3): the card must be valid and BOTH windows must have
// balance (remaining > 0). A missing or pending window, or unverified
// capacity, denies the next request (never treats missing as zero).
func (r *Runtime) CheckAdmission(ctx context.Context, cardID int64, now time.Time) (Admission, error) {
	card, err := r.CardByID(ctx, cardID)
	if err != nil {
		if errors.Is(err, ErrCardNotFound) {
			return Admission{CardID: cardID, Allowed: false, Blocked: []BlockReason{BlockCardNotFound}}, nil
		}
		return Admission{}, err
	}
	return r.checkCardAdmission(ctx, card, now)
}

// cardTerm distinguishes proven expiry from a term that is not usable yet.
func cardTerm(card Card, now time.Time) (expired bool, pending string) {
	switch {
	case now.Before(card.EffectiveAt):
		return false, "card:not_yet_effective"
	case card.ExpiresAt == nil:
		return false, "card:expiry_unproven"
	default:
		return !now.Before(*card.ExpiresAt), ""
	}
}

func (r *Runtime) checkCardAdmission(ctx context.Context, card Card, now time.Time) (Admission, error) {
	expired, pending := cardTerm(card, now)
	a := Admission{CardID: card.CardID, ExpiresAt: card.ExpiresAt, Expired: expired}
	if pending != "" {
		a.PendingReasons = []string{pending}
		return a, nil
	}
	if expired {
		a.Blocked = []BlockReason{BlockExpired}
		return a, nil
	}
	// Both windows evaluated independently; a pending window is not exhausted.
	for _, kind := range []WindowKind{Window5h, Window7d} {
		st, err := r.windowState(ctx, card, kind, now)
		if err != nil {
			return Admission{}, err
		}
		if st == nil {
			vst, pendingReason, err := r.virtualWindowState(ctx, card, kind, now)
			if err != nil {
				return Admission{}, err
			}
			if pendingReason != "" {
				a.PendingReasons = append(a.PendingReasons, string(kind)+":"+pendingReason)
				continue
			}
			st = vst
		}
		switch kind {
		case Window5h:
			a.FiveHour = st
		case Window7d:
			a.SevenDay = st
		}
		if st.Pending {
			a.PendingReasons = append(a.PendingReasons, string(kind)+":capacity_pending")
			continue
		}
		if st.RemainingUSD <= 0 {
			a.Blocked = append(a.Blocked, BlockReason(kind+"_exhausted"))
		}
	}
	a.Allowed = len(a.Blocked) == 0 && len(a.PendingReasons) == 0
	return a, nil
}

// knownCardCumulative carries same-snapshot cumulative evidence already computed
// by cardCumulativeEvidence inside a read-only REPEATABLE READ transaction so
// virtualWindowState can avoid repeating the identical full-term unassigned scan.
type knownCardCumulative struct {
	valid    bool
	reqs     int64
	complete bool
}

type policyCapacityResolver func(ctx context.Context, planCode *string, startsAt time.Time, kind WindowKind) (*float64, error)

// virtualWindowState implements demand-driven (1A) admission for an idle card
// with no active window of kind covering now. It never writes to the database;
// any gap, untrusted predecessor, or missing/invalid policy fails closed.
func (r *Runtime) virtualWindowState(ctx context.Context, card Card, kind WindowKind, now time.Time) (*WindowState, string, error) {
	return r.virtualWindowStateWithHints(ctx, card, kind, now, knownCardCumulative{}, nil)
}

func (r *Runtime) virtualWindowStateWithHints(
	ctx context.Context,
	card Card,
	kind WindowKind,
	now time.Time,
	cum knownCardCumulative,
	resolveCap policyCapacityResolver,
) (*WindowState, string, error) {
	last, err := r.LastWindowBefore(ctx, card.CardID, kind, now.Truncate(time.Microsecond))
	if err != nil {
		return nil, "", err
	}
	if last != nil && (last.CoverageStatus != CoverageVerified || strings.TrimSpace(last.EvidenceRef) == "" ||
		last.StartsAt.Before(card.EffectiveAt) || last.CapacityUSD == nil || *last.CapacityUSD <= 0 ||
		!finiteWindowAmount(*last.CapacityUSD)) {
		return nil, "window_missing", nil
	}
	var hasGap bool
	if cum.valid {
		if !cum.complete {
			hasGap = true
		} else if cum.reqs > 0 {
			hasGap, err = r.hasUncoveredAssignedRows(ctx, card, kind)
			if err != nil {
				return nil, "", err
			}
		}
	} else {
		hasGap, err = r.hasVirtualWindowGap(ctx, card, kind, last)
		if err != nil {
			return nil, "", err
		}
	}
	if hasGap {
		return nil, "window_missing", nil
	}
	var capPtr *float64
	if resolveCap != nil {
		capPtr, err = resolveCap(ctx, card.PlanCode, now, kind)
	} else {
		capPtr, err = r.CapacityForPlanWindow(ctx, card.PlanCode, now, kind)
	}
	if errors.Is(err, ErrNoPolicy) {
		return nil, "policy_missing", nil
	}
	if err != nil {
		return nil, "", err
	}
	if capPtr == nil || *capPtr <= 0 || !finiteWindowAmount(*capPtr) {
		return nil, "policy_missing", nil
	}
	capVal := *capPtr
	return &WindowState{
		Kind:         kind,
		CapacityUSD:  &capVal,
		UsedUSD:      0,
		RemainingUSD: capVal,
		Coverage:     CoverageVerified,
		Pending:      false,
	}, "", nil
}

// hasVirtualWindowGap checks whether any hosting-scoped unassigned/pending row
// exists in the card term, or any already-assigned row on this card within the
// card term is not covered by any verified hosting.card_window of kind.
func (r *Runtime) hasVirtualWindowGap(ctx context.Context, card Card, kind WindowKind, last *CardWindow) (bool, error) {
	if card.ExpiresAt == nil {
		return true, nil
	}
	var unassigned bool
	if err := queryRow(ctx, r.qu, `SELECT $1::bigint IS NOT NULL AND EXISTS (
		SELECT 1 FROM (`+windowUsageRows(AmountField, false, false)+`) AS w
		WHERE NOT w.assigned
	)`, []any{&unassigned}, card.CardID, card.UserID, card.EffectiveAt, *card.ExpiresAt); err != nil || unassigned {
		return unassigned, err
	}
	return r.hasUncoveredAssignedRows(ctx, card, kind)
}

func (r *Runtime) hasUncoveredAssignedRows(ctx context.Context, card Card, kind WindowKind) (bool, error) {
	if card.ExpiresAt == nil {
		return true, nil
	}
	var uncoveredAssigned bool
	err := queryRow(ctx, r.qu, `SELECT EXISTS (
		SELECT 1
		FROM public.usage_logs u
		JOIN hosting.usage_attribution a ON a.usage_log_id=u.id AND a.status='assigned'
		JOIN hosting.card c ON c.card_id=a.card_id AND c.user_id=u.user_id`+recordEvidenceJoin("a.evidence_ref")+`
		CROSS JOIN LATERAL (SELECT `+assignedUsageTime("a.evidence_ref", "a.usage_at")+` AS usage_at) t
		WHERE a.card_id=$1::bigint AND u.user_id=$2::bigint
			AND t.usage_at IS NOT NULL
			AND t.usage_at>=$3::timestamptz AND t.usage_at<$4::timestamptz
			AND NOT EXISTS (
				SELECT 1 FROM hosting.card_window cw
				WHERE cw.card_id=$1::bigint AND cw.window_kind=$5
					AND cw.coverage_status='verified'
					AND cw.starts_at<=t.usage_at AND cw.ends_at>t.usage_at
			)
	)`, []any{&uncoveredAssigned}, card.CardID, card.UserID, card.EffectiveAt, *card.ExpiresAt, string(kind))
	return uncoveredAssigned, err
}

// WindowState computes the live state of one kind. nil, nil means no current
// window (missing, not exhausted). Pending rows retain their audit amounts
// but do not expose a usable remaining balance.
func (r *Runtime) WindowState(ctx context.Context, cardID int64, kind WindowKind, now time.Time) (*WindowState, error) {
	card, err := r.CardByID(ctx, cardID)
	if errors.Is(err, ErrCardNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return r.windowState(ctx, card, kind, now)
}

func (r *Runtime) windowState(ctx context.Context, card Card, kind WindowKind, now time.Time) (*WindowState, error) {
	w, err := r.WindowAtTime(ctx, card.CardID, kind, now)
	if errors.Is(err, ErrNoWindow) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	used, coverageComplete, err := r.windowUsageEvidence(ctx, card, w, AmountField)
	if err != nil {
		return nil, err
	}
	st := &WindowState{
		Kind:        kind,
		StartsAt:    w.StartsAt,
		EndsAt:      w.EndsAt,
		CapacityUSD: w.CapacityUSD,
		UsedUSD:     used,
		Coverage:    w.CoverageStatus,
		Pending:     true,
	}
	expired, termPending := cardTerm(card, now)
	if expired || termPending != "" || w.StartsAt.Before(card.EffectiveAt) ||
		w.CoverageStatus != CoverageVerified || strings.TrimSpace(w.EvidenceRef) == "" ||
		w.CapacityUSD == nil || *w.CapacityUSD <= 0 || !finiteWindowAmount(*w.CapacityUSD) ||
		!coverageComplete || !finiteWindowAmount(used) {
		return st, nil
	}
	remaining := *w.CapacityUSD - used
	if finiteWindowAmount(remaining) {
		st.Pending = false
		st.RemainingUSD = math.Max(remaining, 0)
	}
	return st, nil
}

func finiteWindowAmount(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// Read the amount and coverage from the same statement snapshot so that an
// attribution arriving between reads can't prove coverage without its cost.
// Logs assigned to another eligible card of this user count for coverage,
// but only this card's assigned source logs contribute to its used amount.
func (r *Runtime) windowUsageEvidence(ctx context.Context, card Card, w CardWindow, amountField string) (float64, bool, error) {
	if amountField != "actual_cost" && amountField != "total_cost" {
		return 0, false, fmt.Errorf("hosting window used: invalid amount field %q", amountField)
	}
	var used float64
	var coverageComplete bool
	err := queryRow(ctx, r.qu, `SELECT COALESCE(SUM(w.amount) FILTER (WHERE w.card_id=$1::bigint AND w.assigned), 0),
		COALESCE(bool_and(w.assigned), true)
		FROM (`+windowUsageRows(amountField, false, false)+`) AS w`,
		[]any{&used, &coverageComplete}, card.CardID, card.UserID, w.StartsAt, w.EndsAt)
	return used, coverageComplete, err
}

// CardState bundles one card with its live windows and term for display.
type CardState struct {
	Card         Card         `json:"card"`
	FiveHour     *WindowState `json:"five_hour,omitempty"`
	SevenDay     *WindowState `json:"seven_day,omitempty"`
	MissingKinds []WindowKind `json:"missing_kinds,omitempty"`
	Active       bool         `json:"active"`
	Expired      bool         `json:"expired"`
	ExpiresAt    *time.Time   `json:"expires_at,omitempty"`
}

// ListUserCards returns every card of the user (zero-usage cards included,
// spec 593 6.1) with the current 5h/7d state. Tenant isolation is enforced
// by the user_id filter only.
func (r *Runtime) ListUserCards(ctx context.Context, userID int64, now time.Time) ([]CardState, error) {
	cards, err := r.ListCards(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]CardState, 0, len(cards))
	for _, c := range cards {
		cs := CardState{Card: c}
		if c.ExpiresAt != nil {
			e := *c.ExpiresAt
			cs.ExpiresAt = &e
		}
		expired, pending := cardTerm(c, now)
		cs.Expired = expired
		cs.Active = !expired && pending == ""
		for _, kind := range []WindowKind{Window5h, Window7d} {
			st, err := r.windowState(ctx, c, kind, now)
			if err != nil {
				return nil, err
			}
			if st == nil {
				cs.MissingKinds = append(cs.MissingKinds, kind)
				continue
			}
			switch kind {
			case Window5h:
				cs.FiveHour = st
			case Window7d:
				cs.SevenDay = st
			}
		}
		out = append(out, cs)
	}
	return out, nil
}

// PendingSummary lists pending attributions for a user with the pending
// reason and the usage time, so pending is never presented as zero usage.
func (r *Runtime) PendingSummary(ctx context.Context, userID int64) ([]PendingEntry, error) {
	rows, err := r.qu.QueryContext(ctx, `SELECT a.usage_log_id, u.created_at, a.pending_reason, a.evidence_ref
		FROM hosting.usage_attribution a JOIN public.usage_logs u ON u.id=a.usage_log_id
		WHERE u.user_id=$1 AND a.status='pending' ORDER BY u.created_at, a.usage_log_id`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PendingEntry
	for rows.Next() {
		var p PendingEntry
		if err := rows.Scan(&p.UsageLogID, &p.CreatedAt, &p.Reason, &p.EvidenceRef); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PendingEntry is one pending attribution line for display.
type PendingEntry struct {
	UsageLogID  int64     `json:"usage_log_id"`
	CreatedAt   time.Time `json:"created_at"`
	Reason      string    `json:"reason"`
	EvidenceRef string    `json:"evidence_ref"`
}

// CurrentCard returns the user's current card (is_current), fallback to the
// first valid card when none flagged (spec 594 2.1 allows no current card).
func (r *Runtime) CurrentCard(ctx context.Context, userID int64, now time.Time) (*Card, error) {
	rows, err := r.qu.QueryContext(ctx, `SELECT `+cardColumns+` FROM hosting.card WHERE user_id=$1 AND is_current=true ORDER BY card_id LIMIT 1`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, err
		}
		return &c, nil
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// No current flag: first not-yet-expired card by ordinal.
	cards, err := r.ListCards(ctx, userID)
	if err != nil {
		return nil, err
	}
	for i := range cards {
		if cards[i].ExpiresAt != nil && now.Before(*cards[i].ExpiresAt) {
			return &cards[i], nil
		}
	}
	return nil, ErrCardNotFound
}

// ResolveUsageCard maps a usage log to its business card when a stable
// attribution exists. account_exec mapping is refused here: execution
// accounts must be resolved by explicit evidence, not guessed (spec 593 9.2).
func (r *Runtime) ResolveUsageCard(ctx context.Context, usageLogID int64) (*Card, time.Time, error) {
	cardID, createdAt, err := r.AttributionForLog(ctx, usageLogID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, time.Time{}, fmt.Errorf("%w: usage_log_id=%d", ErrCardNotFound, usageLogID)
		}
		return nil, time.Time{}, err
	}
	card, err := r.CardByID(ctx, cardID)
	if err != nil {
		return nil, time.Time{}, err
	}
	return &card, createdAt, nil
}
