package hosting

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestSelectRequestAdmissionKeepsCurrent(t *testing.T) {
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	eff := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	now := eff.Add(25 * time.Hour)
	uid := seedUserOnly(t, db, ctx)
	seedRequestGateCard(t, ctx, rt, uid, 1, eff, false)
	current := seedRequestGateCard(t, ctx, rt, uid, 2, eff, false)
	seedSelectionPointer(t, ctx, rt, current, now)

	a, decision, err := rt.SelectRequestAdmission(ctx, uid, now)
	assertSelectedRequest(t, a, decision, err, current, now)
	assertSelectionPointer(t, ctx, rt, uid, current.CardID)

	admitted, err := WithRequestAdmission(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	// Without the frozen context, a new request would now advance.
	next := seedRequestGateCard(t, ctx, rt, uid, 3, eff, false)
	seedSelectionUsage(t, ctx, db, rt, current, now.Add(-time.Minute), now, 30)
	retry, decision, err := rt.SelectRequestAdmission(admitted, uid, now.Add(time.Minute))
	if err == nil || decision.Allowed {
		t.Fatalf("selection accepted a retry with a frozen admission: %+v, %v", decision, err)
	}
	assertNoRequestAdmission(t, retry)
	assertSelectionPointer(t, ctx, rt, uid, current.CardID)

	fresh, decision, err := rt.SelectRequestAdmission(ctx, uid, now.Add(time.Minute))
	assertSelectedRequest(t, fresh, decision, err, next, now.Add(time.Minute))
	if frozen, ok := RequestAdmissionFromContext(admitted); !ok || frozen != a {
		t.Fatalf("retry lost its original admission: %+v, ok=%v", frozen, ok)
	}
}

func TestSelectRequestAdmissionAdvancesAfterExhaustion(t *testing.T) {
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	eff := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	now := eff.Add(25 * time.Hour)
	foreignUID := seedUserOnly(t, db, ctx)
	foreign := seedRequestGateCard(t, ctx, rt, foreignUID, 1, eff, false)
	seedSelectionPointer(t, ctx, rt, foreign, now)
	seedUsage(t, db, ctx, foreignUID, now.Add(-time.Minute), 1)

	for _, tc := range []struct {
		name   string
		age    time.Duration
		cost   float64
		reason BlockReason
	}{
		{"5h", time.Minute, 30, BlockFiveExhausted},
		{"7d", 6 * time.Hour, 200, BlockSevenExhausted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid := seedUserOnly(t, db, ctx)
			seedRequestGateCard(t, ctx, rt, uid, 1, eff, false)
			current := seedRequestGateCard(t, ctx, rt, uid, 2, eff, false)
			next := seedRequestGateCard(t, ctx, rt, uid, 3, eff, false)
			seedSelectionPointer(t, ctx, rt, current, now)
			seedSelectionUsage(t, ctx, db, rt, current, now.Add(-tc.age), now, tc.cost)
			before, err := rt.CheckAdmission(ctx, current.CardID, now)
			if err != nil || len(before.Blocked) != 1 || before.Blocked[0] != tc.reason || len(before.PendingReasons) != 0 {
				t.Fatalf("fixture did not prove exhaustion: %+v, %v", before, err)
			}

			a, decision, err := rt.SelectRequestAdmission(ctx, uid, now)
			assertSelectedRequest(t, a, decision, err, next, now)
			assertSelectionPointer(t, ctx, rt, uid, next.CardID)
			assertSelectionPointer(t, ctx, rt, foreignUID, foreign.CardID)
		})
	}
}

func TestSelectRequestAdmissionMissingEvidenceAndTenantIsolation(t *testing.T) {
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	eff := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	now := eff.Add(25 * time.Hour)
	foreignUID := seedUserOnly(t, db, ctx)
	foreign := seedRequestGateCard(t, ctx, rt, foreignUID, 1, eff, false)
	seedSelectionPointer(t, ctx, rt, foreign, now)

	for _, tc := range []struct {
		name    string
		missing bool
		sql     string
		pending string
	}{
		{name: "missing 7d", missing: true, pending: "7d:window_missing"},
		{name: "unverified 7d", sql: `UPDATE hosting.card_window SET coverage_status='unverified' WHERE card_id=$1 AND window_kind='7d'`, pending: "7d:capacity_pending"},
		{name: "coverage gap in 7d", pending: "7d:capacity_pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid := seedUserOnly(t, db, ctx)
			current := seedRequestGateCard(t, ctx, rt, uid, 1, eff, tc.missing)
			// Its 7d window starts after the possible coverage gap.
			seedRequestGateCard(t, ctx, rt, uid, 2, eff.Add(30*time.Minute), false)
			seedSelectionPointer(t, ctx, rt, current, now)
			seedSelectionUsage(t, ctx, db, rt, current, now.Add(-time.Minute), now, 30)
			if tc.sql != "" {
				if _, err := db.ExecContext(ctx, tc.sql, current.CardID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "coverage gap in 7d" {
				seedUsage(t, db, ctx, uid, eff.Add(time.Minute), 1)
			}

			a, decision, err := rt.SelectRequestAdmission(ctx, uid, now)
			if err != nil || decision.Allowed || decision.CardID != current.CardID ||
				len(decision.Blocked) != 1 || decision.Blocked[0] != BlockFiveExhausted ||
				len(decision.PendingReasons) != 1 || decision.PendingReasons[0] != tc.pending {
				t.Fatalf("expected exhausted 5h and unproven 7d to deny: %+v, %v", decision, err)
			}
			assertNoRequestAdmission(t, a)
			assertSelectionPointer(t, ctx, rt, uid, current.CardID)
			assertSelectionPointer(t, ctx, rt, foreignUID, foreign.CardID)
		})
	}

	// A user with no cards does not inherit another user's card or pointer.
	uid := seedUserOnly(t, db, ctx)
	a, decision, err := rt.SelectRequestAdmission(ctx, uid, now)
	if err != nil || decision.Allowed || decision.CardID != 0 || len(decision.Blocked) != 1 || decision.Blocked[0] != BlockCardNotFound {
		t.Fatalf("expected opaque denial for user with no cards: %+v, %v", decision, err)
	}
	assertNoRequestAdmission(t, a)
	assertSelectionPointer(t, ctx, rt, uid, 0)
	assertSelectionPointer(t, ctx, rt, foreignUID, foreign.CardID)
}

func TestSelectRequestAdmissionTermBoundaries(t *testing.T) {
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	eff := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	now := eff.Add(25 * time.Hour)
	for _, tc := range []struct {
		name      string
		effective time.Time
		expires   *time.Time
		pending   string
	}{
		{"expired at boundary", eff, &now, ""},
		{"unknown expiry", eff, nil, "card:expiry_unproven"},
		{"future start", now.Add(time.Hour), selectionTimePtr(now.Add(2 * time.Hour)), "card:not_yet_effective"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid := seedUserOnly(t, db, ctx)
			current, err := rt.CreateCard(ctx, Card{UserID: uid, Ordinal: 1, EffectiveAt: tc.effective, ExpiresAt: tc.expires, EvidenceRef: "t:selection:term"})
			if err != nil {
				t.Fatal(err)
			}
			next := seedRequestGateCard(t, ctx, rt, uid, 2, eff, false)
			seedSelectionPointer(t, ctx, rt, current, now)
			a, decision, err := rt.SelectRequestAdmission(ctx, uid, now)
			if tc.pending == "" {
				assertSelectedRequest(t, a, decision, err, next, now)
				assertSelectionPointer(t, ctx, rt, uid, next.CardID)
				return
			}
			if err != nil || decision.Allowed || decision.Expired || decision.CardID != current.CardID ||
				len(decision.PendingReasons) != 1 || decision.PendingReasons[0] != tc.pending {
				t.Fatalf("unproven or future term was not denied correctly: %+v, %v", decision, err)
			}
			assertNoRequestAdmission(t, a)
			assertSelectionPointer(t, ctx, rt, uid, current.CardID)
		})
	}
}

func TestSelectRequestAdmissionInitialBusinessOrder(t *testing.T) {
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	eff := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	now := eff.Add(25 * time.Hour)
	for _, missing := range []bool{false, true} {
		uid := seedUserOnly(t, db, ctx)
		later := seedRequestGateCard(t, ctx, rt, uid, 2, eff, false)
		first := seedRequestGateCard(t, ctx, rt, uid, 1, eff, missing)
		// A historical attribution is not a pointer, nor does card ID set order.
		seedSelectionUsage(t, ctx, db, rt, later, now.Add(-time.Minute), now, 1)
		a, decision, err := rt.SelectRequestAdmission(ctx, uid, now)
		if missing {
			if err != nil || decision.Allowed || decision.CardID != first.CardID || len(decision.PendingReasons) == 0 {
				t.Fatalf("selection bypassed missing evidence on initial card: %+v, %v", decision, err)
			}
			assertNoRequestAdmission(t, a)
			assertSelectionPointer(t, ctx, rt, uid, 0)
			continue
		}
		assertSelectedRequest(t, a, decision, err, first, now)
		assertSelectionPointer(t, ctx, rt, uid, first.CardID)
	}
}

func TestSelectRequestAdmissionConcurrentSelectorsAgree(t *testing.T) {
	db := requireDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rt := NewRuntime(db)
	eff := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	now := eff.Add(25 * time.Hour)
	uid := seedUserOnly(t, db, ctx)
	current := seedRequestGateCard(t, ctx, rt, uid, 1, eff, false)
	next := seedRequestGateCard(t, ctx, rt, uid, 2, eff, false)
	seedRequestGateCard(t, ctx, rt, uid, 3, eff, false)
	seedSelectionPointer(t, ctx, rt, current, now)
	seedSelectionUsage(t, ctx, db, rt, current, now.Add(-time.Minute), now, 30)

	const workers = 8
	type result struct {
		a        RequestAdmission
		decision Admission
		err      error
	}
	ready := make(chan struct{}, workers)
	start := make(chan struct{})
	done := make(chan result, workers)
	for i := 0; i < workers; i++ {
		go func() {
			ready <- struct{}{}
			<-start
			a, decision, err := rt.SelectRequestAdmission(ctx, uid, now)
			done <- result{a, decision, err}
		}()
	}
	for i := 0; i < workers; i++ {
		<-ready
	}
	close(start)
	for i := 0; i < workers; i++ {
		got := <-done
		assertSelectedRequest(t, got.a, got.decision, got.err, next, now)
	}
	assertSelectionPointer(t, ctx, rt, uid, next.CardID)
}

func seedSelectionUsage(t *testing.T, ctx context.Context, db *sql.DB, rt *Runtime, card Card, at, now time.Time, cost float64) {
	t.Helper()
	logID := seedUsage(t, db, ctx, card.UserID, at, cost)
	if err := rt.AssignAttribution(ctx, logID, card, at, "t:selection:usage", now); err != nil {
		t.Fatal(err)
	}
}

func seedSelectionPointer(t *testing.T, ctx context.Context, rt *Runtime, card Card, now time.Time) {
	t.Helper()
	if err := rt.SetCurrent(ctx, card.CardID, now, "t:selection:fixture"); err != nil {
		t.Fatal(err)
	}
}

func assertSelectionPointer(t *testing.T, ctx context.Context, rt *Runtime, uid, want int64) {
	t.Helper()
	cards, err := rt.ListCards(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	var current []int64
	for _, card := range cards {
		if card.IsCurrent {
			current = append(current, card.CardID)
		}
	}
	if (want == 0 && len(current) != 0) || (want != 0 && (len(current) != 1 || current[0] != want)) {
		t.Fatalf("user %d: persisted pointers %v; want only %d (0 means none)", uid, current, want)
	}
}

func assertSelectedRequest(t *testing.T, a RequestAdmission, decision Admission, err error, card Card, at time.Time) {
	t.Helper()
	if err != nil || !decision.Allowed || decision.CardID != card.CardID || !a.Valid() ||
		a.UserID() != card.UserID || a.CardID() != card.CardID || !a.AdmittedAt().Equal(at) ||
		decision.FiveHour == nil || decision.FiveHour.RemainingUSD <= 0 || decision.SevenDay == nil || decision.SevenDay.RemainingUSD <= 0 {
		t.Fatalf("expected frozen admission for card %d: %+v, %+v, %v", card.CardID, a, decision, err)
	}
}

func selectionTimePtr(at time.Time) *time.Time { return &at }
