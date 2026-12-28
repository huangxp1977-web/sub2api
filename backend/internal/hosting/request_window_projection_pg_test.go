package hosting

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestPreviewRequestWindowsEmptyAndExpiryPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCardWithExpiry(t, 30*time.Minute)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	scope := previewFixtureScope(card.UserID)
	start := card.EffectiveAt.Add(4 * Period5h)
	// This unassigned row is precisely outside the term, but inside both cycles.
	seedPreviewUsage(t, db, ctx, scope, 1, *card.ExpiresAt, 5)
	for i := 0; i < 2; i++ {
		got := requireWindowPreview(t, ctx, rt, scope, card.CardID, now, RequestWindowReady)
		assertPreviewWindow(t, got.FiveHour, Window5h, start, start.Add(Period5h), 30, 0, 30)
		assertPreviewWindow(t, got.SevenDay, Window7d, card.EffectiveAt, card.EffectiveAt.Add(Period7d), 200, 0, 200)
	}
	got := requireWindowPreview(t, ctx, rt, scope, card.CardID, *card.ExpiresAt, RequestWindowBlocked)
	if !got.Expired || got.ExpiresAt == nil || !got.ExpiresAt.Equal(*card.ExpiresAt) || got.FiveHour != nil || got.SevenDay != nil ||
		!reflect.DeepEqual(got.Blocked, []BlockReason{BlockExpired}) {
		t.Fatalf("preview at expiry: %+v", got)
	}
	foreign := previewFixtureScope(seedUserOnly(t, db, ctx))
	got = requireWindowPreview(t, ctx, rt, foreign, card.CardID, now, RequestWindowBlocked)
	if got.CardID != 0 || got.ExpiresAt != nil || !reflect.DeepEqual(got.Blocked, []BlockReason{BlockCardNotFound}) {
		t.Fatalf("preview leaked a card owned by another user: %+v", got)
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
	assertSelectionPointer(t, ctx, rt, card.UserID, 0)
}

func TestPreviewRequestWindowsFromIndependentPredecessorsPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	fiveTail, weekTail := now.Add(-11*time.Hour), now.Add(-2*time.Hour)
	five := insertPreviewWindow(t, ctx, rt, card, Window5h, fiveTail.Add(-Period5h), fiveTail, CoverageVerified, 17)
	week := insertPreviewWindow(t, ctx, rt, card, Window7d, card.EffectiveAt, weekTail, CoverageVerified, 50)
	// The two newly calculated starts choose policy independently. The 7d
	// window doesn't reprice when the publication applies to a later 5h start.
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, now.Add(-time.Hour), 40)
	firstFive := fiveTail.Add(2 * Period5h)
	previewAssign(t, ctx, rt, card, weekTail, seedPreviewUsage(t, db, ctx, scope, 1, weekTail, 3))
	previewAssign(t, ctx, rt, card, firstFive, seedPreviewUsage(t, db, ctx, scope, 1, firstFive, 5))

	got := requireWindowPreview(t, ctx, rt, scope, card.CardID, now, RequestWindowReady)
	assertPreviewWindow(t, got.FiveHour, Window5h, firstFive, firstFive.Add(Period5h), 40, 5, 35)
	assertPreviewWindow(t, got.SevenDay, Window7d, weekTail, weekTail.Add(Period7d), 200, 8, 192)

	// At the exact next weekly boundary only usage in the new cycle counts.
	nextWeek := weekTail.Add(Period7d)
	nextFive := fiveTail.Add(nextWeek.Sub(fiveTail) / Period5h * Period5h)
	previewAssign(t, ctx, rt, card, nextWeek, seedPreviewUsage(t, db, ctx, scope, 1, nextWeek, 11))
	got = requireWindowPreview(t, ctx, rt, scope, card.CardID, nextWeek, RequestWindowReady)
	assertPreviewWindow(t, got.FiveHour, Window5h, nextFive, nextFive.Add(Period5h), 40, 11, 29)
	assertPreviewWindow(t, got.SevenDay, Window7d, nextWeek, nextWeek.Add(Period7d), 200, 11, 189)
	for _, want := range []CardWindow{five, week} {
		stored, err := rt.WindowAtTime(ctx, card.CardID, want.WindowKind, want.StartsAt)
		assertVerifiedOpenRow(t, stored, want, err)
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 2)
}

func TestPreviewRequestWindowsExactScopeAndLockedCapacityPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	start := now.Add(-time.Hour)
	stored := insertPreviewWindow(t, ctx, rt, card, Window5h, start, start.Add(Period5h), CoverageVerified, 17)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, start, 45)
	other, err := rt.CreateCard(ctx, Card{UserID: card.UserID, Ordinal: 2, EffectiveAt: start, ExpiresAt: card.ExpiresAt,
		EvidenceRef: "t:projection:other-card"})
	if err != nil {
		t.Fatal(err)
	}
	seedSelectionPointer(t, ctx, rt, other, now)
	previewAssign(t, ctx, rt, card, start, seedPreviewUsage(t, db, ctx, scope, 1, start, 12))
	previewAssign(t, ctx, rt, card, start, seedPreviewUsage(t, db, ctx, scope, 2, start, 8))
	previewAssign(t, ctx, rt, other, start, seedPreviewUsage(t, db, ctx, scope, 2, start, 100))
	// Neither an unrelated same-user tuple nor a different tenant poisons
	// coverage. A concrete mismatch suffices even with a NULL second dimension.
	previewAssign(t, ctx, rt, card, start, seedPreviewUsage(t, db, ctx, RequestWindowScope{card.UserID, int64Ptr(*scope.SubscriptionID + 1), scope.GroupID}, 1, start, 100))
	seedPreviewUsage(t, db, ctx, RequestWindowScope{card.UserID, nil, scope.GroupID + 1}, 1, start, 100)
	seedPreviewUsage(t, db, ctx, RequestWindowScope{card.UserID, int64Ptr(*scope.SubscriptionID + 1), 0}, 1, start, 100)
	seedPreviewUsage(t, db, ctx, previewFixtureScope(seedUserOnly(t, db, ctx)), 1, start, 100)
	got := requireWindowPreview(t, ctx, rt, scope, card.CardID, now, RequestWindowBlocked)
	assertPreviewWindow(t, got.FiveHour, Window5h, start, start.Add(Period5h), 17, 20, 0)
	assertPreviewWindow(t, got.SevenDay, Window7d, card.EffectiveAt, card.EffectiveAt.Add(Period7d), 200, 20, 180)
	if !reflect.DeepEqual(got.Blocked, []BlockReason{BlockFiveExhausted}) {
		t.Fatalf("wrong exhaustion reasons: %+v", got)
	}

	unknown := seedPreviewUsage(t, db, ctx, scope, 2, start, 1)
	assertIncomplete := func() {
		t.Helper()
		got := requireWindowPreview(t, ctx, rt, scope, card.CardID, now, RequestWindowPending)
		if got.FiveHour != nil || got.SevenDay != nil || len(got.Blocked) != 0 ||
			!reflect.DeepEqual(got.PendingReasons, []string{"5h:usage_unverified", "7d:usage_unverified"}) {
			t.Fatalf("incomplete scope was treated as known: %+v", got)
		}
	}
	assertIncomplete() // exact native tuple without attribution
	if _, _, err := rt.AttributionForLog(ctx, unknown); err != sql.ErrNoRows {
		t.Fatalf("expected no assigned attribution for the source log (sql.ErrNoRows), got %v", err)
	}
	previewAssign(t, ctx, rt, other, start, unknown)
	requireWindowPreview(t, ctx, rt, scope, card.CardID, now, RequestWindowBlocked)

	for _, legacy := range []RequestWindowScope{
		{card.UserID, nil, scope.GroupID},
		{card.UserID, scope.SubscriptionID, 0},
	} {
		id := seedPreviewUsage(t, db, ctx, legacy, 2, start, 1)
		previewAssign(t, ctx, rt, other, start, id)
		assertIncomplete() // assignment doesn't prove either missing native dimension
		if _, err := db.ExecContext(ctx, `UPDATE public.usage_logs SET subscription_id=$1, group_id=$2 WHERE id=$3`, *scope.SubscriptionID, scope.GroupID, id); err != nil {
			t.Fatal(err)
		}
		requireWindowPreview(t, ctx, rt, scope, card.CardID, now, RequestWindowBlocked)
	}
	row, err := rt.WindowAtTime(ctx, card.CardID, Window5h, now)
	assertVerifiedOpenRow(t, row, stored, err)
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 1)
	assertSelectionPointer(t, ctx, rt, card.UserID, other.CardID)
}

func TestPreviewRequestWindowsBoundaryAndPolicyPendingPG(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reasons []string
	}{
		{"unverified predecessor", []string{"5h:untrusted_window_boundary"}},
		{"unverified covering", []string{"5h:untrusted_window_boundary"}},
		{"future overlap", []string{"5h:window_overlap"}},
		{"missing plan policy", []string{"5h:capacity_unverified", "7d:capacity_unverified"}},
		{"nil plan falls back to default policy", []string{"7d:capacity_unverified"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, ctx, rt, now, card := seedVerifiedOpenCard(t)
			var stored []CardWindow
			switch tc.name {
			case "missing plan policy":
				// Other plans in settings must not provide a fallback.
				publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode+"-other", card.EffectiveAt, 30)
			case "nil plan falls back to default policy":
				if _, err := db.ExecContext(ctx, `UPDATE hosting.card SET plan_code=NULL WHERE card_id=$1`, card.CardID); err != nil {
					t.Fatal(err)
				}
				publishPreviewPolicy(t, db, ctx, rt, "default", card.EffectiveAt.Add(time.Microsecond), 30)
			default:
				publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
			}
			switch tc.name {
			case "unverified predecessor":
				stored = append(stored,
					insertPreviewWindow(t, ctx, rt, card, Window5h, now.Add(-11*time.Hour), now.Add(-6*time.Hour), CoverageVerified, 17),
					insertPreviewWindow(t, ctx, rt, card, Window5h, now.Add(-6*time.Hour), now.Add(-time.Hour), CoverageUnverified, 17))
			case "unverified covering":
				stored = append(stored, insertPreviewWindow(t, ctx, rt, card, Window5h, now.Add(-time.Hour), now.Add(4*time.Hour), CoverageUnverified, 17))
			case "future overlap":
				// No row covers now, but the inferred first-chain 5h cycle
				// ends at now+1h and crosses this already recorded boundary.
				stored = append(stored, insertPreviewWindow(t, ctx, rt, card, Window5h, now.Add(30*time.Minute), now.Add(330*time.Minute), CoverageVerified, 17))
			}
			got := requireWindowPreview(t, ctx, rt, previewFixtureScope(card.UserID), card.CardID, now, RequestWindowPending)
			if tc.name == "nil plan falls back to default policy" {
				if got.FiveHour == nil || got.FiveHour.CapacityUSD == nil || *got.FiveHour.CapacityUSD != 30 ||
					got.SevenDay != nil || !reflect.DeepEqual(got.PendingReasons, tc.reasons) {
					t.Fatalf("unexpected pending preview: %+v", got)
				}
			} else if got.FiveHour != nil || (got.SevenDay == nil) != (len(tc.reasons) == 2) || !reflect.DeepEqual(got.PendingReasons, tc.reasons) {
				t.Fatalf("unexpected pending preview: %+v", got)
			}
			for _, want := range stored {
				row, err := rt.WindowAtTime(ctx, card.CardID, want.WindowKind, want.StartsAt)
				assertVerifiedOpenRow(t, row, want, err)
			}
			assertVerifiedOpenCount(t, db, ctx, card.CardID, len(stored))
		})
	}
}

func publishPreviewPolicy(t *testing.T, db *sql.DB, ctx context.Context, rt *Runtime, plan string, effectiveAt time.Time, capacity5h float64) {
	t.Helper()
	versions, err := rt.ListPolicyVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(append(versions, PolicyVersion{
		PolicyID:      int64(len(versions) + 1),
		PlanCode:      plan,
		Capacity5hUSD: capacity5h,
		Capacity7dUSD: 200,
		EffectiveAt:   effectiveAt,
		PublishedAt:   effectiveAt,
		PublishedBy:   "test",
		EvidenceRef:   "t:projection:policy",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO public.settings(key,value,updated_at) VALUES($1,$2,$3)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, settingsKey, string(value), effectiveAt); err != nil {
		t.Fatal(err)
	}
}

func previewFixtureScope(userID int64) RequestWindowScope {
	return RequestWindowScope{UserID: userID, SubscriptionID: int64Ptr(1), GroupID: 1}
}

func seedPreviewUsage(t *testing.T, db *sql.DB, ctx context.Context, scope RequestWindowScope, keyID int64, at time.Time, cost float64) int64 {
	t.Helper()
	id := seedUsage(t, db, ctx, scope.UserID, at, cost)
	if _, err := db.ExecContext(ctx, `UPDATE public.usage_logs SET subscription_id=NULLIF($1::bigint,0),
		group_id=NULLIF($2::bigint,0), api_key_id=$3, total_cost=999 WHERE id=$4`, scope.SubscriptionID, scope.GroupID, keyID, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func previewAssign(t *testing.T, ctx context.Context, rt *Runtime, card Card, at time.Time, id int64) {
	t.Helper()
	if err := rt.AssignAttribution(ctx, id, card, at, "t:projection:usage", at); err != nil {
		t.Fatal(err)
	}
}

func insertPreviewWindow(t *testing.T, ctx context.Context, rt *Runtime, card Card, kind WindowKind, start, end time.Time, coverage CoverageStatus, capacity float64) CardWindow {
	t.Helper()
	w := CardWindow{CardID: card.CardID, WindowKind: kind, StartsAt: start, EndsAt: end, CapacityUSD: &capacity,
		CoverageStatus: coverage, EvidenceRef: "t:projection:boundary"}
	var err error
	w.WindowID, err = rt.InsertWindow(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func requireWindowPreview(t *testing.T, ctx context.Context, rt *Runtime, scope RequestWindowScope, cardID int64, at time.Time, status RequestWindowStatus) RequestWindowDecision {
	t.Helper()
	got, err := rt.PreviewRequestWindows(ctx, scope, cardID, at)
	if err != nil || got.Status != status {
		t.Fatalf("preview: got %+v, %v; want %q", got, err, status)
	}
	return got
}

func assertPreviewWindow(t *testing.T, got *WindowState, kind WindowKind, start, end time.Time, capacity, used, remaining float64) {
	t.Helper()
	if got == nil || got.Kind != kind || got.Pending || got.Coverage != CoverageVerified ||
		!got.StartsAt.Equal(start) || !got.EndsAt.Equal(end) || got.CapacityUSD == nil || *got.CapacityUSD != capacity ||
		got.UsedUSD != used || got.RemainingUSD != remaining {
		t.Fatalf("%s: got %+v; want [%v,%v) capacity=%v used=%v remaining=%v", kind, got, start, end, capacity, used, remaining)
	}
}
