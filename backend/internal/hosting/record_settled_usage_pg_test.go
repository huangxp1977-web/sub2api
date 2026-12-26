package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestRecordSettledUsageAssignAndReplayPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	fiveStart := now.Add(-time.Hour)
	prior := insertPreviewWindow(t, ctx, rt, card, Window5h, fiveStart.Add(-Period5h), fiveStart, CoverageVerified, 17)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, fiveStart, 40)
	id := seedPreviewUsage(t, db, ctx, scope, 2, now, 7)
	before := settledUsageSnapshot(t, ctx, db, id)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: fiveStart.Add(-time.Minute)}

	first := commitSettledUsage(t, db, ctx, scope, id, frozen)
	if first.Status != AttrAssigned || first.CardID != card.CardID || first.PendingReason != "" ||
		first.FiveHour.WindowID <= 0 || first.SevenDay.WindowID <= 0 ||
		first.FiveHour.PendingReason != "" || first.SevenDay.PendingReason != "" {
		t.Fatalf("record: %+v", first)
	}
	for _, token := range []RequestAdmission{frozen, {}} {
		if got := commitSettledUsage(t, db, ctx, scope, id, token); got != first {
			t.Fatalf("replay: got %+v, want %+v", got, first)
		}
	}
	if got := settledUsageSnapshot(t, ctx, db, id); got != before {
		t.Fatal("native usage log changed")
	}
	gotCard, gotAt, err := rt.AttributionForLog(ctx, id)
	if err != nil || gotCard != card.CardID || !gotAt.Equal(now) {
		t.Fatalf("attribution changed card or native timestamp: %d %v %v", gotCard, gotAt, err)
	}
	for _, want := range []struct {
		kind     WindowKind
		id       int64
		start    time.Time
		period   time.Duration
		capacity float64
	}{
		{Window5h, first.FiveHour.WindowID, fiveStart, Period5h, 40},
		{Window7d, first.SevenDay.WindowID, card.EffectiveAt, Period7d, 200},
	} {
		row, err := rt.WindowAtTime(ctx, card.CardID, want.kind, now)
		assertVerifiedOpenRow(t, row, CardWindow{WindowID: want.id, CardID: card.CardID, WindowKind: want.kind,
			StartsAt: want.start, EndsAt: want.start.Add(want.period), CapacityUSD: &want.capacity,
			CoverageStatus: CoverageVerified, EvidenceRef: fmt.Sprintf("settled_usage:%d:card:%d", id, card.CardID)}, err)
		used, err := rt.WindowUsed(ctx, card.CardID, row.StartsAt, row.EndsAt, "actual_cost")
		if err != nil || used != 7 {
			t.Fatalf("%s native spend: %v, %v", want.kind, used, err)
		}
	}
	row, err := rt.WindowAtTime(ctx, card.CardID, Window5h, prior.StartsAt)
	assertVerifiedOpenRow(t, row, prior, err)
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 3)
	assertSelectionPointer(t, ctx, rt, card.UserID, 0)

	other, err := rt.CreateCard(ctx, Card{UserID: card.UserID, Ordinal: 2, EffectiveAt: card.EffectiveAt,
		ExpiresAt: card.ExpiresAt, EvidenceRef: "t:settled:conflicting-card"})
	if err != nil {
		t.Fatal(err)
	}
	conflicting := frozen
	conflicting.cardID = other.CardID
	tx := beginSettledUsage(t, db, ctx)
	if got, err := RecordSettledUsage(ctx, tx, scope, id, conflicting); !errors.Is(err, ErrAttributionConflict) {
		t.Fatalf("conflicting card: %+v, %v", got, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := commitSettledUsage(t, db, ctx, scope, id, frozen); got != first {
		t.Fatalf("conflict changed canonical result: %+v", got)
	}
	assertVerifiedOpenCount(t, db, ctx, other.CardID, 0)
}

func TestRecordSettledUsageMissingCoveragePG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	start := now.Add(-time.Hour)
	locked := insertPreviewWindow(t, ctx, rt, card, Window5h, start, start.Add(Period5h), CoverageVerified, 17)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	// Include a different tuple outside the locked 5h window: a scoped read
	// can be complete even though a card-wide 7d row cannot be proven.
	uncoveredScope := scope
	uncoveredScope.GroupID++
	unknown := seedPreviewUsage(t, db, ctx, uncoveredScope, 1, now.Add(-2*time.Hour), 3)
	id := seedPreviewUsage(t, db, ctx, scope, 1, now, 7)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: now.Add(-time.Minute)}
	got := commitSettledUsage(t, db, ctx, scope, id, frozen)
	if got.Status != AttrAssigned || got.CardID != card.CardID || got.FiveHour != (SettledUsageWindow{WindowID: locked.WindowID}) ||
		got.SevenDay != (SettledUsageWindow{PendingReason: "usage_unverified"}) {
		t.Fatalf("coverage uncertainty changed attribution or the other window: %+v", got)
	}
	if _, _, err := rt.AttributionForLog(ctx, unknown); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("historical usage was assigned: %v", err)
	}
	row, err := rt.WindowAtTime(ctx, card.CardID, Window5h, now)
	assertVerifiedOpenRow(t, row, locked, err)
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 1)
}

func TestRecordSettledUsageUnprovenRenewalPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	id := seedPreviewUsage(t, db, ctx, scope, 1, now, 7)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: now.Add(-time.Minute)}
	got := commitSettledUsage(t, db, ctx, scope, id, frozen)
	if got.Status != AttrAssigned || got.CardID != card.CardID ||
		got.FiveHour != (SettledUsageWindow{PendingReason: "renewal_boundary_unverified"}) ||
		got.SevenDay.WindowID <= 0 || got.SevenDay.PendingReason != "" {
		t.Fatalf("unproven renewal should leave only 5h pending: %+v", got)
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 1)
}

func TestRecordSettledUsageRejectsForeignTuplePG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	id := seedPreviewUsage(t, db, ctx, scope, 1, now, 7)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: now}
	for _, tc := range []struct {
		scope  RequestWindowScope
		id     int64
		frozen RequestAdmission
	}{
		{previewFixtureScope(seedUserOnly(t, db, ctx)), id, RequestAdmission{}},
		{RequestWindowScope{scope.UserID, int64Ptr(*scope.SubscriptionID + 1), scope.GroupID}, id, frozen},
		{RequestWindowScope{scope.UserID, scope.SubscriptionID, scope.GroupID + 1}, id, frozen},
		{scope, id, RequestAdmission{userID: scope.UserID + 1, cardID: card.CardID, admittedAt: now}},
		{scope, id, RequestAdmission{userID: scope.UserID}},
		{scope, 0, frozen},
	} {
		tx := beginSettledUsage(t, db, ctx)
		if got, err := RecordSettledUsage(ctx, tx, tc.scope, tc.id, tc.frozen); !errors.Is(err, ErrInvalidEvent) || got != (SettledUsageResult{}) {
			t.Fatalf("accepted invalid tuple or token: %+v, %v", got, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM hosting.usage_attribution WHERE usage_log_id=$1`, id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rejected usage received attribution: %d, %v", count, err)
	}
	assertSelectionPointer(t, ctx, rt, card.UserID, 0)
}

func TestRecordSettledUsagePendingPG(t *testing.T) {
	db, ctx, rt, _, original := seedVerifiedOpenCard(t)
	nativeAt := *original.ExpiresAt
	nextExpiry := nativeAt.Add(24 * time.Hour)
	later, err := rt.CreateCard(ctx, Card{UserID: original.UserID, Ordinal: 2, PlanCode: original.PlanCode,
		EffectiveAt: nativeAt, ExpiresAt: &nextExpiry, EvidenceRef: "t:settled:later-card"})
	if err != nil {
		t.Fatal(err)
	}
	seedSelectionPointer(t, ctx, rt, later, nativeAt)
	scope := previewFixtureScope(original.UserID)
	for _, tc := range []struct {
		name   string
		reason string
		frozen RequestAdmission
	}{
		{"missing token", "missing_frozen_admission", RequestAdmission{}},
		{"outside original term", "native_usage_outside_frozen_card_term", RequestAdmission{
			userID: original.UserID, cardID: original.CardID, admittedAt: nativeAt.Add(-time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := seedPreviewUsage(t, db, ctx, scope, 1, nativeAt, 7)
			before := settledUsageSnapshot(t, ctx, db, id)
			want := SettledUsageResult{Status: AttrPending, PendingReason: tc.reason}
			for _, token := range []RequestAdmission{tc.frozen, {}} {
				if got := commitSettledUsage(t, db, ctx, scope, id, token); got != want {
					t.Fatalf("pending record or replay: got %+v, want %+v", got, want)
				}
			}
			if got := settledUsageSnapshot(t, ctx, db, id); got != before {
				t.Fatal("pending recording changed the native log")
			}
			if _, _, err := rt.AttributionForLog(ctx, id); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("pending usage acquired an assignment: %v", err)
			}
		})
	}
	assertVerifiedOpenCount(t, db, ctx, original.CardID, 0)
	assertVerifiedOpenCount(t, db, ctx, later.CardID, 0)
	assertSelectionPointer(t, ctx, rt, scope.UserID, later.CardID)
}

func TestRecordSettledUsageCallerRollbackPG(t *testing.T) {
	db, ctx, rt, _, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	at := card.EffectiveAt.Add(time.Hour)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	// Copy a native fixture outside the card term so the writer sees only the
	// new billable row, inserted in the very same transaction as the observation.
	template := seedPreviewUsage(t, db, ctx, scope, 1, card.EffectiveAt.Add(-time.Hour), 7)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: at}
	tx := beginSettledUsage(t, db, ctx)
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO public.usage_logs OVERRIDING SYSTEM VALUE
		SELECT (jsonb_populate_record(NULL::public.usage_logs, to_jsonb(u) || jsonb_build_object(
		  'id', nextval(pg_get_serial_sequence('public.usage_logs', 'id')),
		  'request_id', 'record-settled-rollback-' || u.id, 'created_at', $2::timestamptz))).*
		FROM public.usage_logs u WHERE u.id=$1 RETURNING id`, template, at).Scan(&id); err != nil {
		t.Fatal(err)
	}
	got, err := RecordSettledUsage(ctx, tx, scope, id, frozen)
	if err != nil || got.Status != AttrAssigned || got.FiveHour.WindowID <= 0 || got.SevenDay.WindowID <= 0 {
		t.Fatalf("before rollback: %+v, %v", got, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM public.usage_logs WHERE id=$1)
		OR EXISTS (SELECT 1 FROM hosting.usage_attribution WHERE usage_log_id=$1)`, id).Scan(&exists); err != nil || exists {
		t.Fatalf("native row or attribution escaped caller rollback: %v, %v", exists, err)
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
}

func beginSettledUsage(t *testing.T, db *sql.DB, ctx context.Context) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func commitSettledUsage(t *testing.T, db *sql.DB, ctx context.Context, scope RequestWindowScope, id int64, frozen RequestAdmission) SettledUsageResult {
	t.Helper()
	tx := beginSettledUsage(t, db, ctx)
	got, err := RecordSettledUsage(ctx, tx, scope, id, frozen)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return got
}

func settledUsageSnapshot(t *testing.T, ctx context.Context, db *sql.DB, id int64) string {
	t.Helper()
	var row string
	if err := db.QueryRowContext(ctx, `SELECT to_jsonb(u)::text FROM public.usage_logs u WHERE id=$1`, id).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}
