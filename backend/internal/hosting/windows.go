package hosting

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// EnsureCardWindows is the unified window generation service shared by both
// triggers (spec 593 4.2). Event rules:
//
//   - source_type=usage_attribution: local fixed-period windows; the event
//     time is usage_logs.created_at, not assigned_at. Missing windows are
//     backfilled from the card anchor up to the event's own window; only
//     windows whose starts_at has already arrived are written.
//   - source_type=official_usage: only the window kind the official record
//     actually provided is processed. reset_at is the official end boundary;
//     the start must be provable (previous window end or period back-rule);
//     otherwise the sample is kept pending, never guessed.
//
// All idempotency is business-level: replaying the same event must neither
// create a duplicate row nor silently change an existing boundary.
func (r *Runtime) EnsureCardWindows(ctx context.Context, ev Event) (WindowResult, error) {
	res := WindowResult{EventID: ev.EventID, CardID: ev.CardID, WindowKind: ev.WindowKind}
	if ev.EventID == "" || ev.CardID <= 0 || ev.EvidenceRef == "" || ev.RuleVersion == "" || ev.EventTime.IsZero() {
		return res, fmt.Errorf("%w: %s", ErrInvalidEvent, "missing event fields")
	}
	if ev.WindowKind != Window5h && ev.WindowKind != Window7d {
		return res, fmt.Errorf("%w: %s", ErrInvalidEvent, "window_kind must be exactly 5h or 7d")
	}
	card, err := r.CardByID(ctx, ev.CardID)
	if err != nil {
		return res, err
	}

	switch ev.SourceType {
	case SourceAttribution:
		return r.ensureFromAttribution(ctx, card, ev)
	case SourceOfficial:
		return r.ensureFromOfficial(ctx, card, ev)
	default:
		return res, fmt.Errorf("%w: unknown source_type %q", ErrInvalidEvent, ev.SourceType)
	}
}

// ensureFromAttribution implements the fixed-period backfill. Anchor is the
// card effective_at unless a later certified window boundary exists on this
// kind. k = floor((event_time - anchor)/period); windows from the first
// started one through the event's window are materialised. Expired cards stop
// new windows with starts_at >= expires_at.
func (r *Runtime) ensureFromAttribution(ctx context.Context, card Card, ev Event) (WindowResult, error) {
	res := WindowResult{EventID: ev.EventID, CardID: ev.CardID, WindowKind: ev.WindowKind}
	period, err := Period(ev.WindowKind)
	if err != nil {
		return res, err
	}
	// Attribution trigger only fires for usage already validated against the
	// card interval (DB trigger + AssignAttribution guard).
	anchor := card.EffectiveAt
	last, err := r.LastWindowBefore(ctx, card.CardID, ev.WindowKind, ev.EventTime)
	if err != nil {
		return res, err
	}
	if last != nil && last.EndsAt.After(anchor) {
		anchor = last.EndsAt
	}
	// Windows only start at or after the card effective_at.
	if anchor.Before(card.EffectiveAt) {
		anchor = card.EffectiveAt
	}
	if ev.EventTime.Before(anchor) {
		// Historical attribution before any window: nothing to write yet.
		return res, nil
	}
	k := int(ev.EventTime.Sub(anchor) / period)
	for i := 0; i <= k; i++ {
		start := anchor.Add(time.Duration(i) * period)
		if start.After(time.Now()) {
			// Only write windows that have already started (spec 593 4.2.5).
			break
		}
		if card.ExpiresAt != nil && !start.Before(*card.ExpiresAt) {
			// No window may start at/after expiry (spec 593 2.1.1.3).
			break
		}
		end := start.Add(period)
		capacity, err := r.CapacityForPlanWindow(ctx, card.PlanCode, start, ev.WindowKind)
		if err != nil {
			if errors.Is(err, ErrNoPolicy) {
				res.Pending++
				continue
			}
			return res, err
		}
		w := CardWindow{
			CardID:         card.CardID,
			WindowKind:     ev.WindowKind,
			StartsAt:       start,
			EndsAt:         end,
			CapacityUSD:    capacity,
			CoverageStatus: CoverageUnverified,
			EvidenceRef:    ev.EvidenceRef + ":window:" + start.UTC().Format(time.RFC3339),
		}
		_, err = r.InsertWindow(ctx, w)
		if err != nil {
			if errors.Is(err, ErrWindowAlreadySaved) {
				res.Reused++
				continue
			}
			if errors.Is(err, ErrWindowConflict) {
				res.Conflicts++
				continue
			}
			return res, err
		}
		res.Created++
	}
	return res, nil
}

// ensureFromOfficial processes an official reset. Only boundaries that are
// completely provable are written:
//
//   - reset_at is the end of the window;
//   - start is the end of the previous certified window when the chain is
//     continuous, or reset_at - period when the rule version permits the
//     back-rule and the resulting start is not before the card effective_at
//     and the platform's known sample semantics agree.
//
// A missing start evidence is returned as a pending count, never guessed.
func (r *Runtime) ensureFromOfficial(ctx context.Context, card Card, ev Event) (WindowResult, error) {
	res := WindowResult{EventID: ev.EventID, CardID: ev.CardID, WindowKind: ev.WindowKind}
	if ev.ResetAt == nil || ev.ResetAt.IsZero() {
		res.Pending++
		return res, nil
	}
	period, err := Period(ev.WindowKind)
	if err != nil {
		return res, err
	}
	reset := ev.ResetAt.UTC()
	prev, err := r.LastWindowBefore(ctx, card.CardID, ev.WindowKind, reset.Add(-time.Nanosecond))
	if err != nil {
		return res, err
	}
	var start time.Time
	startProven := false
	if prev != nil && prev.EndsAt.Equal(reset) {
		// Same boundary already exists: idempotent confirm, no new row.
		res.Reused++
		return res, nil
	}
	if ev.RuleVersion == "back-rule" && prev != nil && prev.StartsAt.Before(reset) {
		// Continuous chain: next window starts where the previous ended.
		if prev.EndsAt.Before(reset) {
			start = prev.EndsAt
			startProven = true
		}
	}
	if !startProven && ev.RuleVersion == "back-rule" {
		// No previous window; official record alone cannot prove the start.
		res.Pending++
		return res, nil
	}
	if !startProven {
		// Conservative default: without start evidence we cannot write the
		// official boundary (spec 593 3.2.5).
		res.Pending++
		return res, nil
	}
	if start.Before(card.EffectiveAt) {
		res.Pending++
		return res, nil
	}
	if card.ExpiresAt != nil && !start.Before(*card.ExpiresAt) {
		res.Pending++
		return res, nil
	}
	if !start.Equal(start.Add(time.Duration(0))) || start.Add(period).After(time.Now().Add(period)) {
		// start sanity; window may extend into the future but never start in
		// the future.
		if start.After(time.Now()) {
			res.Pending++
			return res, nil
		}
	}
	capacity, err := r.CapacityForPlanWindow(ctx, card.PlanCode, start, ev.WindowKind)
	if err != nil {
		if errors.Is(err, ErrNoPolicy) {
			res.Pending++
			return res, nil
		}
		return res, err
	}
	w := CardWindow{
		CardID:         card.CardID,
		WindowKind:     ev.WindowKind,
		StartsAt:       start,
		EndsAt:         reset,
		CapacityUSD:    capacity,
		CoverageStatus: CoverageUnverified,
		EvidenceRef:    ev.EvidenceRef + ":official:" + reset.UTC().Format(time.RFC3339),
	}
	_, err = r.InsertWindow(ctx, w)
	if err != nil {
		if errors.Is(err, ErrWindowAlreadySaved) {
			res.Reused++
			return res, nil
		}
		if errors.Is(err, ErrWindowConflict) {
			res.Conflicts++
			return res, nil
		}
		return res, err
	}
	res.Created++
	return res, nil
}
