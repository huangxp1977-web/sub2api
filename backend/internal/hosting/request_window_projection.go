package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// RequestWindowScope is an authenticated hosting scope, not a Key identity.
// Pure hosting requests set SubscriptionID to nil; legacy subscription-scoped
// callers may supply a positive SubscriptionID.
type RequestWindowScope struct {
	UserID         int64
	SubscriptionID *int64
	GroupID        int64
}

func (s RequestWindowScope) valid() bool {
	return s.UserID > 0 && s.GroupID > 0 && (s.SubscriptionID == nil || *s.SubscriptionID > 0)
}

type RequestWindowStatus string

const (
	RequestWindowReady   RequestWindowStatus = "ready"
	RequestWindowPending RequestWindowStatus = "pending"
	RequestWindowBlocked RequestWindowStatus = "blocked"
)

// RequestWindowDecision describes one card in a single read snapshot. Unknown
// windows are nil, with a reason, rather than reporting zero spend. Pending
// takes precedence over quota exhaustion when the other window is unknown;
// Blocked still reports any independently proven exhaustion.
type RequestWindowDecision struct {
	Status         RequestWindowStatus
	CardID         int64
	ExpiresAt      *time.Time
	Expired        bool
	FiveHour       *WindowState
	SevenDay       *WindowState
	Blocked        []BlockReason
	PendingReasons []string
}

// PreviewRequestWindows evaluates an explicitly chosen business card without
// persisting a window or changing the current card (spec 597 §§3.1 and 6.3).
// It checks card ownership but trusts the caller to authorize the exact tuple
// and its use with this card: the hosting tables do not bind cards to groups
// or subscriptions. Ready means both balances are positive in this snapshot;
// it is neither a reservation nor an operational release to dispatch.
func (r *Runtime) PreviewRequestWindows(ctx context.Context, scope RequestWindowScope, cardID int64, observedAt time.Time) (RequestWindowDecision, error) {
	if ctx == nil || !scope.valid() || cardID <= 0 || observedAt.IsZero() {
		return RequestWindowDecision{}, fmt.Errorf("%w: invalid request window preview input", ErrInvalidEvent)
	}
	if r == nil {
		return RequestWindowDecision{}, errors.New("hosting: request window preview database unavailable")
	}
	db, ok := r.qu.(requestAdmissionDB)
	if !ok || db == (*sql.DB)(nil) {
		return RequestWindowDecision{}, errors.New("hosting: request window preview requires a transaction-capable database")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return RequestWindowDecision{}, fmt.Errorf("hosting: begin request window preview: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	decision, err := previewRequestWindows(ctx, tx, scope, cardID, observedAt)
	if err != nil {
		return RequestWindowDecision{}, fmt.Errorf("hosting: read request window preview: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return RequestWindowDecision{}, fmt.Errorf("hosting: finish request window preview: %w", err)
	}
	return decision, nil
}

func previewRequestWindows(ctx context.Context, tx *sql.Tx, scope RequestWindowScope, cardID int64, observedAt time.Time) (RequestWindowDecision, error) {
	card, err := scanCard(tx.QueryRowContext(ctx, `SELECT `+cardColumns+` FROM hosting.card WHERE user_id=$1 AND card_id=$2`, scope.UserID, cardID))
	if errors.Is(err, sql.ErrNoRows) {
		return RequestWindowDecision{Status: RequestWindowBlocked, Blocked: []BlockReason{BlockCardNotFound}}, nil
	}
	if err != nil {
		return RequestWindowDecision{}, err
	}
	decision := RequestWindowDecision{Status: RequestWindowReady, CardID: card.CardID, ExpiresAt: card.ExpiresAt}
	expired, pending := cardTerm(card, observedAt)
	if pending != "" {
		decision.Status = RequestWindowPending
		decision.PendingReasons = []string{pending}
		return decision, nil
	}
	if expired {
		decision.Status = RequestWindowBlocked
		decision.Expired = true
		decision.Blocked = []BlockReason{BlockExpired}
		return decision, nil
	}

	reader := NewRuntime(tx)
	for _, kind := range []WindowKind{Window5h, Window7d} {
		st, pending, err := reader.previewRequestWindow(ctx, scope, card, kind, observedAt)
		if err != nil {
			return RequestWindowDecision{}, err
		}
		if pending != "" {
			decision.PendingReasons = append(decision.PendingReasons, string(kind)+":"+pending)
			continue
		}
		if kind == Window5h {
			decision.FiveHour = st
		} else {
			decision.SevenDay = st
		}
		if st.RemainingUSD <= 0 {
			decision.Blocked = append(decision.Blocked, BlockReason(kind+"_exhausted"))
		}
	}
	switch {
	case len(decision.PendingReasons) != 0:
		decision.Status = RequestWindowPending
	case len(decision.Blocked) != 0:
		decision.Status = RequestWindowBlocked
	}
	return decision, nil
}

func (r *Runtime) previewRequestWindow(ctx context.Context, scope RequestWindowScope, card Card, kind WindowKind, observedAt time.Time) (*WindowState, string, error) {
	// Truncate for the SQL comparison so a sub-microsecond observation just
	// before a stored boundary cannot round forward into a later row.
	last, err := r.LastWindowBefore(ctx, card.CardID, kind, observedAt.Truncate(time.Microsecond))
	if err != nil {
		return nil, "", err
	}
	var w CardWindow
	var priorID int64
	var checkFrom time.Time
	if last != nil {
		// Do not skip an unverified row to reach a previously trusted anchor.
		if last.CoverageStatus != CoverageVerified || strings.TrimSpace(last.EvidenceRef) == "" ||
			last.StartsAt.Before(card.EffectiveAt) || !last.EndsAt.After(last.StartsAt) ||
			last.CapacityUSD == nil || *last.CapacityUSD <= 0 || !finiteWindowAmount(*last.CapacityUSD) {
			return nil, "untrusted_window_boundary", nil
		}
		priorID, checkFrom = last.WindowID, last.StartsAt
		if observedAt.Before(last.EndsAt) {
			w = *last
		}
	}
	if w.WindowID == 0 {
		anchor := card.EffectiveAt
		if last != nil {
			anchor = last.EndsAt
		} else if anchor.IsZero() || strings.TrimSpace(card.EvidenceRef) == "" {
			return nil, "untrusted_card_boundary", nil
		}
		period, err := Period(kind)
		if err != nil {
			return nil, "", err
		}
		elapsed := observedAt.Sub(anchor)
		start := anchor.Add(elapsed / period * period)
		end := start.Add(period)
		if elapsed < 0 || start.After(observedAt) || !observedAt.Before(end) {
			return nil, "untrusted_window_boundary", nil
		}
		w = CardWindow{CardID: card.CardID, WindowKind: kind, StartsAt: start, EndsAt: end}
		if last == nil {
			checkFrom = start
		}
	}

	// Check the entire candidate, not just the instant observed. If extending
	// a predecessor, also prove that its interval was not in conflict.
	var overlap bool
	err = queryRow(ctx, r.qu, `SELECT EXISTS (SELECT 1 FROM hosting.card_window
		WHERE card_id=$1 AND window_kind=$2 AND starts_at<$3 AND ends_at>$4 AND window_id<>$5)`,
		[]any{&overlap}, card.CardID, string(kind), w.EndsAt, checkFrom, priorID)
	if err != nil {
		return nil, "", err
	}
	if overlap {
		return nil, "window_overlap", nil
	}
	if w.WindowID == 0 {
		capacity, err := verifiedWindowCapacity(ctx, r, card.PlanCode, kind, w.StartsAt, observedAt)
		if errors.Is(err, ErrNoPolicy) {
			return nil, "capacity_unverified", nil
		}
		if err != nil {
			return nil, "", err
		}
		w.CapacityUSD = &capacity
	}
	return r.scopedRequestWindowState(ctx, scope, card, w)
}

func (r *Runtime) scopedRequestWindowState(ctx context.Context, scope RequestWindowScope, card Card, w CardWindow) (*WindowState, string, error) {
	// Keep the cycle end in the result, but only inspect usage in the card term.
	end := w.EndsAt
	if card.ExpiresAt.Before(end) {
		end = *card.ExpiresAt
	}
	var capacity, used, remaining float64
	var complete bool
	// One concrete mismatch excludes a same-user row even if its other scope
	// dimension is NULL. Otherwise both dimensions and a valid assigned card
	// are required. Another eligible card proves coverage, not this card's spend.
	// Compare amounts as PostgreSQL numerics before scanning the display values
	// into floats, so a small positive remainder cannot be rounded into zero.
	err := queryRow(ctx, r.qu, `WITH usage AS (
		SELECT COALESCE(SUM(w.amount) FILTER (WHERE w.card_id=$1::bigint AND w.assigned AND w.subscription_id IS NOT DISTINCT FROM $5::bigint AND w.group_id=$6::bigint), 0) AS used,
		       COALESCE(bool_and(($5::bigint IS NULL OR w.subscription_id IS NOT NULL) AND w.group_id IS NOT NULL
		                         AND w.expires_at IS NOT NULL AND w.assigned
		                         AND (w.card_id<>$1::bigint OR w.amount IS NOT NULL)), true) AS complete
		FROM (`+windowUsageRows("actual_cost", true, false)+`) AS w
	), quota AS (
		SELECT CASE WHEN $7::bigint=0 THEN $8::numeric(20,10)
		            ELSE (SELECT capacity_usd FROM hosting.card_window WHERE window_id=$7) END AS capacity
	)
	SELECT capacity, used, GREATEST(capacity-used, 0), complete FROM usage CROSS JOIN quota`,
		[]any{&capacity, &used, &remaining, &complete}, card.CardID, scope.UserID, w.StartsAt, end,
		scope.SubscriptionID, scope.GroupID, w.WindowID, *w.CapacityUSD)
	if err != nil {
		return nil, "", err
	}
	if !complete || !finiteWindowAmount(used) || used < 0 || !finiteWindowAmount(remaining) {
		return nil, "usage_unverified", nil
	}
	// Verified describes this snapshot only, including a successful empty scan.
	return &WindowState{Kind: w.WindowKind, StartsAt: w.StartsAt, EndsAt: w.EndsAt,
		CapacityUSD: &capacity, UsedUSD: used, RemainingUSD: remaining, Coverage: CoverageVerified}, "", nil
}
