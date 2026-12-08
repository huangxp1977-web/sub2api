package hosting

import (
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
)

func TestOriginalSchemaConcurrentRecoveryPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCard(t)
	scope := previewFixtureScope(card.UserID)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 60)
	fiveStart := now.Add(-time.Hour)
	insertPreviewWindow(t, ctx, rt, card, Window5h, fiveStart.Add(-Period5h), fiveStart, CoverageVerified, 17)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: now}
	id := seedPreviewUsage(t, db, ctx, scope, 1, now, 3)
	commitRecoveryCheckpoint(t, db, ctx, scope, id, frozen)
	before := settledUsageSnapshot(t, ctx, db, id)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			got, err := RecoverSettledUsage(ctx, db, scope, id)
			var pgErr *pq.Error
			if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
				// Bounded contention may defer recovery. After both workers finish,
				// exact replay must read the same assignment and window IDs.
				return
			}
			if err != nil || got.Status != AttrAssigned || got.CardID != card.CardID || got.FiveHour.WindowID == 0 || got.SevenDay.WindowID == 0 {
				t.Errorf("concurrent recovery: %+v, %v", got, err)
			}
		})
	}
	wg.Wait()
	first, err := RecoverSettledUsage(ctx, db, scope, id)
	if err != nil || first.Status != AttrAssigned || first.CardID != card.CardID || first.FiveHour.WindowID <= 0 || first.SevenDay.WindowID <= 0 {
		t.Fatalf("exact replay after contention: %+v, %v", first, err)
	}
	if second, err := RecoverSettledUsage(ctx, db, scope, id); err != nil || first != second {
		t.Fatalf("replay differs: %+v vs %+v, %v", first, second, err)
	}
	assertVerifiedOpenCount(t, db, ctx, card.CardID, 3)
	if settledUsageSnapshot(t, ctx, db, id) != before {
		t.Fatal("concurrent recovery changed native usage")
	}
}

// The deployed native-time trigger must remain intact. A settlement crossing
// expiry is not made assignable by changing the original timestamp or DDL.
func TestOriginalSchemaRecordCompatibilityPG(t *testing.T) {
	db, ctx, rt, now, card := seedVerifiedOpenCardWithExpiry(t, -time.Hour)
	scope := previewFixtureScope(card.UserID)
	var super, canDelete bool
	var funcs, tables int
	if err := db.QueryRowContext(ctx, `SELECT rolsuper,has_table_privilege(current_user,'hosting.usage_attribution','DELETE'),
		(SELECT count(*) FROM pg_proc WHERE pronamespace='hosting'::regnamespace AND proname IN ('assigned_usage_time','record_evidence_admitted_at')),
		(SELECT count(*) FROM pg_tables WHERE schemaname='hosting') FROM pg_roles WHERE rolname=current_user`).Scan(&super, &canDelete, &funcs, &tables); err != nil {
		t.Fatal(err)
	}
	if super || canDelete || funcs != 0 || tables != 3 {
		t.Fatalf("unexpected role or schema: %v %v %d %d", super, canDelete, funcs, tables)
	}
	t.Run("existing assignment is readable", func(t *testing.T) {
		id := seedPreviewUsage(t, db, ctx, scope, 1, card.EffectiveAt.Add(time.Minute), 3)
		if err := rt.AssignAttribution(ctx, id, card, card.EffectiveAt.Add(time.Minute), "fixture:historical", now); err != nil {
			t.Fatal(err)
		}
		before := recoveryAttributionSnapshot(t, ctx, db, id)
		used, err := rt.WindowUsed(ctx, card.CardID, card.EffectiveAt, card.EffectiveAt.Add(Period5h), "actual_cost")
		if err != nil || used != 3 || before != recoveryAttributionSnapshot(t, ctx, db, id) {
			t.Fatalf("existing assignment read: %v %v", used, err)
		}
	})
	t.Run("late guard preserves exact checkpoint", func(t *testing.T) {
		id := seedPreviewUsage(t, db, ctx, scope, 1, now, 3)
		before := settledUsageSnapshot(t, ctx, db, id)
		frozen := RequestAdmission{userID: scope.UserID, cardID: card.CardID, admittedAt: card.ExpiresAt.Add(-time.Minute)}
		commitRecoveryCheckpoint(t, db, ctx, scope, id, frozen)
		_, err := RecoverSettledUsage(ctx, db, scope, id)
		var pgErr *pq.Error
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("expected original trigger rejection, got %v", err)
		}
		assertRecoveryIntent(t, ctx, db, id, frozen)
		assertVerifiedOpenCount(t, db, ctx, card.CardID, 0)
		if settledUsageSnapshot(t, ctx, db, id) != before {
			t.Fatal("late recovery changed the native row")
		}
	})
	t.Run("canonical UTC evidence rejects malformed legacy dates", func(t *testing.T) {
		for _, c := range []struct {
			stamp string
			valid bool
		}{
			{"2028-02-29T14:00:00.123456Z", true}, {"2027-02-29T14:00:00Z", false},
			{"2026-02-30T14:00:00Z", false}, {"2026-00-10T14:00:00Z", false},
			{"0000-12-01T14:00:00Z", false}, {"2026-01-10T14:00:00.100000Z", false},
			{"2026-01-10T14:00:00Z\n", false}, {"2026-12-10T14:00:00.1Z", true},
		} {
			var got sql.NullTime
			err := db.QueryRowContext(ctx, `SELECT record_time.admitted_at FROM (SELECT $1::text AS ref) e`+recordEvidenceJoin("e.ref"), "hosting_record_v1/1/2/"+c.stamp).Scan(&got)
			if err != nil || got.Valid != c.valid {
				t.Fatalf("%q => %v (%v), valid want %v", c.stamp, got, err, c.valid)
			}
			if c.valid {
				want, _ := time.Parse(time.RFC3339Nano, c.stamp)
				if !got.Time.Equal(want) {
					t.Fatalf("%q decoded %v, want %v", c.stamp, got.Time, want)
				}
			}
		}
	})
}
