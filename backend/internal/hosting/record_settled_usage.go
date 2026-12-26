package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SettledUsageResult reports canonical attribution separately from window proof.
// An assigned observation can have one or both windows pending.
type SettledUsageResult struct {
	Status        AttributionStatus
	CardID        int64
	PendingReason string
	FiveHour      SettledUsageWindow
	SevenDay      SettledUsageWindow
}

// SettledUsageWindow reports a verified stored window or why it was not proven.
// A zero value means the window was not inspected (attribution was pending).
type SettledUsageWindow struct {
	WindowID      int64
	PendingReason string
}

// RecordSettledUsage records a native billable log inserted by the caller in tx,
// or replays an existing observation by exact ID. The caller authorizes scope
// independently and owns commit and rollback. Use Read Committed so a waiter on
// the card lock sees a preceding writer's windows; roll back tx on error.
// This function neither admits requests nor selects a card. The zero frozen
// token denotes missing evidence, not permission to infer an assignment.
//
// When scope.SubscriptionID is nil (pure hosting), the native row must have
// subscription_id IS NULL AND billing_type = 2; attribution writes
// usage_at = frozen.AdmittedAt so cross-expiry settlements commit atomically
// as assigned, and missing 5h/7d windows are opened demand-driven as verified
// [frozen.AdmittedAt, +5h/+168h) rows.
func RecordSettledUsage(ctx context.Context, tx *sql.Tx, scope RequestWindowScope, usageLogID int64, frozen RequestAdmission) (SettledUsageResult, error) {
	if ctx == nil || tx == nil || usageLogID <= 0 || !scope.valid() {
		return SettledUsageResult{}, fmt.Errorf("%w: invalid settled usage input", ErrInvalidEvent)
	}
	hasToken := frozen != (RequestAdmission{})
	if hasToken && (!frozen.Valid() || frozen.UserID() != scope.UserID) {
		return SettledUsageResult{}, fmt.Errorf("%w: invalid frozen admission for settled usage scope", ErrInvalidEvent)
	}

	// Serialize observations of this exact log, including tokenless writers.
	// Never search by provider account, key, or an approximate timestamp.
	var nativeAt time.Time
	var err error
	if scope.SubscriptionID != nil {
		err = tx.QueryRowContext(ctx, `SELECT created_at FROM public.usage_logs
			WHERE id=$1 AND user_id=$2 AND subscription_id=$3 AND group_id=$4 FOR NO KEY UPDATE`,
			usageLogID, scope.UserID, *scope.SubscriptionID, scope.GroupID).Scan(&nativeAt)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT created_at FROM public.usage_logs
			WHERE id=$1 AND user_id=$2 AND group_id=$3 AND subscription_id IS NULL AND billing_type=$4 FOR NO KEY UPDATE`,
			usageLogID, scope.UserID, scope.GroupID, billingTypeHosting).Scan(&nativeAt)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return SettledUsageResult{}, fmt.Errorf("%w: native usage log not found in authorized scope", ErrInvalidEvent)
	}
	if err != nil {
		return SettledUsageResult{}, fmt.Errorf("hosting: read settled usage log: %w", err)
	}

	var card Card
	reason := "missing_frozen_admission"
	evidence := fmt.Sprintf("settled_usage:%d", usageLogID)
	if hasToken {
		card, err = lockSettledUsageCard(ctx, tx, scope.UserID, frozen.CardID())
		if err != nil {
			return SettledUsageResult{}, err
		}
		if err := ValidateCardInterval(card, frozen.AdmittedAt()); err != nil {
			return SettledUsageResult{}, fmt.Errorf("hosting: frozen admission outside confirmed card term: %w", err)
		}
		evidence = fmt.Sprintf("%s:card:%d", evidence, card.CardID)
		reason = ""
		if scope.SubscriptionID != nil && ValidateCardInterval(card, nativeAt) != nil {
			// The legacy subscription-scoped direct writer cannot create an
			// out-of-term assignment without usage_at.
			reason = "native_usage_outside_frozen_card_term"
		}
	}

	rt := NewRuntime(tx)
	stored, err := readSettledUsageAttribution(ctx, tx, usageLogID)
	if errors.Is(err, sql.ErrNoRows) {
		effectiveUsageAt := frozen.AdmittedAt()
		if reason == "" && hasToken && scope.SubscriptionID == nil {
			var alignReason string
			effectiveUsageAt, alignReason, err = resolveDemandDrivenUsageAt(ctx, rt, card, effectiveUsageAt)
			if err != nil {
				return SettledUsageResult{}, fmt.Errorf("hosting: resolve demand-driven window alignment: %w", err)
			}
			if alignReason != "" {
				// Fail closed rather than committing an orphaned assigned row
				// outside every window.
				reason = alignReason
			}
		}
		if reason != "" {
			err = rt.PendingAttribution(ctx, usageLogID, reason, evidence)
		} else {
			var assignedAt time.Time
			if err = tx.QueryRowContext(ctx, `SELECT transaction_timestamp()`).Scan(&assignedAt); err == nil {
				if scope.SubscriptionID == nil {
					err = rt.assignAttributionWithUsageAt(ctx, usageLogID, card, effectiveUsageAt, evidence, assignedAt)
				} else {
					err = rt.AssignAttribution(ctx, usageLogID, card, nativeAt, evidence, assignedAt)
				}
			}
		}
		if err != nil {
			return SettledUsageResult{}, fmt.Errorf("hosting: write settled usage attribution: %w", err)
		}
		stored, err = readSettledUsageAttribution(ctx, tx, usageLogID)
	}
	if err != nil {
		return SettledUsageResult{}, fmt.Errorf("hosting: read settled usage attribution: %w", err)
	}
	if stored.Status == AttrPending {
		// A later observation never promotes or rewrites a pending row.
		return stored, nil
	}
	if hasToken && stored.CardID != card.CardID {
		return SettledUsageResult{}, fmt.Errorf("%w: usage log %d is assigned to a different card", ErrAttributionConflict, usageLogID)
	}
	if !hasToken {
		card, err = lockSettledUsageCard(ctx, tx, scope.UserID, stored.CardID)
		if err != nil {
			return SettledUsageResult{}, fmt.Errorf("%w: verify canonical assignment for usage log %d: %w", ErrAttributionConflict, usageLogID, err)
		}
		evidence = fmt.Sprintf("%s:card:%d", evidence, card.CardID)
	}
	usageAt := nativeAt
	if scope.SubscriptionID == nil {
		var assignedTime sql.NullTime
		var storedEvidence string
		err := queryRow(ctx, tx, `SELECT t.usage_at, a.evidence_ref FROM public.usage_logs u`+assignedUsageJoin+`
			WHERE u.id=$1 AND a.card_id=$2`, []any{&assignedTime, &storedEvidence}, usageLogID, card.CardID)
		if err != nil {
			return SettledUsageResult{}, err
		}
		if !assignedTime.Valid || (hasToken && storedEvidence != evidence && storedEvidence != recordIntentEvidence(usageLogID, frozen)) {
			return SettledUsageResult{}, fmt.Errorf("%w: canonical assignment for usage log %d is outside the card term", ErrAttributionConflict, usageLogID)
		}
		usageAt = assignedTime.Time
		evidence = storedEvidence
	} else if ValidateCardInterval(card, nativeAt) != nil {
		var assignedAt sql.NullTime
		err := queryRow(ctx, tx, `SELECT t.usage_at, a.evidence_ref FROM public.usage_logs u`+assignedUsageJoin+`
			WHERE u.id=$1 AND a.card_id=$2`, []any{&assignedAt, &evidence}, usageLogID, card.CardID)
		if err != nil {
			return SettledUsageResult{}, err
		}
		if !assignedAt.Valid || !assignedAt.Time.Before(nativeAt) ||
			(hasToken && evidence != recordIntentEvidence(usageLogID, frozen)) {
			return SettledUsageResult{}, fmt.Errorf("%w: canonical assignment for usage log %d is outside the card term", ErrAttributionConflict, usageLogID)
		}
		usageAt = assignedAt.Time
	}

	for _, kind := range []WindowKind{Window5h, Window7d} {
		var w SettledUsageWindow
		if scope.SubscriptionID == nil {
			w, err = recordDemandDrivenWindow(ctx, rt, card, kind, usageAt, evidence)
		} else {
			w, err = recordSettledUsageWindow(ctx, rt, scope, card, kind, usageAt, evidence)
		}
		if err != nil {
			return SettledUsageResult{}, fmt.Errorf("hosting: observe settled usage %s window: %w", kind, err)
		}
		if kind == Window5h {
			stored.FiveHour = w
		} else {
			stored.SevenDay = w
		}
	}
	return stored, nil
}

func firstOverlappingWindow(ctx context.Context, rt *Runtime, cardID int64, kind WindowKind, start, end time.Time) (*CardWindow, error) {
	var w CardWindow
	var cap sql.NullFloat64
	err := queryRow(ctx, rt.qu, `SELECT `+windowColumns+` FROM hosting.card_window
		WHERE card_id=$1 AND window_kind=$2 AND starts_at<$3 AND ends_at>$4
		ORDER BY starts_at ASC LIMIT 1`,
		[]any{&w.WindowID, &w.CardID, &w.WindowKind, &w.StartsAt, &w.EndsAt, &cap, &w.CoverageStatus, &w.EvidenceRef},
		cardID, string(kind), end, start)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if cap.Valid {
		c := cap.Float64
		w.CapacityUSD = &c
	}
	return &w, nil
}

// resolveDemandDrivenUsageAt runs under the card row lock before writing an
// assigned attribution. When concurrent idle-card requests settle out of order
// (A admitted before B, B creates [B.admitted_at, +5h/+168h) first), it aligns
// A forward to the verified window's starts_at if that timestamp remains inside
// the card term and satisfies both window kinds. Unresolvable overlaps return a
// pending reason so the caller writes pending instead of an orphaned assignment.
func resolveDemandDrivenUsageAt(ctx context.Context, rt *Runtime, card Card, initialAt time.Time) (time.Time, string, error) {
	effectiveAt := initialAt
	const maxAlignments = 2
	alignedCount := 0
	for {
		restarted := false
		for _, kind := range []WindowKind{Window5h, Window7d} {
			existing, err := rt.WindowAtTime(ctx, card.CardID, kind, effectiveAt)
			if err == nil {
				if existing.CoverageStatus != CoverageVerified || existing.CapacityUSD == nil || *existing.CapacityUSD <= 0 ||
					!finiteWindowAmount(*existing.CapacityUSD) || existing.StartsAt.Before(card.EffectiveAt) ||
					strings.TrimSpace(existing.EvidenceRef) == "" {
					return effectiveAt, "window_changed", nil
				}
				continue
			}
			if !errors.Is(err, ErrNoWindow) {
				return effectiveAt, "", err
			}
			period, err := Period(kind)
			if err != nil {
				return effectiveAt, "", err
			}
			end := effectiveAt.Add(period)
			overlap, err := firstOverlappingWindow(ctx, rt, card.CardID, kind, effectiveAt, end)
			if err != nil {
				return effectiveAt, "", err
			}
			if overlap == nil {
				continue
			}
			aligned := overlap.StartsAt.Truncate(time.Microsecond)
			if alignedCount >= maxAlignments ||
				overlap.CoverageStatus != CoverageVerified || overlap.CapacityUSD == nil || *overlap.CapacityUSD <= 0 ||
				!finiteWindowAmount(*overlap.CapacityUSD) || strings.TrimSpace(overlap.EvidenceRef) == "" ||
				!aligned.After(effectiveAt) || !aligned.Before(end) ||
				ValidateCardInterval(card, aligned) != nil {
				return effectiveAt, "window_overlap", nil
			}
			effectiveAt = aligned
			alignedCount++
			restarted = true
			break
		}
		if !restarted {
			return effectiveAt, "", nil
		}
	}
}

// AlignDemandDrivenUsageAt runs under the caller's hosting.card FOR NO KEY UPDATE
// lock and returns the demand-driven effective usage_at timestamp aligned to
// any verified overlapping window. A non-empty pendingReason means alignment
// failed closed and the caller must roll back without assigning the row.
func (r *Runtime) AlignDemandDrivenUsageAt(ctx context.Context, card Card, initialUsageAt time.Time) (time.Time, string, error) {
	return resolveDemandDrivenUsageAt(ctx, r, card, initialUsageAt)
}

// EnsureDemandDrivenWindows verifies or opens covering verified 5h/7d windows
// for usageAt inside the caller's transaction holding the hosting.card
// FOR NO KEY UPDATE lock. The caller must have already persisted the assigned
// attribution row in the same transaction so coverage checks do not self-block
// on that pending row. A non-empty pendingReason means the caller must roll
// back so no orphaned assigned row is committed outside windows.
func (r *Runtime) EnsureDemandDrivenWindows(ctx context.Context, card Card, usageAt time.Time, evidence string) (string, error) {
	for _, kind := range []WindowKind{Window5h, Window7d} {
		w, err := recordDemandDrivenWindow(ctx, r, card, kind, usageAt, evidence)
		if err != nil {
			return "", err
		}
		if w.PendingReason != "" {
			return string(kind) + ":" + w.PendingReason, nil
		}
	}
	return "", nil
}

func recordDemandDrivenWindow(ctx context.Context, rt *Runtime, card Card, kind WindowKind, at time.Time, evidence string) (SettledUsageWindow, error) {
	existing, err := rt.WindowAtTime(ctx, card.CardID, kind, at)
	if err == nil {
		if existing.CoverageStatus != CoverageVerified || existing.CapacityUSD == nil || *existing.CapacityUSD <= 0 ||
			!finiteWindowAmount(*existing.CapacityUSD) || existing.StartsAt.Before(card.EffectiveAt) ||
			strings.TrimSpace(existing.EvidenceRef) == "" {
			return SettledUsageWindow{PendingReason: "window_changed"}, nil
		}
		return SettledUsageWindow{WindowID: existing.WindowID}, nil
	}
	if !errors.Is(err, ErrNoWindow) {
		return SettledUsageWindow{}, err
	}

	period, err := Period(kind)
	if err != nil {
		return SettledUsageWindow{}, err
	}
	start := at
	end := start.Add(period)
	if card.ExpiresAt == nil || !start.Before(*card.ExpiresAt) || start.Before(card.EffectiveAt) {
		return SettledUsageWindow{PendingReason: "window_outside_card_term"}, nil
	}
	var overlap bool
	if err := queryRow(ctx, rt.qu, `SELECT EXISTS (SELECT 1 FROM hosting.card_window
		WHERE card_id=$1 AND window_kind=$2 AND starts_at<$3 AND ends_at>$4)`,
		[]any{&overlap}, card.CardID, string(kind), end, start); err != nil {
		return SettledUsageWindow{}, err
	}
	if overlap {
		return SettledUsageWindow{PendingReason: "window_overlap"}, nil
	}
	capPtr, err := rt.CapacityForPlanWindow(ctx, card.PlanCode, start, kind)
	if errors.Is(err, ErrNoPolicy) {
		return SettledUsageWindow{PendingReason: "capacity_unverified"}, nil
	}
	if err != nil {
		return SettledUsageWindow{}, err
	}
	if capPtr == nil || *capPtr <= 0 || !finiteWindowAmount(*capPtr) {
		return SettledUsageWindow{PendingReason: "capacity_unverified"}, nil
	}
	checkEnd := end
	if card.ExpiresAt.Before(checkEnd) {
		checkEnd = *card.ExpiresAt
	}
	var complete bool
	if err := queryRow(ctx, rt.qu, `SELECT NOT EXISTS (
		SELECT 1 FROM (`+windowUsageRows("actual_cost", false, false)+`) AS w
		WHERE w.group_id IS NULL OR w.expires_at IS NULL OR NOT w.assigned
		   OR (w.card_id=$1::bigint AND (w.amount IS NULL OR w.amount<0
		       OR w.amount::text IN ('NaN','Infinity','-Infinity'))))`,
		[]any{&complete}, card.CardID, card.UserID, start, checkEnd); err != nil {
		return SettledUsageWindow{}, err
	}
	if !complete {
		return SettledUsageWindow{PendingReason: "usage_unverified"}, nil
	}
	var id int64
	err = queryRow(ctx, rt.qu, `INSERT INTO hosting.card_window
		(card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref)
		VALUES ($1,$2,$3,$4,$5,'verified',$6) ON CONFLICT DO NOTHING RETURNING window_id`,
		[]any{&id}, card.CardID, string(kind), start, end, *capPtr, evidence)
	if errors.Is(err, sql.ErrNoRows) {
		recheck, e2 := rt.WindowAtTime(ctx, card.CardID, kind, at)
		if e2 == nil && recheck.CoverageStatus == CoverageVerified && recheck.CapacityUSD != nil && *recheck.CapacityUSD > 0 {
			return SettledUsageWindow{WindowID: recheck.WindowID}, nil
		}
		return SettledUsageWindow{PendingReason: "window_changed"}, nil
	}
	return SettledUsageWindow{WindowID: id}, err
}

func lockSettledUsageCard(ctx context.Context, tx *sql.Tx, userID, cardID int64) (Card, error) {
	card, err := scanCard(tx.QueryRowContext(ctx, `SELECT `+cardColumns+` FROM hosting.card
		WHERE user_id=$1 AND card_id=$2 FOR NO KEY UPDATE`, userID, cardID))
	if errors.Is(err, sql.ErrNoRows) {
		return Card{}, ErrCardNotFound
	}
	if err != nil {
		return Card{}, fmt.Errorf("hosting: lock settled usage card: %w", err)
	}
	return card, nil
}

func readSettledUsageAttribution(ctx context.Context, tx *sql.Tx, usageLogID int64) (SettledUsageResult, error) {
	var stored SettledUsageResult
	var cardID sql.NullInt64
	var reason sql.NullString
	var assignedAt sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT status, card_id, pending_reason, assigned_at FROM hosting.usage_attribution
		WHERE usage_log_id=$1 FOR SHARE`, usageLogID).Scan(&stored.Status, &cardID, &reason, &assignedAt)
	if err != nil {
		return SettledUsageResult{}, err
	}
	switch {
	case stored.Status == AttrAssigned && cardID.Valid && cardID.Int64 > 0 && !reason.Valid && assignedAt.Valid:
		stored.CardID = cardID.Int64
	case stored.Status == AttrPending && !cardID.Valid && reason.Valid && reason.String != "" && !assignedAt.Valid:
		stored.PendingReason = reason.String
	default:
		return SettledUsageResult{}, fmt.Errorf("%w: invalid canonical attribution for usage log %d", ErrAttributionConflict, usageLogID)
	}
	return stored, nil
}

func recordSettledUsageWindow(ctx context.Context, rt *Runtime, scope RequestWindowScope, card Card, kind WindowKind, at time.Time, evidence string) (SettledUsageWindow, error) {
	// Reuse projection's boundary, overlap and policy checks without making
	// an admission decision. A missing or untrusted anchor stays pending.
	st, pending, err := rt.previewRequestWindow(ctx, scope, card, kind, at)
	if err != nil || pending != "" {
		return SettledUsageWindow{PendingReason: pending}, err
	}
	last, err := rt.LastWindowBefore(ctx, card.CardID, kind, at)
	if err != nil {
		return SettledUsageWindow{}, err
	}
	if last != nil && at.Before(last.EndsAt) {
		if last.CoverageStatus != CoverageVerified || last.CapacityUSD == nil || *last.CapacityUSD != *st.CapacityUSD ||
			!last.StartsAt.Equal(st.StartsAt) || !last.EndsAt.Equal(st.EndsAt) {
			return SettledUsageWindow{PendingReason: "window_changed"}, nil
		}
		return SettledUsageWindow{WindowID: last.WindowID}, nil
	}

	// Projection can skip cycles for a read. Do not persist a renewal across
	// such a gap without a verified boundary immediately preceding it.
	if (last == nil && !st.StartsAt.Equal(card.EffectiveAt)) ||
		(last != nil && !st.StartsAt.Equal(last.EndsAt)) {
		return SettledUsageWindow{PendingReason: "renewal_boundary_unverified"}, nil
	}

	// A stored window is card-wide, unlike the scoped projection. Prove native
	// coverage across this user's entire candidate before persisting it. An
	// eligible assignment to another card proves coverage, not spend here.
	end := st.EndsAt
	if card.ExpiresAt.Before(end) {
		end = *card.ExpiresAt
	}
	var complete bool
	err = queryRow(ctx, rt.qu, `SELECT NOT EXISTS (
		SELECT 1 FROM (`+windowUsageRows("actual_cost", false, false)+`) AS w
		WHERE w.subscription_id IS NULL OR w.group_id IS NULL OR w.expires_at IS NULL OR NOT w.assigned
		   OR (w.card_id=$1::bigint AND (w.amount IS NULL OR w.amount<0
		       OR w.amount::text IN ('NaN','Infinity','-Infinity'))))`,
		[]any{&complete}, card.CardID, card.UserID, st.StartsAt, end)
	if err != nil {
		return SettledUsageWindow{}, err
	}
	if !complete {
		return SettledUsageWindow{PendingReason: "usage_unverified"}, nil
	}
	// Cooperating writers hold the card lock. If another writer wins a
	// database uniqueness or exclusion race, preserve the assignment and
	// leave the window pending instead of aborting the caller's transaction.
	var id int64
	err = queryRow(ctx, rt.qu, `INSERT INTO hosting.card_window
		(card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref)
		VALUES ($1,$2,$3,$4,$5,'verified',$6) ON CONFLICT DO NOTHING RETURNING window_id`,
		[]any{&id}, card.CardID, string(kind), st.StartsAt, st.EndsAt, st.CapacityUSD, evidence)
	if errors.Is(err, sql.ErrNoRows) {
		return SettledUsageWindow{PendingReason: "window_changed"}, nil
	}
	return SettledUsageWindow{WindowID: id}, err
}
