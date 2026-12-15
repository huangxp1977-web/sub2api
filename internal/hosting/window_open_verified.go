package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type windowOpenVerifiedResult struct {
	Status   windowEvidenceStatus
	WindowID int64
	Created  bool
}

// openVerifiedCurrentWindow persists one independently proven boundary pair.
// Only trusted server code may supply the business IDs and evidence. Neither
// an existing row nor this function proves where the external evidence came from.
// A replay never rewrites the row, but still checks live native coverage before
// returning it as trusted. Pending is a no-write result, not a stored status.
func openVerifiedCurrentWindow(ctx context.Context, db *sql.DB, userID, cardID int64, kind WindowKind, bounds windowEvidenceBounds, evidenceRef string) (windowOpenVerifiedResult, error) {
	start, end := bounds.StartsAt, bounds.EndsAt
	if db == nil || userID <= 0 || cardID <= 0 || strings.TrimSpace(evidenceRef) == "" ||
		(kind != Window5h && kind != Window7d) || start.IsZero() || end.IsZero() || !start.Before(end) ||
		start.Nanosecond()%1000 != 0 || end.Nanosecond()%1000 != 0 {
		return windowOpenVerifiedResult{}, fmt.Errorf("%w: invalid verified window input or inexact PostgreSQL bounds", ErrInvalidEvent)
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return windowOpenVerifiedResult{}, err
	}
	defer tx.Rollback()

	// Unlike row locks, these locks also protect the empty native range and
	// missing attribution rows from concurrent inserts. Serialize window DML
	// as well, including legacy writers that do not take a per-card lock.
	// Intentionally coarse for this isolated path; readers remain unblocked.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE public.usage_logs, hosting.usage_attribution, hosting.card IN SHARE MODE`); err != nil {
		return windowOpenVerifiedResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `LOCK TABLE hosting.card_window IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return windowOpenVerifiedResult{}, err
	}

	card, err := scanCard(tx.QueryRowContext(ctx, `SELECT `+cardColumns+` FROM hosting.card WHERE user_id=$1 AND card_id=$2`, userID, cardID))
	if errors.Is(err, sql.ErrNoRows) {
		return windowOpenVerifiedResult{}, ErrCardNotFound
	}
	if err != nil {
		return windowOpenVerifiedResult{}, err
	}
	var observedAt time.Time
	if err := queryRow(ctx, tx, `SELECT clock_timestamp()`, []any{&observedAt}); err != nil {
		return windowOpenVerifiedResult{}, err
	}
	if err := ValidateCardInterval(card, observedAt); err != nil {
		return windowOpenVerifiedResult{}, err
	}
	// Card expiry limits observation and window start, not the proven window end.
	if observedAt.Before(start) || !observedAt.Before(end) || start.Before(card.EffectiveAt) || !start.Before(*card.ExpiresAt) {
		return windowOpenVerifiedResult{}, fmt.Errorf("%w: bounds must cover the DB observation and start within the card term", ErrInvalidEvent)
	}

	pending := windowOpenVerifiedResult{Status: windowEvidencePending}
	rt := NewRuntime(tx)
	// Check the entire interval, not just rows covering observedAt. Even an
	// overlap with a past or future window must leave the original row alone.
	w, err := scanWindow(tx.QueryRowContext(ctx, `SELECT `+windowColumns+` FROM hosting.card_window
		WHERE card_id=$1 AND window_kind=$2 AND starts_at<$3 AND ends_at>$4 LIMIT 1`, cardID, string(kind), end, start))
	existing := err == nil
	switch {
	case existing:
		if !start.Equal(w.StartsAt) || !end.Equal(w.EndsAt) || w.CoverageStatus != CoverageVerified || w.EvidenceRef != evidenceRef {
			return pending, nil
		}
	case errors.Is(err, sql.ErrNoRows):
		capacity, err := verifiedWindowCapacity(ctx, rt, card.PlanCode, kind, start, observedAt)
		if errors.Is(err, ErrNoPolicy) {
			return pending, nil
		}
		if err != nil {
			return windowOpenVerifiedResult{}, err
		}
		w = CardWindow{CardID: cardID, WindowKind: kind, StartsAt: start, EndsAt: end,
			CapacityUSD: &capacity, CoverageStatus: CoverageVerified, EvidenceRef: evidenceRef}
	default:
		return windowOpenVerifiedResult{}, err
	}

	// Use the same source, half-open interval and amount field as the reader.
	// An empty successful source scan is evidence for zero at this snapshot,
	// not a claim about delayed usage arriving after this transaction.
	used, complete, err := rt.windowUsageEvidence(ctx, card, w, AmountField)
	if err != nil {
		return windowOpenVerifiedResult{}, err
	}
	if !complete || !finiteWindowAmount(used) || used < 0 || w.CapacityUSD == nil ||
		*w.CapacityUSD <= 0 || !finiteWindowAmount(*w.CapacityUSD) || !finiteWindowAmount(*w.CapacityUSD-used) {
		return pending, nil
	}
	if !existing {
		w.WindowID, err = rt.InsertWindow(ctx, w)
		if err != nil {
			return windowOpenVerifiedResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return windowOpenVerifiedResult{}, err
	}
	return windowOpenVerifiedResult{Status: windowEvidenceTrusted, WindowID: w.WindowID, Created: !existing}, nil
}

// verifiedWindowCapacity considers releases visible at the transaction snapshot
// and published by the DB observation. Applicability is by window start, not
// observation time; a tie is not resolved by list order.
func verifiedWindowCapacity(ctx context.Context, rt *Runtime, plan *string, kind WindowKind, startsAt, observedAt time.Time) (float64, error) {
	if plan == nil || strings.TrimSpace(*plan) == "" {
		return 0, ErrNoPolicy
	}
	versions, err := rt.ListPolicyVersions(ctx)
	if err != nil {
		return 0, err
	}
	var best *PolicyVersion
	ambiguous := false
	for i := range versions {
		v := &versions[i]
		if v.PlanCode != *plan || v.EffectiveAt.After(startsAt) || v.PublishedAt.After(observedAt) {
			continue
		}
		if best == nil || v.EffectiveAt.After(best.EffectiveAt) {
			best, ambiguous = v, false
		} else if v.EffectiveAt.Equal(best.EffectiveAt) {
			ambiguous = true
		}
	}
	if best == nil || ambiguous || best.EffectiveAt.IsZero() || best.PublishedAt.IsZero() ||
		best.PolicyID <= 0 || strings.TrimSpace(best.PublishedBy) == "" || strings.TrimSpace(best.EvidenceRef) == "" {
		return 0, ErrNoPolicy
	}
	capacity := best.Capacity5hUSD
	if kind == Window7d {
		capacity = best.Capacity7dUSD
	}
	// Reject values that overflow numeric(20,10) or round to zero there.
	if !finiteWindowAmount(capacity) || capacity < 0.00000000005 || capacity >= 1e10 {
		return 0, ErrNoPolicy
	}
	return capacity, nil
}
