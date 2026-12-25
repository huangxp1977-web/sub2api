package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

func TestRecoverSettledUsageExactIDPG(t *testing.T) {
	db, ctx, rt, _, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	at := card.EffectiveAt.Add(time.Hour)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: at.Add(-time.Minute)}
	// The two rows share the authorized tuple and native timestamp. Only the
	// newly inserted ID is checkpointed in the settlement transaction.
	other := seedPreviewUsage(t, db, ctx, scope, 1, at, 7)
	otherBefore := settledUsageSnapshot(t, ctx, db, other)
	tx := beginSettledUsage(t, db, ctx)
	id := insertRecoveryUsage(t, ctx, tx, other)
	if err := CheckpointSettledUsage(ctx, tx, scope, id, frozen); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	before := settledUsageSnapshot(t, ctx, db, id)
	evidence := assertRecoveryIntent(t, ctx, db, id, frozen)
	if got, err := RecoverSettledUsage(ctx, db, scope, other); !errors.Is(err, ErrRecordIntentMissing) || got != (SettledUsageResult{}) {
		t.Fatalf("same-scope ID without a checkpoint: %+v, %v", got, err)
	}
	got, err := RecoverSettledUsage(ctx, db, scope, id)
	if err != nil || got.Status != AttrAssigned || got.CardID != card.CardID || got.PendingReason != "" {
		t.Fatalf("recover exact ID: %+v, %v", got, err)
	}
	gotCard, gotAt, err := rt.AttributionForLog(ctx, id)
	if err != nil || gotCard != card.CardID || !gotAt.Equal(at) {
		t.Fatalf("assignment: card=%d at=%v err=%v", gotCard, gotAt, err)
	}
	var assignedEvidence string
	if err := db.QueryRowContext(ctx, `SELECT evidence_ref FROM hosting.usage_attribution WHERE usage_log_id=$1`, id).Scan(&assignedEvidence); err != nil || assignedEvidence != evidence {
		t.Fatalf("assignment evidence: got %q, want %q, err=%v", assignedEvidence, evidence, err)
	}
	assertNoRecoveryAttribution(t, ctx, db, other)
	if settledUsageSnapshot(t, ctx, db, id) != before || settledUsageSnapshot(t, ctx, db, other) != otherBefore {
		t.Fatal("recovery changed a native usage row")
	}
	assertSelectionPointer(t, ctx, rt, card.UserID, 0)
}

func TestRecoverSettledUsageOutOfScopePG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	id := seedPreviewUsage(t, db, ctx, scope, 1, now, 7)
	before := settledUsageSnapshot(t, ctx, db, id)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: now}
	foreign := scope
	foreign.GroupID++
	tx := beginSettledUsage(t, db, ctx)
	if err := CheckpointSettledUsage(ctx, tx, foreign, id, frozen); !errors.Is(err, ErrAttributionConflict) {
		t.Fatalf("out-of-scope checkpoint: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertNoRecoveryAttribution(t, ctx, db, id)
	commitRecoveryCheckpoint(t, db, ctx, scope, id, frozen)
	assertRecoveryIntent(t, ctx, db, id, frozen)
	intent := recoveryAttributionSnapshot(t, ctx, db, id)
	for _, foreign := range []RequestWindowScope{
		{UserID: scope.UserID + 1, SubscriptionID: scope.SubscriptionID, GroupID: scope.GroupID},
		{UserID: scope.UserID, SubscriptionID: int64Ptr(*scope.SubscriptionID + 1), GroupID: scope.GroupID},
		foreign,
	} {
		if got, err := RecoverSettledUsage(ctx, db, foreign, id); !errors.Is(err, ErrInvalidEvent) || got != (SettledUsageResult{}) {
			t.Fatalf("out-of-scope recovery for %+v: %+v, %v", foreign, got, err)
		}
	}
	if recoveryAttributionSnapshot(t, ctx, db, id) != intent || settledUsageSnapshot(t, ctx, db, id) != before {
		t.Fatal("out-of-scope operation changed the native row or checkpoint")
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
	assertSelectionPointer(t, ctx, rt, card.UserID, 0)
}

func TestRecoverSettledUsageRolledBackCheckpointPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	id := seedPreviewUsage(t, db, ctx, scope, 1, now, 7)
	before := settledUsageSnapshot(t, ctx, db, id)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: now}
	tx := beginSettledUsage(t, db, ctx)
	newID := insertRecoveryUsage(t, ctx, tx, id)
	// Check rollback independently of native row visibility as well as when
	// checkpoint and native insert share the transaction.
	for _, logID := range []int64{id, newID} {
		if err := CheckpointSettledUsage(ctx, tx, scope, logID, frozen); err != nil {
			t.Fatal(err)
		}
		assertRecoveryIntent(t, ctx, tx, logID, frozen)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, logID := range []int64{id, newID} {
		assertNoRecoveryAttribution(t, ctx, db, logID)
	}
	if got, err := RecoverSettledUsage(ctx, db, scope, id); !errors.Is(err, ErrRecordIntentMissing) || got != (SettledUsageResult{}) {
		t.Fatalf("recover after checkpoint rollback: %+v, %v", got, err)
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM public.usage_logs WHERE id=$1)`, newID).Scan(&exists); err != nil || exists {
		t.Fatalf("new native row escaped rollback: %v, %v", exists, err)
	}
	if settledUsageSnapshot(t, ctx, db, id) != before {
		t.Fatal("rollback or recovery changed the existing native row")
	}
	assertNoRecoveryAttribution(t, ctx, db, id)
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
	assertSelectionPointer(t, ctx, rt, card.UserID, 0)
}

func TestRecoverSettledUsageAcrossExpiryPG(t *testing.T) {
	db, ctx, rt, _, original := seedVerifiedOpenCardWithExpiry(t, time.Hour)
	at := *original.ExpiresAt // also the end of the candidate 5h window
	start := at.Add(-Period5h)
	insertPreviewWindow(t, ctx, rt, original, Window5h, start.Add(-Period5h), start, CoverageVerified, 30)
	publishPreviewPolicy(t, db, ctx, rt, *original.PlanCode, original.EffectiveAt, 30)
	nextExpiry := at.Add(24 * time.Hour)
	successor, err := rt.CreateCard(ctx, Card{UserID: original.UserID, Ordinal: 2, PlanCode: original.PlanCode,
		EffectiveAt: at, ExpiresAt: &nextExpiry, EvidenceRef: "t:recovery:successor"})
	if err != nil {
		t.Fatal(err)
	}
	seedSelectionPointer(t, ctx, rt, successor, at)
	scope := previewFixtureScope(original.UserID)
	id := seedPreviewUsage(t, db, ctx, scope, 1, at, 7)
	before := settledUsageSnapshot(t, ctx, db, id)
	admitted := at.Add(-time.Microsecond)
	frozen := RequestAdmission{userID: original.UserID, cardID: original.CardID, admittedAt: admitted}
	evidence := recordIntentEvidence(id, frozen)
	if _, err := db.ExecContext(ctx, `INSERT INTO hosting.usage_attribution
		(usage_log_id, card_id, status, evidence_ref, assigned_at) VALUES ($1,$2,'assigned',$3,transaction_timestamp())`,
		id, original.CardID, evidence); err == nil {
		t.Fatal("raw cross-expiry INSERT accepted fabricated evidence")
	}
	assertNoRecoveryAttribution(t, ctx, db, id)
	commitRecoveryCheckpoint(t, db, ctx, scope, id, frozen)
	assertRecoveryIntent(t, ctx, db, id, frozen)
	preflight, err := InspectRecordRecovery(ctx, db, scope, []int64{id})
	if err != nil || len(preflight) != 1 || preflight[0].Status != RecordRecoveryEligible || preflight[0].CardID != original.CardID {
		t.Fatalf("preflight: %+v, %v", preflight, err)
	}
	unresolved, err := rt.PreviewRequestWindows(ctx, scope, original.CardID, admitted)
	if err != nil || unresolved.Status != RequestWindowPending || len(unresolved.PendingReasons) != 2 {
		t.Fatalf("durable but unpromoted checkpoint must leave both original windows pending: %+v, %v", unresolved, err)
	}
	if used, err := rt.WindowUsed(ctx, original.CardID, start, at, "actual_cost"); err != nil || used != 0 {
		t.Fatalf("pending checkpoint must not count as assigned spend: %v, %v", used, err)
	}
	want, err := RecoverSettledUsage(ctx, db, scope, id)
	if err != nil || want.Status != AttrAssigned || want.CardID != original.CardID ||
		want.FiveHour.WindowID <= 0 || want.SevenDay.WindowID <= 0 {
		t.Fatalf("cross-expiry settlement: %+v, %v", want, err)
	}
	readback, err := InspectRecordRecovery(ctx, db, scope, []int64{id})
	if err != nil || len(readback) != 1 || !readback[0].ProvesAssignmentOf(preflight[0]) {
		t.Fatalf("assignment readback: %+v, %v", readback, err)
	}
	assigned := recoveryAttributionSnapshot(t, ctx, db, id)
	for _, tc := range []struct {
		name  string
		query string
		args  []any
	}{
		{"usage_at at expiry", `UPDATE hosting.usage_attribution SET usage_at=$2 WHERE usage_log_id=$1`, []any{id, at}},
		{"usage_at cleared on cross-expiry row", `UPDATE hosting.usage_attribution SET usage_at=NULL WHERE usage_log_id=$1`, []any{id}},
	} {
		var pgErr *pq.Error
		if _, err := db.ExecContext(ctx, tc.query, tc.args...); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("%s: expected 23514 from check_usage_attribution(), got %v", tc.name, err)
		}
	}
	if got, err := RecoverSettledUsage(ctx, db, scope, id); err != nil || got != want {
		t.Fatalf("cross-expiry replay: got %+v, %v, want %+v", got, err, want)
	}
	if cardID, gotAt, err := rt.AttributionForLog(ctx, id); err != nil || cardID != original.CardID || !gotAt.Equal(admitted) {
		t.Fatalf("effective attribution: card=%d at=%v err=%v", cardID, gotAt, err)
	}
	projection, err := rt.PreviewRequestWindows(ctx, scope, original.CardID, admitted)
	if err != nil || projection.Status != RequestWindowReady || projection.FiveHour == nil || projection.SevenDay == nil ||
		projection.FiveHour.UsedUSD != 7 || projection.SevenDay.UsedUSD != 7 {
		t.Fatalf("scoped spend: %+v, %v", projection, err)
	}
	for _, kind := range []WindowKind{Window5h, Window7d} {
		state, err := rt.WindowState(ctx, original.CardID, kind, admitted)
		if err != nil || state == nil || state.Pending || state.UsedUSD != 7 {
			t.Fatalf("%s reader spend: %+v, %v", kind, state, err)
		}
		if used, err := rt.WindowUsed(ctx, original.CardID, state.StartsAt, state.EndsAt, "actual_cost"); err != nil || used != 7 {
			t.Fatalf("%s attributed spend: %v, %v", kind, used, err)
		}
	}
	if settledUsageSnapshot(t, ctx, db, id) != before || recoveryAttributionSnapshot(t, ctx, db, id) != assigned {
		t.Fatal("cross-expiry recovery or replay changed the native row or canonical assignment")
	}
	assertVerifiedOpenCount(t, db, ctx, original.CardID, 3)
	assertVerifiedOpenCount(t, db, ctx, successor.CardID, 0)
	assertSelectionPointer(t, ctx, rt, scope.UserID, successor.CardID)
}

func TestRecoverSettledUsageTransientAssignmentFailurePG(t *testing.T) {
	db, ctx, rt, _, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	at := card.EffectiveAt.Add(time.Hour)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	id := seedPreviewUsage(t, db, ctx, scope, 1, at, 7)
	before := settledUsageSnapshot(t, ctx, db, id)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: at.Add(-time.Minute)}
	commitRecoveryCheckpoint(t, db, ctx, scope, id, frozen)

	// Reject only this assignment, after recovery has deleted its pending
	// intent. Rolling back the failed attempt must restore the intent.
	const constraint = "test_recovery_assignment_failure"
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE hosting.usage_attribution ADD CONSTRAINT %s
		CHECK (usage_log_id <> %d OR status <> 'assigned')`, constraint, id)); err != nil {
		t.Fatal(err)
	}
	if got, err := RecoverSettledUsage(ctx, db, scope, id); err == nil || !strings.Contains(err.Error(), constraint) || got != (SettledUsageResult{}) {
		t.Fatalf("injected assignment failure: %+v, %v", got, err)
	}
	assertRecoveryIntent(t, ctx, db, id, frozen)
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
	if _, err := db.ExecContext(ctx, `ALTER TABLE hosting.usage_attribution DROP CONSTRAINT `+constraint); err != nil {
		t.Fatal(err)
	}
	first, err := RecoverSettledUsage(ctx, db, scope, id)
	if err != nil || first.Status != AttrAssigned || first.CardID != card.CardID || first.PendingReason != "" ||
		first.FiveHour.WindowID <= 0 || first.SevenDay.WindowID <= 0 ||
		first.FiveHour.PendingReason != "" || first.SevenDay.PendingReason != "" {
		t.Fatalf("recover after assignment failure: %+v, %v", first, err)
	}
	assignment := recoveryAttributionSnapshot(t, ctx, db, id)
	for i := 0; i < 2; i++ {
		if got, err := RecoverSettledUsage(ctx, db, scope, id); err != nil || got != first {
			t.Fatalf("assigned replay %d: got %+v, %v, want %+v", i, got, err, first)
		}
	}
	if after := recoveryAttributionSnapshot(t, ctx, db, id); after != assignment {
		t.Fatalf("replay changed assignment: before=%s after=%s", assignment, after)
	}
	if settledUsageSnapshot(t, ctx, db, id) != before {
		t.Fatal("recovery or replay changed the native row")
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 2)
	assertSelectionPointer(t, ctx, rt, card.UserID, 0)
}

func insertRecoveryUsage(t *testing.T, ctx context.Context, tx *sql.Tx, template int64) int64 {
	t.Helper()
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO public.usage_logs OVERRIDING SYSTEM VALUE
		SELECT (jsonb_populate_record(NULL::public.usage_logs, to_jsonb(u) || jsonb_build_object(
		  'id', nextval(pg_get_serial_sequence('public.usage_logs', 'id')),
		  'request_id', 'record-recovery-' || u.id))).*
		FROM public.usage_logs u WHERE u.id=$1 RETURNING id`, template).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func commitRecoveryCheckpoint(t *testing.T, db *sql.DB, ctx context.Context, scope RequestWindowScope, id int64, frozen RequestAdmission) {
	t.Helper()
	tx := beginSettledUsage(t, db, ctx)
	if err := CheckpointSettledUsage(ctx, tx, scope, id, frozen); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func assertRecoveryIntent(t *testing.T, ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id int64, frozen RequestAdmission) string {
	t.Helper()
	var status AttributionStatus
	var reason, evidence sql.NullString
	var cardID sql.NullInt64
	var assignedAt sql.NullTime
	err := q.QueryRowContext(ctx, `SELECT status, pending_reason, evidence_ref, card_id, assigned_at
		FROM hosting.usage_attribution WHERE usage_log_id=$1`, id).Scan(&status, &reason, &evidence, &cardID, &assignedAt)
	want := fmt.Sprintf("hosting_record_v1/%d/%d/%s", id, frozen.CardID(), frozen.AdmittedAt().UTC().Format(time.RFC3339Nano))
	if err != nil || status != AttrPending || reason != (sql.NullString{String: "recording_intent_v1", Valid: true}) ||
		evidence != (sql.NullString{String: want, Valid: true}) || cardID.Valid || assignedAt.Valid {
		t.Fatalf("checkpoint %d: status=%s reason=%v evidence=%v (want %q) card=%v assigned_at=%v err=%v",
			id, status, reason, evidence, want, cardID, assignedAt, err)
	}
	return evidence.String
}

func recoveryAttributionSnapshot(t *testing.T, ctx context.Context, db *sql.DB, id int64) string {
	t.Helper()
	var row string
	if err := db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM hosting.usage_attribution a WHERE usage_log_id=$1`, id).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func assertNoRecoveryAttribution(t *testing.T, ctx context.Context, db *sql.DB, id int64) {
	t.Helper()
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosting.usage_attribution WHERE usage_log_id=$1)`, id).Scan(&exists); err != nil || exists {
		t.Fatalf("unexpected attribution for %d: exists=%v err=%v", id, exists, err)
	}
}
