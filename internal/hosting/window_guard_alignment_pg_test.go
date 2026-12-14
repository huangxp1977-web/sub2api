package hosting

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"
)

// Verification is explicit and local to a fixture, not part of window creation.
func verifyAlignmentFixtureWindow(t *testing.T, ctx context.Context, db *sql.DB, rt *Runtime, cardID int64, kind WindowKind, now time.Time) {
	t.Helper()
	card, err := rt.CardByID(ctx, cardID)
	if err != nil {
		t.Fatal(err)
	}
	w, err := rt.WindowAtTime(ctx, cardID, kind, now)
	if err != nil {
		t.Fatal(err)
	}
	period, err := Period(kind)
	if err != nil || w.CoverageStatus != CoverageUnverified || w.EvidenceRef == "" ||
		w.StartsAt.Before(card.EffectiveAt) || !w.EndsAt.Equal(w.StartsAt.Add(period)) ||
		w.CapacityUSD == nil || *w.CapacityUSD <= 0 {
		t.Fatalf("unexpected generated fixture window: %+v, %v", w, err)
	}
	_, complete, err := rt.windowUsageEvidence(ctx, card, w, AmountField)
	if err != nil || !complete {
		t.Fatalf("fixture attribution incomplete: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE hosting.card_window SET coverage_status='verified' WHERE window_id=$1`, w.WindowID); err != nil {
		t.Fatal(err)
	}
}

func alignmentFixture(t *testing.T, missingSeven bool) (context.Context, *sql.DB, *Runtime, Card, time.Time) {
	t.Helper()
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	eff := time.Now().UTC().Truncate(time.Hour).Add(-48 * time.Hour)
	now := eff.Add(25 * time.Hour)
	uid := seedUserOnly(t, db, ctx)
	card := seedRequestGateCard(t, ctx, rt, uid, 1, eff, missingSeven)
	seedSelectionPointer(t, ctx, rt, card, now)
	return ctx, db, rt, card, now
}

// Compare display and both request paths while selection stays on this card.
func assertWindowGuardAlignment(t *testing.T, ctx context.Context, rt *Runtime, card Card, now time.Time, allowed bool, blocked []BlockReason, pending []string, missing []WindowKind) Admission {
	t.Helper()
	cards, err := rt.ListUserCards(ctx, card.UserID, now)
	if err != nil || len(cards) == 0 || cards[0].Card.CardID != card.CardID || !cards[0].Active || cards[0].Expired {
		t.Fatalf("unexpected displayed cards: %+v, %v", cards, err)
	}
	view := cards[0]
	if !reflect.DeepEqual(view.MissingKinds, missing) {
		t.Fatalf("display missing kinds = %v, want %v", view.MissingKinds, missing)
	}
	a, explicit, err := rt.AuthorizeRequest(ctx, card.UserID, card.CardID, now)
	if err != nil || explicit.CardID != card.CardID || explicit.Allowed != allowed ||
		!reflect.DeepEqual(explicit.Blocked, blocked) || !reflect.DeepEqual(explicit.PendingReasons, pending) {
		t.Fatalf("unexpected explicit decision: %+v, %v", explicit, err)
	}
	if !reflect.DeepEqual(view.FiveHour, explicit.FiveHour) || !reflect.DeepEqual(view.SevenDay, explicit.SevenDay) {
		t.Fatalf("display and explicit windows differ: (%+v, %+v) vs (%+v, %+v)", view.FiveHour, view.SevenDay, explicit.FiveHour, explicit.SevenDay)
	}
	selected, automatic, err := rt.SelectRequestAdmission(ctx, card.UserID, now)
	if err != nil || !reflect.DeepEqual(automatic, explicit) || selected != a {
		t.Fatalf("selection and explicit decisions differ: %+v vs %+v, %v", automatic, explicit, err)
	}
	if allowed {
		assertSelectedRequest(t, a, explicit, nil, card, now)
	} else {
		assertNoRequestAdmission(t, a)
	}
	assertSelectionPointer(t, ctx, rt, card.UserID, card.CardID)
	return explicit
}

func TestWindowGuardAlignmentUnverifiedPersistedWindow(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, false)
	seedSelectionUsage(t, ctx, db, rt, card, now.Add(-time.Minute), now, 7)
	if _, err := db.ExecContext(ctx, `UPDATE hosting.card_window SET coverage_status='unverified' WHERE card_id=$1 AND window_kind='7d'`, card.CardID); err != nil {
		t.Fatal(err)
	}
	a := assertWindowGuardAlignment(t, ctx, rt, card, now, false, nil, []string{"7d:capacity_pending"}, nil)
	if a.SevenDay == nil || !a.SevenDay.Pending || a.SevenDay.Coverage != CoverageUnverified ||
		a.SevenDay.CapacityOrZero() != 200 || a.SevenDay.UsedUSD != 7 || a.SevenDay.RemainingUSD != 0 ||
		a.FiveHour == nil || a.FiveHour.Pending || a.FiveHour.RemainingUSD != 23 {
		t.Fatalf("unverified window must retain audit amounts only: 5h=%+v 7d=%+v", a.FiveHour, a.SevenDay)
	}
}

func TestWindowGuardAlignmentVerifiedZeroUsage(t *testing.T) {
	ctx, _, rt, card, now := alignmentFixture(t, false)
	a := assertWindowGuardAlignment(t, ctx, rt, card, now, true, nil, nil, nil)
	if a.FiveHour.Pending || a.FiveHour.UsedUSD != 0 || a.FiveHour.RemainingUSD != 30 ||
		a.SevenDay.Pending || a.SevenDay.UsedUSD != 0 || a.SevenDay.RemainingUSD != 200 {
		t.Fatalf("verified zero usage must expose both balances: 5h=%+v 7d=%+v", a.FiveHour, a.SevenDay)
	}
}

func TestWindowGuardAlignmentVerifiedThenLateUnassigned(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, false)
	seedSelectionUsage(t, ctx, db, rt, card, now.Add(-time.Minute), now, 4)
	assertWindowGuardAlignment(t, ctx, rt, card, now, true, nil, nil, nil)
	seedUsage(t, db, ctx, card.UserID, now.Add(-2*time.Minute), 3)
	a := assertWindowGuardAlignment(t, ctx, rt, card, now, false, nil, []string{"5h:capacity_pending", "7d:capacity_pending"}, nil)
	for _, w := range []*WindowState{a.FiveHour, a.SevenDay} {
		if w == nil || w.Coverage != CoverageVerified || !w.Pending || w.UsedUSD != 4 || w.RemainingUSD != 0 {
			t.Fatalf("late unassigned log must invalidate balance without erasing assigned use: %+v", w)
		}
	}
}

func TestWindowGuardAlignmentExhaustionAndMissingOtherWindow(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, true)
	next := seedRequestGateCard(t, ctx, rt, card.UserID, 2, card.EffectiveAt, false)
	seedSelectionUsage(t, ctx, db, rt, card, now.Add(-time.Minute), now, 31)
	a := assertWindowGuardAlignment(t, ctx, rt, card, now, false, []BlockReason{BlockFiveExhausted}, []string{"7d:window_missing"}, []WindowKind{Window7d})
	if a.FiveHour == nil || a.FiveHour.Pending || a.FiveHour.UsedUSD != 31 || a.FiveHour.RemainingUSD != 0 || a.SevenDay != nil {
		t.Fatalf("exhaustion is not missing evidence: 5h=%+v 7d=%+v", a.FiveHour, a.SevenDay)
	}
	// The missing window, not the next card, is why the pointer cannot move.
	admission, decision, err := rt.AuthorizeRequest(ctx, card.UserID, next.CardID, now)
	assertSelectedRequest(t, admission, decision, err, next, now)
	assertSelectionPointer(t, ctx, rt, card.UserID, card.CardID)
}

func TestWindowGuardAlignmentExpiredTermWithCurrentRows(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, false)
	next := seedRequestGateCard(t, ctx, rt, card.UserID, 2, card.EffectiveAt, false)
	seedSelectionUsage(t, ctx, db, rt, card, now.Add(-time.Minute), now, 6)
	if _, err := db.ExecContext(ctx, `UPDATE hosting.card SET expires_at=$2 WHERE card_id=$1`, card.CardID, now); err != nil {
		t.Fatal(err)
	}
	cards, err := rt.ListUserCards(ctx, card.UserID, now)
	if err != nil || len(cards) != 2 || cards[0].Card.CardID != card.CardID || cards[0].Active || !cards[0].Expired {
		t.Fatalf("expected expired card in display: %+v, %v", cards, err)
	}
	for _, w := range []*WindowState{cards[0].FiveHour, cards[0].SevenDay} {
		if w == nil || !w.Pending || w.UsedUSD != 6 || w.RemainingUSD != 0 {
			t.Fatalf("expired term must not turn audit usage into usable balance: %+v", w)
		}
	}
	a, explicit, err := rt.AuthorizeRequest(ctx, card.UserID, card.CardID, now)
	if err != nil || explicit.Allowed || !explicit.Expired || !reflect.DeepEqual(explicit.Blocked, []BlockReason{BlockExpired}) {
		t.Fatalf("expected expiry denial: %+v, %v", explicit, err)
	}
	assertNoRequestAdmission(t, a)
	a, selected, err := rt.SelectRequestAdmission(ctx, card.UserID, now)
	assertSelectedRequest(t, a, selected, err, next, now)
	assertSelectionPointer(t, ctx, rt, card.UserID, next.CardID)
}
