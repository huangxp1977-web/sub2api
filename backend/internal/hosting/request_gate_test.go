package hosting

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestAuthorizeRequestFreezesExplicitCard(t *testing.T) {
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	eff := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	now := eff.Add(25 * time.Hour)
	uid := seedUserOnly(t, db, ctx)
	card := seedRequestGateCard(t, ctx, rt, uid, 2, eff, false)
	current := seedRequestGateCard(t, ctx, rt, uid, 1, eff, false)
	if err := rt.SetCurrent(ctx, current.CardID, now, "t:request:current"); err != nil {
		t.Fatal(err)
	}

	a, decision, err := rt.AuthorizeRequest(ctx, uid, card.CardID, now)
	if err != nil || !decision.Allowed || decision.CardID != card.CardID || !a.Valid() {
		t.Fatalf("explicit non-current card denied: %+v, %v", decision, err)
	}
	admitted, err := WithRequestAdmission(ctx, a)
	if err != nil {
		t.Fatal(err)
	}

	next := seedRequestGateCard(t, ctx, rt, uid, 3, eff, false)
	if err := rt.SetCurrent(ctx, next.CardID, now, "t:request:switch"); err != nil {
		t.Fatal(err)
	}
	derived, cancel := context.WithCancel(admitted)
	cancel()
	settlement, err := WithRequestAdmission(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []context.Context{admitted, derived, settlement} {
		got, ok := RequestAdmissionFromContext(ctx)
		if !ok || got.UserID() != uid || got.CardID() != card.CardID || !got.AdmittedAt().Equal(now) {
			t.Fatalf("frozen admission changed in derived context: %+v, ok=%v", got, ok)
		}
	}
	if _, ok := RequestAdmissionFromContext(ctx); ok {
		t.Fatal("admission leaked into parent context")
	}

	other, decision, err := rt.AuthorizeRequest(ctx, uid, current.CardID, now)
	if err != nil || !decision.Allowed || !other.Valid() {
		t.Fatalf("could not obtain a distinct admission: %+v, %v", decision, err)
	}
	if got, err := WithRequestAdmission(derived, other); err == nil || got != nil {
		t.Fatal("replaced the original card in a derived context")
	}
	got, decision, err := rt.AuthorizeRequest(admitted, uid, current.CardID, now)
	if err == nil || decision.Allowed {
		t.Fatal("reauthorized a context that already has a frozen admission")
	}
	assertNoRequestAdmission(t, got)
}

func TestAuthorizeRequestDeniesUnownedAndMissingCards(t *testing.T) {
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	eff := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	owner := seedUserOnly(t, db, ctx)
	caller := seedUserOnly(t, db, ctx)
	card := seedRequestGateCard(t, ctx, rt, owner, 1, eff, false)
	for _, cardID := range []int64{card.CardID, 1<<63 - 1} {
		a, decision, err := rt.AuthorizeRequest(ctx, caller, cardID, eff.Add(25*time.Hour))
		if err != nil || decision.Allowed || decision.CardID != 0 || decision.Expired || decision.ExpiresAt != nil ||
			decision.FiveHour != nil || decision.SevenDay != nil || len(decision.PendingReasons) != 0 ||
			len(decision.Blocked) != 1 || decision.Blocked[0] != BlockCardNotFound {
			t.Fatalf("foreign and missing cards must get the same opaque denial: %+v, %v", decision, err)
		}
		assertNoRequestAdmission(t, a)
	}
}

func TestAuthorizeRequestDeniesExhaustedMissingOrExpired(t *testing.T) {
	db := requireDB(t)
	ctx := context.Background()
	rt := NewRuntime(db)
	eff := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	now := eff.Add(25 * time.Hour)
	for _, tc := range []struct {
		name         string
		usageAt      time.Time
		actual       float64
		missingSeven bool
		checkAt      time.Time
		blocked      BlockReason
		pending      string
	}{
		{name: "5h only", usageAt: now.Add(-30 * time.Minute), actual: 30, checkAt: now, blocked: BlockFiveExhausted},
		{name: "7d only", usageAt: now.Add(-6 * time.Hour), actual: 200, checkAt: now, blocked: BlockSevenExhausted},
		{name: "missing 7d", missingSeven: true, checkAt: now, pending: "7d:window_missing"},
		{name: "expired", checkAt: BeijingCalendarMonthExpiry(eff), blocked: BlockExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid := seedUserOnly(t, db, ctx)
			card := seedRequestGateCard(t, ctx, rt, uid, 1, eff, tc.missingSeven)
			if tc.actual > 0 {
				logID := seedUsage(t, db, ctx, uid, tc.usageAt, tc.actual)
				// Distinguish actual_cost from total_cost in the fixture.
				if _, err := db.ExecContext(ctx, `UPDATE public.usage_logs SET total_cost=0 WHERE id=$1`, logID); err != nil {
					t.Fatal(err)
				}
				if err := rt.AssignAttribution(ctx, logID, card, tc.usageAt, "t:request:usage", now); err != nil {
					t.Fatal(err)
				}
			}
			a, decision, err := rt.AuthorizeRequest(ctx, uid, card.CardID, tc.checkAt)
			if err != nil || decision.Allowed || decision.CardID != card.CardID {
				t.Fatalf("expected denial for the owned card: %+v, %v", decision, err)
			}
			assertNoRequestAdmission(t, a)
			if tc.pending != "" {
				if len(decision.Blocked) != 0 || len(decision.PendingReasons) != 1 || decision.PendingReasons[0] != tc.pending {
					t.Fatalf("expected pending %s: %+v", tc.pending, decision)
				}
				return
			}
			if len(decision.PendingReasons) != 0 || len(decision.Blocked) != 1 || decision.Blocked[0] != tc.blocked {
				t.Fatalf("expected only %s to block: %+v", tc.blocked, decision)
			}
		})
	}
}

func TestAuthorizeRequestInvalidInputs(t *testing.T) {
	assertNoRequestAdmission(t, RequestAdmission{})
	ctx := context.Background()
	if a, ok := RequestAdmissionFromContext(ctx); ok || a.Valid() {
		t.Fatal("empty context returned an admission")
	}
	if a, ok := RequestAdmissionFromContext(context.WithValue(ctx, requestAdmissionKey{}, RequestAdmission{})); ok || a.Valid() {
		t.Fatal("context lookup accepted a stored zero value")
	}
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		rt     *Runtime
		uid    int64
		cardID int64
		at     time.Time
	}{
		{nil, 1, 1, now},
		{&Runtime{}, 1, 1, now},
		{NewRuntime((*sql.DB)(nil)), 1, 1, now},
		{&Runtime{}, 0, 1, now},
		{&Runtime{}, 1, -1, now},
		{&Runtime{}, 1, 1, time.Time{}},
	} {
		a, decision, err := tc.rt.AuthorizeRequest(ctx, tc.uid, tc.cardID, tc.at)
		if err == nil || decision.Allowed {
			t.Fatalf("invalid input accepted: %+v, %v", decision, err)
		}
		assertNoRequestAdmission(t, a)
	}
}

func TestAuthorizeRequestCanceledDBCheck(t *testing.T) {
	rt := NewRuntime(requireDB(t))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a, decision, err := rt.AuthorizeRequest(ctx, 1, 1, time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC))
	if !errors.Is(err, context.Canceled) || decision.Allowed {
		t.Fatalf("canceled DB check must fail closed: %+v, %v", decision, err)
	}
	assertNoRequestAdmission(t, a)
}

func seedRequestGateCard(t *testing.T, ctx context.Context, rt *Runtime, uid int64, ordinal int, eff time.Time, missingSeven bool) Card {
	t.Helper()
	exp := BeijingCalendarMonthExpiry(eff)
	card, err := rt.CreateCard(ctx, Card{UserID: uid, Ordinal: ordinal, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "t:request:card"})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct {
		kind     WindowKind
		startsAt time.Time
		period   time.Duration
		capacity float64
	}{
		{Window5h, eff.Add(24 * time.Hour), Period5h, 30},
		{Window7d, eff, Period7d, 200},
	} {
		if missingSeven && w.kind == Window7d {
			continue
		}
		if _, err := rt.InsertWindow(ctx, CardWindow{
			CardID: card.CardID, WindowKind: w.kind, StartsAt: w.startsAt, EndsAt: w.startsAt.Add(w.period),
			CapacityUSD: &w.capacity, CoverageStatus: CoverageVerified, EvidenceRef: "t:request:window",
		}); err != nil {
			t.Fatal(err)
		}
	}
	return card
}

func assertNoRequestAdmission(t *testing.T, a RequestAdmission) {
	t.Helper()
	if a != (RequestAdmission{}) || a.Valid() {
		t.Fatalf("denial returned an admission: %+v", a)
	}
	if ctx, err := WithRequestAdmission(context.Background(), a); err == nil || ctx != nil {
		t.Fatal("stored an invalid admission in context")
	}
}
