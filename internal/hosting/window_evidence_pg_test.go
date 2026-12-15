package hosting

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

type windowEvidenceRows struct {
	windows      string
	attributions string
}

// Include all of the fixture user's windows and attribution rows, including
// those on another card. xmin also catches updates that preserve values.
func snapshotWindowEvidenceRows(t *testing.T, ctx context.Context, db *sql.DB, userID int64) windowEvidenceRows {
	t.Helper()
	var rows windowEvidenceRows
	err := db.QueryRowContext(ctx, `SELECT
		(SELECT COALESCE(jsonb_agg(to_jsonb(w) || jsonb_build_object('xmin', w.xmin::text) ORDER BY w.window_id), '[]'::jsonb)::text
		 FROM hosting.card_window w JOIN hosting.card c ON c.card_id=w.card_id WHERE c.user_id=$1),
		(SELECT COALESCE(jsonb_agg(to_jsonb(a) || jsonb_build_object('xmin', a.xmin::text) ORDER BY a.usage_log_id), '[]'::jsonb)::text
		 FROM hosting.usage_attribution a JOIN public.usage_logs u ON u.id=a.usage_log_id WHERE u.user_id=$1)`, userID).
		Scan(&rows.windows, &rows.attributions)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func readFixtureWindowEvidence(t *testing.T, ctx context.Context, db *sql.DB, userID int64, card Card, kind WindowKind, now time.Time, expected *windowEvidenceBounds) (windowEvidenceReport, error) {
	t.Helper()
	before := snapshotWindowEvidenceRows(t, ctx, db, card.UserID)
	got, err := reconcileWindowEvidence(ctx, db, userID, card.CardID, kind, now, expected)
	if after := snapshotWindowEvidenceRows(t, ctx, db, card.UserID); after != before {
		t.Fatal("reconciliation changed window or attribution rows")
	}
	return got, err
}

func assertWindowEvidenceState(t *testing.T, ctx context.Context, rt *Runtime, card Card, kind WindowKind, now time.Time, want windowEvidenceReport) {
	t.Helper()
	state, err := rt.WindowState(ctx, card.CardID, kind, now)
	if err != nil || (state == nil) != (want.Status == windowEvidenceMissing) ||
		(state != nil && !state.Pending) != want.WindowStateTrusted {
		t.Fatalf("WindowState differs from reconciliation: state=%+v report=%+v err=%v", state, want, err)
	}
}

func TestReconcileWindowEvidenceMissing(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, true)
	expected := windowEvidenceBounds{StartsAt: card.EffectiveAt, EndsAt: card.EffectiveAt.Add(Period7d)}
	got, err := readFixtureWindowEvidence(t, ctx, db, card.UserID, card, Window7d, now, &expected)
	want := windowEvidenceReport{Status: windowEvidenceMissing, BoundaryProvided: true, Boundary: windowBoundaryUnknown}
	if err != nil || got != want {
		t.Fatalf("missing window: got %+v, %v; want %+v", got, err, want)
	}
	assertWindowEvidenceState(t, ctx, rt, card, Window7d, now, got)
}

func TestReconcileWindowEvidenceStoredAmountWithoutCoverageLabel(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, false)
	seedSelectionUsage(t, ctx, db, rt, card, now.Add(-time.Minute), now, 7)
	if _, err := db.ExecContext(ctx, `UPDATE hosting.card_window SET coverage_status='unverified' WHERE card_id=$1 AND window_kind='7d'`, card.CardID); err != nil {
		t.Fatal(err)
	}
	got, err := readFixtureWindowEvidence(t, ctx, db, card.UserID, card, Window7d, now, nil)
	want := windowEvidenceReport{
		Status: windowEvidencePending, Boundary: windowBoundaryUnknown, EvidenceRefPresent: true,
		StartWithinCardTerm: true, StoredCapacityUsable: true, AttributionComplete: true,
	}
	if err != nil || got != want {
		t.Fatalf("unverified stored amount: got %+v, %v; want %+v", got, err, want)
	}
	assertWindowEvidenceState(t, ctx, rt, card, Window7d, now, got)
}

func TestReconcileWindowEvidenceVerifiedThenLateUnassigned(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, false)
	other := seedRequestGateCard(t, ctx, rt, card.UserID, 2, card.EffectiveAt, false)
	at := now.Add(-time.Minute)
	logID := seedUsage(t, db, ctx, card.UserID, at, 7)
	if err := rt.AssignAttribution(ctx, logID, other, at, "t:window-evidence:other-card", now); err != nil {
		t.Fatal(err)
	}
	want := windowEvidenceReport{
		Status: windowEvidenceTrusted, Boundary: windowBoundaryUnknown, CoverageVerified: true,
		EvidenceRefPresent: true, StartWithinCardTerm: true, StoredCapacityUsable: true,
		AttributionComplete: true, WindowStateTrusted: true,
	}
	got, err := readFixtureWindowEvidence(t, ctx, db, card.UserID, card, Window5h, now, nil)
	if err != nil || got != want {
		t.Fatalf("legal assignment to another card must not block: got %+v, %v; want %+v", got, err, want)
	}
	assertWindowEvidenceState(t, ctx, rt, card, Window5h, now, got)

	// This row arrived after the first read but occurred inside the same window.
	seedUsage(t, db, ctx, card.UserID, now.Add(-2*time.Minute), 4)
	want.Status = windowEvidencePending
	want.AttributionComplete = false
	want.WindowStateTrusted = false
	got, err = readFixtureWindowEvidence(t, ctx, db, card.UserID, card, Window5h, now, nil)
	if err != nil || got != want {
		t.Fatalf("late unassigned usage must not count as verified zero: got %+v, %v; want %+v", got, err, want)
	}
	assertWindowEvidenceState(t, ctx, rt, card, Window5h, now, got)
}

func TestReconcileWindowEvidenceBoundaryConflict(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, false)
	start := card.EffectiveAt.Add(24 * time.Hour)
	expected := windowEvidenceBounds{StartsAt: start, EndsAt: start.Add(Period5h)}
	want := windowEvidenceReport{
		Status: windowEvidenceTrusted, BoundaryProvided: true, Boundary: windowBoundaryMatch,
		CoverageVerified: true, EvidenceRefPresent: true, StartWithinCardTerm: true,
		StoredCapacityUsable: true, AttributionComplete: true, WindowStateTrusted: true,
	}
	got, err := readFixtureWindowEvidence(t, ctx, db, card.UserID, card, Window5h, now, &expected)
	if err != nil || got != want {
		t.Fatalf("matching external bounds: got %+v, %v; want %+v", got, err, want)
	}
	assertWindowEvidenceState(t, ctx, rt, card, Window5h, now, got)

	expected.StartsAt = expected.StartsAt.Add(time.Minute)
	want.Boundary = windowBoundaryConflict
	want.Status = windowEvidencePending
	got, err = readFixtureWindowEvidence(t, ctx, db, card.UserID, card, Window5h, now, &expected)
	if err != nil || got != want {
		t.Fatalf("conflicting external bounds: got %+v, %v; want %+v", got, err, want)
	}
	assertWindowEvidenceState(t, ctx, rt, card, Window5h, now, got)
}

func TestReconcileWindowEvidenceForeignAndMissingCardAreOpaque(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, false)
	seedSelectionUsage(t, ctx, db, rt, card, now.Add(-time.Minute), now, 7)
	caller := seedUserOnly(t, db, ctx)
	expected := windowEvidenceBounds{StartsAt: card.EffectiveAt, EndsAt: card.EffectiveAt.Add(Period7d)}
	foreign, foreignErr := readFixtureWindowEvidence(t, ctx, db, caller, card, Window7d, now, &expected)
	missing, missingErr := reconcileWindowEvidence(ctx, db, caller, 1<<63-1, Window7d, now, &expected)
	if foreignErr != ErrCardNotFound || missingErr != foreignErr || foreign != (windowEvidenceReport{}) || missing != foreign {
		t.Fatalf("foreign and missing cards must return the same opaque result: foreign=%+v/%v missing=%+v/%v", foreign, foreignErr, missing, missingErr)
	}
}

func TestReconcileWindowEvidenceMissingStoredCapacity(t *testing.T) {
	ctx, db, rt, card, now := alignmentFixture(t, false)
	if _, err := db.ExecContext(ctx, `UPDATE hosting.card_window SET capacity_usd=NULL, coverage_status='unverified' WHERE card_id=$1 AND window_kind='5h'`, card.CardID); err != nil {
		t.Fatal(err)
	}
	got, err := readFixtureWindowEvidence(t, ctx, db, card.UserID, card, Window5h, now, nil)
	want := windowEvidenceReport{
		Status: windowEvidencePending, Boundary: windowBoundaryUnknown, EvidenceRefPresent: true,
		StartWithinCardTerm: true, AttributionComplete: true,
	}
	if err != nil || got != want {
		t.Fatalf("missing stored capacity must not be replaced: got %+v, %v; want %+v", got, err, want)
	}
	assertWindowEvidenceState(t, ctx, rt, card, Window5h, now, got)
}

func TestReconcileWindowEvidenceRejectsInvalidObservationAndTerm(t *testing.T) {
	ctx, db, _, card, now := alignmentFixture(t, false)
	checkTerm := func(observedAt time.Time) {
		t.Helper()
		got, err := readFixtureWindowEvidence(t, ctx, db, card.UserID, card, Window7d, observedAt, nil)
		if !errors.Is(err, ErrCardExpired) || got != (windowEvidenceReport{}) {
			t.Fatalf("unusable card term: got %+v, %v", got, err)
		}
	}
	checkTerm(card.EffectiveAt.Add(-time.Second))
	if _, err := db.ExecContext(ctx, `UPDATE hosting.card SET expires_at=$2 WHERE card_id=$1`, card.CardID, now); err != nil {
		t.Fatal(err)
	}
	checkTerm(now) // expiry is exclusive even when a window still covers now
	if _, err := db.ExecContext(ctx, `UPDATE hosting.card SET expires_at=NULL WHERE card_id=$1`, card.CardID); err != nil {
		t.Fatal(err)
	}
	checkTerm(now)

	for _, observedAt := range []time.Time{{}, time.Now().Add(time.Hour)} {
		got, err := readFixtureWindowEvidence(t, ctx, db, card.UserID, card, Window7d, observedAt, nil)
		if err == nil || errors.Is(err, ErrCardExpired) || got != (windowEvidenceReport{}) {
			t.Fatalf("invalid observation: got %+v, %v", got, err)
		}
	}
}
