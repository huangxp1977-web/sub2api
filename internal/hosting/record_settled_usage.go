package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
func RecordSettledUsage(ctx context.Context, tx *sql.Tx, scope RequestWindowScope, usageLogID int64, frozen RequestAdmission) (SettledUsageResult, error) {
	if ctx == nil || tx == nil || usageLogID <= 0 || scope.UserID <= 0 || scope.SubscriptionID <= 0 || scope.GroupID <= 0 {
		return SettledUsageResult{}, fmt.Errorf("%w: invalid settled usage input", ErrInvalidEvent)
	}
	hasToken := frozen != (RequestAdmission{})
	if hasToken && (!frozen.Valid() || frozen.UserID() != scope.UserID) {
		return SettledUsageResult{}, fmt.Errorf("%w: invalid frozen admission for settled usage scope", ErrInvalidEvent)
	}

	// Serialize observations of this exact log, including tokenless writers.
	// Never search by provider account, key, or an approximate timestamp.
	var nativeAt time.Time
	err := tx.QueryRowContext(ctx, `SELECT created_at FROM public.usage_logs
		WHERE id=$1 AND user_id=$2 AND subscription_id=$3 AND group_id=$4 FOR NO KEY UPDATE`,
		usageLogID, scope.UserID, scope.SubscriptionID, scope.GroupID).Scan(&nativeAt)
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
		if ValidateCardInterval(card, nativeAt) != nil {
			// This direct writer cannot create an out-of-term assignment.
			// Only exact-ID recovery can promote a cross-expiry checkpoint.
			reason = "native_usage_outside_frozen_card_term"
		}
	}

	rt := NewRuntime(tx)
	stored, err := readSettledUsageAttribution(ctx, tx, usageLogID)
	if errors.Is(err, sql.ErrNoRows) {
		if reason != "" {
			err = rt.PendingAttribution(ctx, usageLogID, reason, evidence)
		} else {
			var assignedAt time.Time
			if err = tx.QueryRowContext(ctx, `SELECT transaction_timestamp()`).Scan(&assignedAt); err == nil {
				err = rt.AssignAttribution(ctx, usageLogID, card, nativeAt, evidence, assignedAt)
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
	if ValidateCardInterval(card, nativeAt) != nil {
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
		w, err := recordSettledUsageWindow(ctx, rt, scope, card, kind, usageAt, evidence)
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
