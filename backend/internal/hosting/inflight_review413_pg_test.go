package hosting

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Real RecoverSettledUsage with its unmodified 500/400/100ms limits. The
// larger fixture uses only isolated PG state; ordinary records are inserted
// through the same trigger. Replay of the same ID and competing Keys are distinct.
func TestReview413HotWindowsAndSameCardPG(t *testing.T) {
	db, ctx, rt, now, original := seedVerifiedOpenCardWithExpiry(t, -time.Hour)
	exp := *original.ExpiresAt
	nextExpiry := now.Add(180 * 24 * time.Hour)
	next, err := rt.CreateCard(ctx, Card{UserID: original.UserID, Ordinal: 2, PlanCode: original.PlanCode,
		EffectiveAt: exp, ExpiresAt: &nextExpiry, EvidenceRef: "isolated:Review413:successor"})
	if err != nil {
		t.Fatal(err)
	}
	seedSelectionPointer(t, ctx, rt, next, now)
	scope := previewFixtureScope(original.UserID)
	publishPreviewPolicy(t, db, ctx, rt, *original.PlanCode, original.EffectiveAt, 60)
	for _, q := range []string{`CREATE INDEX IF NOT EXISTS idx_usage_logs_user_created ON public.usage_logs(user_id,created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_logs_created_at ON public.usage_logs(created_at)`} {
		if _, err = db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	oldAt := exp.Add(-time.Hour)
	cycle := int(oldAt.Sub(original.EffectiveAt) / Period5h)
	currentStart := original.EffectiveAt.Add(time.Duration(cycle) * Period5h)
	if cycle > 0 {
		insertPreviewWindow(t, ctx, rt, original, Window5h, currentStart.Add(-Period5h), currentStart, CoverageVerified, 60)
	}
	oldNative := exp.Add(time.Minute)
	oldIDs := []int64{seedPreviewUsage(t, db, ctx, scope, 1, oldNative, 2), seedPreviewUsage(t, db, ctx, scope, 2, oldNative, 3)}
	oldState := []string{settledUsageSnapshot(t, ctx, db, oldIDs[0]), settledUsageSnapshot(t, ctx, db, oldIDs[1])}
	for _, id := range oldIDs {
		commitRecoveryCheckpoint(t, db, ctx, scope, id, RequestAdmission{userID: scope.UserID, cardID: original.CardID, admittedAt: oldAt})
	}
	load := func(first, last int) {
		t.Helper()
		bulk := `WITH ins AS (
   INSERT INTO public.usage_logs(user_id,subscription_id,group_id,api_key_id,created_at,actual_cost,total_cost)
   SELECT $1,$2,$3,100+g%2,$4::timestamptz+g*interval '2 minutes',0.001,0.001
   FROM generate_series($5::integer,$6::integer) g RETURNING id
  ) INSERT INTO hosting.usage_attribution (usage_log_id,card_id,status,evidence_ref,assigned_at)
  SELECT id,$7,'assigned','isolated:Review413:ordinary',now() FROM ins`
		if _, err := db.ExecContext(ctx, bulk, scope.UserID, *scope.SubscriptionID, scope.GroupID, exp, first, last, next.CardID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `ANALYZE public.usage_logs; ANALYZE hosting.usage_attribution; ANALYZE hosting.card`); err != nil {
			t.Fatal(err)
		}
	}
	check := func(card Card, at time.Time, want float64) {
		t.Helper()
		start := time.Now()
		x, err := rt.PreviewRequestWindows(ctx, scope, card.CardID, at)
		if err != nil || x.Status != RequestWindowReady || x.FiveHour == nil || x.SevenDay == nil ||
			x.FiveHour.UsedUSD < want || x.SevenDay.UsedUSD < want {
			t.Fatalf("card=%d preview %+v; err=%v minimum=%v", card.CardID, x, err, want)
		}
		if card.CardID == original.CardID && (x.FiveHour.UsedUSD != want || x.SevenDay.UsedUSD != want) {
			t.Fatalf("retired window spend: %+v", x)
		}
		t.Logf("card=%d elapsed=%s 5h=%v 7d=%v", card.CardID, time.Since(start), x.FiveHour.UsedUSD, x.SevenDay.UsedUSD)
		for _, w := range []*WindowState{x.FiveHour, x.SevenDay} {
			end := w.EndsAt
			if card.ExpiresAt.Before(end) {
				end = *card.ExpiresAt
			}
			explainReview413(t, db, card, scope, w.StartsAt, end, string(w.Kind), card.CardID == original.CardID)
		}
	}
	load(1, 15120)
	before, err := rt.PreviewRequestWindows(ctx, scope, original.CardID, oldAt)
	if err != nil || before.Status != RequestWindowPending || len(before.PendingReasons) != 2 {
		t.Fatalf("pending originals: %+v %v", before, err)
	}
	load(15121, 30240)
	concurrently := func(ids []int64, card Card) {
		t.Helper()
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Add(1)
			go func(id int64) {
				defer wg.Done()
				<-start
				at := time.Now()
				got, err := RecoverSettledUsage(ctx, db, scope, id)
				d := time.Since(at)
				if err != nil || got.Status != AttrAssigned || got.CardID != card.CardID || d >= 500*time.Millisecond {
					t.Errorf("id=%d card=%d elapsed=%s %+v err=%v", id, card.CardID, d, got, err)
					return
				}
				t.Logf("id=%d card=%d recover %s 5h=%+v 7d=%+v", id, card.CardID, d, got.FiveHour, got.SevenDay)
			}(id)
		}
		close(start)
		wg.Wait()
	}
	concurrently(oldIDs, original)
	concurrently([]int64{oldIDs[0], oldIDs[0]}, original)
	check(original, oldAt, 5)
	assertVerifiedOpenCount(t, db, ctx, original.CardID, 3)
	for i, id := range oldIDs {
		if before := settledUsageSnapshot(t, ctx, db, id); before != oldState[i] {
			t.Fatalf("native drift ID %d", id)
		}
		if _, err := db.ExecContext(ctx, `UPDATE hosting.usage_attribution SET evidence_ref=evidence_ref WHERE usage_log_id=$1`, id); err != nil {
			t.Fatalf("promoted noop %d: %v", id, err)
		}
	}
	activeAt := exp.Add(30 * time.Minute)
	activeIDs := []int64{seedPreviewUsage(t, db, ctx, scope, 1, activeAt, 7), seedPreviewUsage(t, db, ctx, scope, 2, activeAt, 11)}
	for _, id := range activeIDs {
		commitRecoveryCheckpoint(t, db, ctx, scope, id, RequestAdmission{userID: scope.UserID, cardID: next.CardID, admittedAt: activeAt})
	}
	concurrently(activeIDs, next)
	concurrently([]int64{activeIDs[1], activeIDs[1]}, next)
	check(next, activeAt, 18)
	assertVerifiedOpenCount(t, db, ctx, next.CardID, 2)
	assertSelectionPointer(t, ctx, rt, scope.UserID, next.CardID)
	var count int
	canonical := `SELECT count(*) FROM hosting.usage_attribution WHERE usage_log_id IN ($1,$2,$3,$4) AND status='assigned'`
	if err := db.QueryRowContext(ctx, canonical, oldIDs[0], oldIDs[1], activeIDs[0], activeIDs[1]).Scan(&count); err != nil || count != 4 {
		t.Fatal(fmt.Errorf("canonical assignments: %d: %v", count, err))
	}
}

func TestReview413OtherCardLateCoveragePG(t *testing.T) {
	db, ctx, rt, now, target := seedVerifiedOpenCardWithExpiry(t, time.Hour)
	scope := previewFixtureScope(target.UserID)
	end := *target.ExpiresAt
	start := end.Add(-Period5h)
	insertPreviewWindow(t, ctx, rt, target, Window5h, start, end, CoverageVerified, 60)
	insertPreviewWindow(t, ctx, rt, target, Window7d, target.EffectiveAt, target.EffectiveAt.Add(Period7d), CoverageVerified, 60)
	previewAssign(t, ctx, rt, target, now, seedPreviewUsage(t, db, ctx, scope, 1, now, 3))

	checkpoint := func(s RequestWindowScope, ordinal int, evidence string) (Card, int64) {
		t.Helper()
		card, err := rt.CreateCard(ctx, Card{UserID: s.UserID, Ordinal: ordinal, PlanCode: target.PlanCode,
			EffectiveAt: start, ExpiresAt: &end, EvidenceRef: evidence})
		if err != nil {
			t.Fatal(err)
		}
		// Frozen time is in both target windows; the native timestamp is past
		// the end of the card term and the nominal ends of both target windows.
		nativeAt := target.EffectiveAt.Add(Period7d + time.Minute)
		id := seedPreviewUsage(t, db, ctx, s, 2, nativeAt, 7)
		commitRecoveryCheckpoint(t, db, ctx, s, id, RequestAdmission{userID: s.UserID, cardID: card.CardID, admittedAt: now})
		return card, id
	}
	assertReady := func() {
		t.Helper()
		got := requireWindowPreview(t, ctx, rt, scope, target.CardID, now, RequestWindowReady)
		assertPreviewWindow(t, got.FiveHour, Window5h, start, end, 60, 3, 57)
		assertPreviewWindow(t, got.SevenDay, Window7d, target.EffectiveAt, target.EffectiveAt.Add(Period7d), 60, 3, 57)
	}
	foreign := scope
	foreign.UserID = seedUserOnly(t, db, ctx)
	foreignCard, foreignID := checkpoint(foreign, 1, "isolated:Review413:foreign-late")
	assertReady()

	other, id := checkpoint(scope, 2, "isolated:Review413:other-card-late")
	got := requireWindowPreview(t, ctx, rt, scope, target.CardID, now, RequestWindowPending)
	if got.FiveHour != nil || got.SevenDay != nil || strings.Join(got.PendingReasons, ",") != "5h:usage_unverified,7d:usage_unverified" {
		t.Fatalf("same-scope other-card pending coverage: %+v", got)
	}
	mismatch := scope
	mismatch.GroupID++
	requireWindowPreview(t, ctx, rt, mismatch, target.CardID, now, RequestWindowReady)

	assertSpend := func(pending bool) {
		t.Helper()
		for _, kind := range []WindowKind{Window5h, Window7d} {
			state, err := rt.WindowState(ctx, target.CardID, kind, now)
			if err != nil || state == nil || state.Pending != pending || state.UsedUSD != 3 {
				t.Fatalf("%s card-wide coverage (pending=%v): %+v, %v", kind, pending, state, err)
			}
			if used, err := rt.WindowUsed(ctx, target.CardID, state.StartsAt, state.EndsAt, "actual_cost"); err != nil || used != 3 {
				t.Fatalf("%s spend-only: %v, %v", kind, used, err)
			}
		}
	}
	assertSpend(true)
	if got, err := RecoverSettledUsage(ctx, db, scope, id); err != nil || got.Status != AttrAssigned || got.CardID != other.CardID {
		t.Fatalf("other-card promotion: %+v, %v", got, err)
	}
	assertReady()
	assertSpend(false)
	if got, err := RecoverSettledUsage(ctx, db, foreign, foreignID); err != nil || got.Status != AttrAssigned || got.CardID != foreignCard.CardID {
		t.Fatalf("foreign-card promotion: %+v, %v", got, err)
	}
	assertReady()
	assertSpend(false)
	if used, err := rt.WindowUsed(ctx, other.CardID, start, end, "actual_cost"); err != nil || used != 7 {
		t.Fatalf("promoted spend on other card: %v, %v", used, err)
	}
}

func explainReview413(t *testing.T, db *sql.DB, card Card, scope RequestWindowScope, start, end time.Time, kind string, retired bool) {
	t.Helper()
	const baseline = `SELECT COALESCE(SUM(u.actual_cost) FILTER (WHERE a.card_id=$1),0), COALESCE(bool_and(c.card_id IS NOT NULL),true)
  FROM public.usage_logs u LEFT JOIN hosting.usage_attribution a ON a.usage_log_id=u.id AND a.status='assigned'
  LEFT JOIN hosting.card c ON c.card_id=a.card_id AND c.user_id=u.user_id AND u.created_at>=c.effective_at AND (c.expires_at IS NULL OR u.created_at<c.expires_at)
  WHERE u.user_id=$2 AND u.created_at>=$3 AND u.created_at<$4 AND (u.subscription_id=$5 OR u.subscription_id IS NULL) AND (u.group_id=$6 OR u.group_id IS NULL)`
	// Use exact production scoped SQL instead of a facsimile. The fixed mount
	// used by the runner is the process working directory.
	src, err := os.ReadFile("request_window_projection.go")
	if err != nil {
		t.Fatal(err)
	}
	_, tail, ok := strings.Cut(string(src), "`WITH usage AS (")
	if !ok {
		t.Fatal("scoped SQL source not found")
	}
	query, _, ok := strings.Cut(tail, "`,")
	if !ok {
		t.Fatal("scoped SQL terminator not found")
	}
	query = "WITH usage AS (" + strings.Replace(query, "`+windowUsageRows(\"actual_cost\", true, false)+`", windowUsageRows("actual_cost", true, false), 1)
	if strings.Contains(query, "`") {
		t.Fatal("non-SQL source in projection")
	}
	for _, x := range []struct {
		name, q string
		extra   []any
	}{{"legacy", baseline, nil}, {"candidate", query, []any{int64(0), float64(60)}}} {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		args := append([]any{card.CardID, scope.UserID, start, end, scope.SubscriptionID, scope.GroupID}, x.extra...)
		var lines []string
		if _, err = tx.ExecContext(ctx, `SET LOCAL statement_timeout='400ms'`); err == nil {
			var rows *sql.Rows
			rows, err = tx.QueryContext(ctx, "EXPLAIN (ANALYZE,BUFFERS) "+x.q, args...)
			if err == nil {
				for rows.Next() {
					var line string
					if err = rows.Scan(&line); err != nil {
						break
					}
					lines = append(lines, line)
				}
				if err == nil {
					err = rows.Err()
				}
				_ = rows.Close()
			}
		}
		_ = tx.Rollback()
		cancel()
		if err != nil {
			t.Fatalf("%s retired=%v %s EXPLAIN: %v", x.name, retired, kind, err)
		}
		plan := strings.Join(lines, "\n")
		t.Logf("R413 PLAN %s retired=%v kind=%s\n%s", x.name, retired, kind, plan)
		if retired && x.name == "candidate" {
			for _, probe := range []struct {
				index    string
				required []string
			}{
				// repo.go expands recordEvidenceJoin inline (no custom PG function),
				// so legacy evidence probes match card_id / split_part in Index Cond.
				{"usage_attribution_assigned_admitted_idx", []string{"oc", "card_id ="}},
				{"usage_attribution_assigned_card_usage_at_idx", []string{"oc", "card_id =", "usage_at >=", "usage_at <"}},
				{"usage_attribution_pending_card_admitted_idx", []string{"oc", "split_part("}},
			} {
				found := false
				for i, line := range lines {
					if !strings.Contains(line, probe.index) || i+1 == len(lines) {
						continue
					}
					cond := strings.TrimSpace(lines[i+1])
					if !strings.HasPrefix(cond, "Index Cond:") {
						continue
					}
					matched := true
					for _, token := range probe.required {
						if !strings.Contains(cond, token) {
							matched = false
							break
						}
					}
					if matched {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("retired %s lacks expected index probe on %s (want %v)", kind, probe.index, probe.required)
				}
			}
			// The cardinality of this fixture can favor a sequential scan of card.
			// Require the owner lookup either way, not a specific card scan type.
			_, ownerPlan, _ := strings.Cut(plan, "CTE owner_cards\n")
			ownerPlan, _, _ = strings.Cut(ownerPlan, "CTE Scan on owner_cards")
			if !strings.Contains(ownerPlan, "Index Cond: (user_id =") && !strings.Contains(ownerPlan, "Filter: (user_id =") {
				t.Fatalf("retired %s lacks a user_id condition for owner_cards", kind)
			}
		}
	}
}
