package hosting

import (
	"testing"
	"time"
)

func TestHostingObservationCaptureRecordCardPG(t *testing.T) {
	db, ctx, rt, _, _ := seedVerifiedOpenCard(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	uid := seedUserOnly(t, db, ctx)
	var now time.Time
	if err := db.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	start, end := now.Add(-time.Hour), now.Add(time.Hour)
	const group, other, key, backup, primary = 101, 102, 103, 104, 105
	exec(`INSERT INTO public.groups(id,status) VALUES ($1,'active'),($2,'active')`, group, other)
	exec(`INSERT INTO public.api_keys(id,user_id,group_id,status) VALUES ($1,$2,$3,'active')`, key, uid, group)
	exec(`INSERT INTO public.account_groups VALUES ($1,$3),($2,$3),($2,$4)`, backup, primary, group, other)
	// Subscription 900 deliberately does not exist; its ID is carried only
	// to verify the native settlement, never to determine qualification.
	scope := RequestWindowScope{UserID: uid, SubscriptionID: int64Ptr(900), GroupID: group}
	capture := func(account int64, want RecordIdentityStatus, cardID int64) RequestAdmission {
		t.Helper()
		got, status, err := CaptureRecordCard(ctx, db, scope, key, account)
		if err != nil || status != want || got.CardID() != cardID {
			t.Fatalf("card=%d status=%s err=%v want=%d/%s", got.CardID(), status, err, cardID, want)
		}
		if cardID > 0 && (!got.Valid() || got.UserID() != uid || got.AdmittedAt().Before(now)) {
			t.Fatalf("bad frozen card: %+v", got)
		}
		return got
	}
	capture(primary, RecordNoCard, 0)
	first, err := rt.CreateCard(ctx, Card{UserID: uid, Ordinal: 1, EffectiveAt: start, ExpiresAt: &end, EvidenceRef: "fixture:first"})
	if err != nil {
		t.Fatal(err)
	}
	capture(primary, RecordMatched, first.CardID)
	capture(backup, RecordMatched, first.CardID)
	capture(777, RecordIdentityConflict, 0)
	exec(`INSERT INTO public.api_keys(id,user_id,group_id,status,expires_at) VALUES ($1,$2,$3,'active',now()-interval '1 day')`, key+1, uid, other)
	capture(backup, RecordMatched, first.CardID)
	exec(`UPDATE public.api_keys SET expires_at=NULL WHERE id=$1`, key+1)
	capture(backup, RecordAmbiguous, 0)
	exec(`UPDATE public.api_keys SET group_id=$2 WHERE id=$1`, key+1, group)
	capture(primary, RecordMatched, first.CardID)
	exec(`UPDATE public.api_keys SET group_id=NULL WHERE id=$1`, key+1)
	capture(primary, RecordAmbiguous, 0)
	exec(`UPDATE public.api_keys SET deleted_at=now() WHERE id=$1`, key+1)
	// Checkpoint after a native ledger commit, using the final provider rather
	// than the first attempted provider. Never overwrite a request-time card.
	frozen := capture(primary, RecordMatched, first.CardID)
	id := seedPreviewUsage(t, db, ctx, scope, key, time.Now(), 3)
	exec(`UPDATE public.usage_logs SET account_id=$2 WHERE id=$1`, id, backup)
	before := settledUsageSnapshot(t, ctx, db, id)
	checkpoint := func(account int64, want RecordIdentityStatus) {
		t.Helper()
		status, err := CheckpointNativeRecordUsage(ctx, db, scope, id, key, account, frozen)
		if err != nil || status != want {
			t.Fatalf("native checkpoint status=%s err=%v want=%s", status, err, want)
		}
	}
	checkpoint(primary, RecordIdentityConflict) // candidate, but not the settled provider
	exec(`UPDATE public.api_keys SET group_id=$2 WHERE id=$1`, key, other)
	checkpoint(backup, RecordIdentityConflict)
	exec(`UPDATE public.api_keys SET group_id=$2 WHERE id=$1`, key, group)
	checkpoint(backup, RecordMatched)
	checkpoint(backup, RecordMatched) // exact same pending intent
	assertRecoveryIntent(t, ctx, db, id, frozen)
	second, err := rt.CreateCard(ctx, Card{UserID: uid, Ordinal: 2, EffectiveAt: start, ExpiresAt: &end, EvidenceRef: "fixture:second"})
	if err != nil {
		t.Fatal(err)
	}
	capture(primary, RecordMatched, first.CardID)
	exec(`UPDATE hosting.card SET is_current=true WHERE card_id=$1`, second.CardID)
	capture(backup, RecordMatched, second.CardID)
	got, err := RecoverSettledUsage(ctx, db, scope, id)
	if err != nil || got.Status != AttrAssigned || got.CardID != first.CardID {
		t.Fatalf("inflight changed card: %+v %v", got, err)
	}
	if again, err := RecoverSettledUsage(ctx, db, scope, id); err != nil || again != got {
		t.Fatalf("exact replay: %+v %v", again, err)
	}
	if settledUsageSnapshot(t, ctx, db, id) != before {
		t.Fatal("observation modified the native ledger")
	}
	exec(`UPDATE hosting.card SET expires_at=NULL WHERE card_id=$1`, second.CardID)
	capture(backup, RecordMatched, 0)
	exec(`UPDATE hosting.card SET expires_at=$2 WHERE card_id=$1`, second.CardID, now.Add(-time.Minute))
	capture(primary, RecordMatched, 0) // no snap-back to lower card ordinal
	assertSelectionPointer(t, ctx, rt, uid, second.CardID)
}
