package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

// These tests supply already-proven fixture evidence. They exercise PostgreSQL
// persistence and live reads, not acquisition of real boundary evidence.
func TestOpenVerifiedCurrentWindowFirstAndReplayPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	bounds := windowEvidenceBounds{now.Add(-time.Hour), now.Add(4 * time.Hour)}
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode, bounds.StartsAt, 30)
	const ref = "t:verified-open:first"
	open := func() windowOpenVerifiedResult {
		t.Helper()
		got, err := openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h, bounds, ref)
		if err != nil || got.Status != windowEvidenceTrusted || got.WindowID <= 0 {
			t.Fatalf("open: %+v, %v", got, err)
		}
		return got
	}
	first := open()
	if !first.Created {
		t.Fatalf("expected a newly persisted window: %+v", first)
	}
	w, err := rt.WindowAtTime(ctx, card.CardID, Window5h, now)
	if err != nil || w.WindowID != first.WindowID || !w.StartsAt.Equal(bounds.StartsAt) || !w.EndsAt.Equal(bounds.EndsAt) ||
		w.CoverageStatus != CoverageVerified || w.EvidenceRef != ref || w.CapacityUSD == nil || *w.CapacityUSD != 30 {
		t.Fatalf("stored row: %+v, %v", w, err)
	}
	assertState := func(used float64) {
		t.Helper()
		st, err := rt.WindowState(ctx, card.CardID, Window5h, now)
		if err != nil || st == nil || st.Pending || st.UsedUSD != used || st.RemainingUSD != 30-used {
			t.Fatalf("read shared amount/coverage: %+v, %v", st, err)
		}
	}
	assertState(0)
	// Include a source row at the exact start; exclude an unassigned row at the exact end.
	logID := seedUsage(t, db, ctx, card.UserID, bounds.StartsAt, 7)
	if _, err := db.ExecContext(ctx, `UPDATE public.usage_logs SET total_cost=19 WHERE id=$1`, logID); err != nil {
		t.Fatal(err)
	}
	if err := rt.AssignAttribution(ctx, logID, card, bounds.StartsAt, "t:verified-open:usage", now); err != nil {
		t.Fatal(err)
	}
	seedUsage(t, db, ctx, card.UserID, bounds.EndsAt, 9)
	if replay := open(); replay.Created || replay.WindowID != first.WindowID {
		t.Fatalf("same evidence did not reuse original row: %+v", replay)
	}
	assertState(7)
	a, err := rt.CheckAdmission(ctx, card.CardID, now)
	if err != nil || a.Allowed || a.FiveHour == nil || a.FiveHour.Pending || a.FiveHour.UsedUSD != 7 ||
		a.FiveHour.RemainingUSD != 23 || a.SevenDay != nil {
		t.Fatalf("gate must see the same 5h amount and a missing 7d window: %+v, %v", a, err)
	}
	got, err := openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h, bounds, ref+":different")
	if err != nil || got != (windowOpenVerifiedResult{Status: windowEvidencePending}) {
		t.Fatalf("different evidence must not replace a verified row: %+v, %v", got, err)
	}
	got, err = openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h,
		windowEvidenceBounds{bounds.StartsAt.Add(-time.Minute), bounds.EndsAt}, ref)
	if err != nil || got != (windowOpenVerifiedResult{Status: windowEvidencePending}) {
		t.Fatalf("conflicting bounds must not replace a verified row: %+v, %v", got, err)
	}
	stored, err := rt.WindowAtTime(ctx, card.CardID, Window5h, now)
	assertVerifiedOpenRow(t, stored, w, err)
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 1)
}

func TestOpenVerifiedCurrentWindowCrossesCardExpiryPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCardWithExpiry(t, 2*time.Hour)
	start := now.Add(-time.Hour)
	bounds := windowEvidenceBounds{start, start.Add(Period5h)}
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode, start, 30)

	at := now.Add(-time.Minute)
	logID := seedUsage(t, db, ctx, card.UserID, at, 7)
	if err := rt.AssignAttribution(ctx, logID, card, at, "t:verified-open:in-term", now); err != nil {
		t.Fatal(err)
	}
	// The first instant outside this card's term still lies within its 5h window.
	// Usage assigned to the next card must not contribute to this card's tally.
	expiry := *card.ExpiresAt
	nextExpiry := expiry.Add(24 * time.Hour)
	next, err := rt.CreateCard(ctx, Card{UserID: card.UserID, Ordinal: 2, PlanCode: card.PlanCode,
		EffectiveAt: expiry, ExpiresAt: &nextExpiry, EvidenceRef: "t:verified-open:next-card"})
	if err != nil {
		t.Fatal(err)
	}
	logID = seedUsage(t, db, ctx, card.UserID, expiry, 9)
	if err := rt.AssignAttribution(ctx, logID, next, expiry, "t:verified-open:next-term", expiry); err != nil {
		t.Fatal(err)
	}

	const ref = "t:verified-open:cross-expiry"
	first, err := openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h, bounds, ref)
	if err != nil || first.Status != windowEvidenceTrusted || !first.Created || first.WindowID <= 0 {
		t.Fatalf("open across expiry: %+v, %v", first, err)
	}
	replay, err := openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h, bounds, ref)
	if err != nil || replay.Status != windowEvidenceTrusted || replay.Created || replay.WindowID != first.WindowID {
		t.Fatalf("replay across expiry: %+v, %v", replay, err)
	}
	capacity := 30.0
	w, err := rt.WindowAtTime(ctx, card.CardID, Window5h, expiry)
	assertVerifiedOpenRow(t, w, CardWindow{WindowID: first.WindowID, CardID: card.CardID, WindowKind: Window5h,
		StartsAt: bounds.StartsAt, EndsAt: bounds.EndsAt, CapacityUSD: &capacity, CoverageStatus: CoverageVerified, EvidenceRef: ref}, err)
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 1)

	st, err := rt.WindowState(ctx, card.CardID, Window5h, now)
	if err != nil || st == nil || st.Pending || st.UsedUSD != 7 || st.RemainingUSD != 23 {
		t.Fatalf("read across expiry: %+v, %v", st, err)
	}
	a, err := rt.CheckAdmission(ctx, card.CardID, expiry)
	if err != nil || a.Allowed || !a.Expired || len(a.Blocked) != 1 || a.Blocked[0] != BlockExpired {
		t.Fatalf("admission at card expiry while window is still open: %+v, %v", a, err)
	}
}

func TestOpenVerifiedCurrentWindowRejectsExpiredCardPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCardWithExpiry(t, -time.Hour)
	expiry := *card.ExpiresAt
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode, now.Add(-2*time.Hour), 30)
	for _, start := range []time.Time{now.Add(-2 * time.Hour), expiry, expiry.Add(time.Minute)} {
		// Every candidate covers the DB observation, but the card is already expired.
		bounds := windowEvidenceBounds{start, start.Add(Period5h)}
		got, err := openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h, bounds, "t:verified-open:expired")
		if !errors.Is(err, ErrCardExpired) || got != (windowOpenVerifiedResult{}) {
			t.Fatalf("open expired card with start %v: %+v, %v", start, got, err)
		}
		assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
	}
}

func TestOpenVerifiedCurrentWindowRenewalPolicyPG(t *testing.T) {
	db, ctx, rt, now, oldCard := seedVerifiedOpenCard(t)
	newCard, err := rt.CreateCard(ctx, Card{UserID: oldCard.UserID, Ordinal: 2, PlanCode: oldCard.PlanCode,
		EffectiveAt: oldCard.EffectiveAt, ExpiresAt: oldCard.ExpiresAt, EvidenceRef: "t:verified-open:second-card"})
	if err != nil {
		t.Fatal(err)
	}
	changeAt := now.Add(-time.Hour)
	publishVerifiedOpenPolicy(t, ctx, rt, *oldCard.PlanCode, changeAt.Add(-12*time.Hour), 31)
	publishVerifiedOpenPolicy(t, ctx, rt, *oldCard.PlanCode, changeAt, 41)
	publishVerifiedOpenPolicy(t, ctx, rt, *oldCard.PlanCode+"-other", changeAt, 91)
	for _, tc := range []struct {
		card  Card
		start time.Time
		want  float64
	}{
		{oldCard, changeAt.Add(-time.Hour), 31},
		{newCard, changeAt, 41},
	} {
		oldCapacity := 29.0
		prev := CardWindow{CardID: tc.card.CardID, WindowKind: Window5h, StartsAt: tc.start.Add(-Period5h), EndsAt: tc.start,
			CapacityUSD: &oldCapacity, CoverageStatus: CoverageUnverified, EvidenceRef: "t:verified-open:previous"}
		prevID, err := rt.InsertWindow(ctx, prev)
		if err != nil {
			t.Fatal(err)
		}
		got, err := openVerifiedCurrentWindow(ctx, db, tc.card.UserID, tc.card.CardID, Window5h,
			windowEvidenceBounds{tc.start, tc.start.Add(Period5h)}, "t:verified-open:renewal")
		if err != nil || got.Status != windowEvidenceTrusted || !got.Created {
			t.Fatalf("renewal: %+v, %v", got, err)
		}
		w, err := rt.WindowAtTime(ctx, tc.card.CardID, Window5h, now)
		if err != nil || w.WindowID != got.WindowID || w.CapacityUSD == nil || *w.CapacityUSD != tc.want {
			t.Fatalf("renewal capacity want %v: %+v, %v", tc.want, w, err)
		}
		storedPrev, err := rt.WindowAtTime(ctx, tc.card.CardID, Window5h, prev.StartsAt)
		prev.WindowID = prevID
		assertVerifiedOpenRow(t, storedPrev, prev, err)
		assertVerifiedOpenCount(t, db, ctx, tc.card.CardID, 2)
	}
}

func TestOpenVerifiedCurrentWindowIncompleteUsagePG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	bounds := windowEvidenceBounds{now.Add(-time.Hour), now.Add(4 * time.Hour)}
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode, bounds.StartsAt, 30)
	at := now.Add(-time.Minute)
	logID := seedUsage(t, db, ctx, card.UserID, at, 3)
	checkPending := func() {
		t.Helper()
		got, err := openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h, bounds, "t:verified-open:incomplete")
		if err != nil || got != (windowOpenVerifiedResult{Status: windowEvidencePending}) {
			t.Fatalf("incomplete source coverage: %+v, %v", got, err)
		}
		assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
	}
	checkPending()
	const reason, ref = "no_card", "t:verified-open:pending-usage"
	if err := rt.PendingAttribution(ctx, logID, reason, ref); err != nil {
		t.Fatal(err)
	}
	checkPending()
	rows, err := rt.PendingSummary(ctx, card.UserID)
	if err != nil || len(rows) != 1 || rows[0].UsageLogID != logID || rows[0].Reason != reason || rows[0].EvidenceRef != ref {
		t.Fatalf("pending attribution was not preserved: %+v, %v", rows, err)
	}
}

func TestOpenVerifiedCurrentWindowConflictsAndTenantPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	bounds := windowEvidenceBounds{now.Add(-time.Hour), now.Add(4 * time.Hour)}
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode, bounds.StartsAt, 30)
	foreign := seedUserOnly(t, db, ctx)
	got, err := openVerifiedCurrentWindow(ctx, db, foreign, card.CardID, Window5h, bounds, "t:verified-open:foreign")
	if !errors.Is(err, ErrCardNotFound) || got != (windowOpenVerifiedResult{}) {
		t.Fatalf("cross-tenant request: %+v, %v", got, err)
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)

	capacity := 17.0
	stored := CardWindow{CardID: card.CardID, WindowKind: Window5h, StartsAt: bounds.StartsAt, EndsAt: bounds.EndsAt,
		CapacityUSD: &capacity, CoverageStatus: CoverageUnverified, EvidenceRef: "t:verified-open:stored"}
	stored.WindowID, err = rt.InsertWindow(ctx, stored)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []windowEvidenceBounds{bounds, {bounds.StartsAt.Add(-time.Minute), bounds.EndsAt.Add(-time.Minute)}} {
		got, err := openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h, candidate, stored.EvidenceRef)
		if err != nil || got != (windowOpenVerifiedResult{Status: windowEvidencePending}) {
			t.Fatalf("pending row or boundary conflict: %+v, %v", got, err)
		}
		w, err := rt.WindowAtTime(ctx, card.CardID, Window5h, now)
		assertVerifiedOpenRow(t, w, stored, err)
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 1)
}

func TestOpenVerifiedCurrentWindowRejectsInvalidBoundsPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	valid := windowEvidenceBounds{now.Add(-time.Hour), now.Add(4 * time.Hour)}
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode, valid.StartsAt, 30)
	for _, tc := range []struct {
		name   string
		bounds windowEvidenceBounds
		ref    string
	}{
		{"blank evidence", valid, " \t"},
		{"empty interval", windowEvidenceBounds{valid.StartsAt, valid.StartsAt}, "t:empty"},
		{"future", windowEvidenceBounds{now.Add(time.Hour), now.Add(6 * time.Hour)}, "t:future"},
		{"ended", windowEvidenceBounds{now.Add(-6 * time.Hour), now.Add(-time.Hour)}, "t:ended"},
		{"starts before term", windowEvidenceBounds{card.EffectiveAt.Add(-time.Minute), valid.EndsAt}, "t:before-term"},
		{"starts at expiry", windowEvidenceBounds{*card.ExpiresAt, card.ExpiresAt.Add(Period5h)}, "t:starts-at-expiry"},
		{"sub-microsecond", windowEvidenceBounds{valid.StartsAt.Add(time.Nanosecond), valid.EndsAt}, "t:inexact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h, tc.bounds, tc.ref)
			if !errors.Is(err, ErrInvalidEvent) || got != (windowOpenVerifiedResult{}) {
				t.Fatalf("invalid request: %+v, %v", got, err)
			}
			assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
		})
	}
}

func TestOpenVerifiedCurrentWindowWithoutUsablePolicyPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	bounds := windowEvidenceBounds{now.Add(-time.Hour), now.Add(4 * time.Hour)}
	checkPending := func(stage string) {
		t.Helper()
		got, err := openVerifiedCurrentWindow(ctx, db, card.UserID, card.CardID, Window5h, bounds, "t:verified-open:no-policy")
		if err != nil || got != (windowOpenVerifiedResult{Status: windowEvidencePending}) {
			t.Fatalf("%s: %+v, %v", stage, got, err)
		}
		assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
	}
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode+"-other", bounds.StartsAt, 30)
	checkPending("only a different plan")
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode, bounds.StartsAt.Add(-time.Minute), 30)
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode, bounds.StartsAt, 1e10)
	checkPending("applicable but unrepresentable capacity")
	publishVerifiedOpenPolicy(t, ctx, rt, *card.PlanCode, bounds.StartsAt, 30)
	checkPending("tied effective releases")
}

func seedVerifiedOpenCard(t *testing.T) (*sql.DB, context.Context, *Runtime, time.Time, Card) {
	t.Helper()
	return seedVerifiedOpenCardWithExpiry(t, 10*24*time.Hour)
}

func seedVerifiedOpenCardWithExpiry(t *testing.T, expiryOffset time.Duration) (*sql.DB, context.Context, *Runtime, time.Time, Card) {
	t.Helper()
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	var now time.Time
	if err := queryRow(ctx, db, `SELECT clock_timestamp()`, []any{&now}); err != nil {
		t.Fatal(err)
	}
	uid := seedUserOnly(t, db, ctx)
	plan := fmt.Sprintf("t:verified-open:plan:%d", uid)
	exp := now.Add(expiryOffset)
	card, err := rt.CreateCard(ctx, Card{UserID: uid, Ordinal: 1, PlanCode: &plan,
		EffectiveAt: now.Add(-24 * time.Hour), ExpiresAt: &exp, EvidenceRef: "t:verified-open:card"})
	if err != nil {
		t.Fatal(err)
	}
	return db, ctx, rt, now, card
}

func publishVerifiedOpenPolicy(t *testing.T, ctx context.Context, rt *Runtime, plan string, effectiveAt time.Time, capacity float64) {
	t.Helper()
	if _, err := rt.PublishPolicy(ctx, PolicyVersion{PlanCode: plan, EffectiveAt: effectiveAt,
		Capacity5hUSD: capacity, Capacity7dUSD: 200, PublishedBy: "test", EvidenceRef: "t:verified-open:policy"}); err != nil {
		t.Fatal(err)
	}
}

func assertVerifiedOpenCount(t *testing.T, db *sql.DB, ctx context.Context, cardID int64, want int) {
	t.Helper()
	var count int
	if err := queryRow(ctx, db, `SELECT count(*) FROM hosting.card_window WHERE card_id=$1`, []any{&count}, cardID); err != nil || count != want {
		t.Fatalf("window count = %d, want %d: %v", count, want, err)
	}
}

func assertVerifiedOpenRow(t *testing.T, got, want CardWindow, err error) {
	t.Helper()
	if err != nil || got.WindowID != want.WindowID || got.CardID != want.CardID || got.WindowKind != want.WindowKind ||
		!got.StartsAt.Equal(want.StartsAt) || !got.EndsAt.Equal(want.EndsAt) || got.CoverageStatus != want.CoverageStatus ||
		got.EvidenceRef != want.EvidenceRef || got.CapacityUSD == nil || *got.CapacityUSD != *want.CapacityUSD {
		t.Fatalf("original row changed: got %+v, want %+v: %v", got, want, err)
	}
}
