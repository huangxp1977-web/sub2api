//go:build integration

package fulfillment

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Requires a NEW EMPTY database. Never drops an existing schema or modifies DDL.
func TestPostgresDB328Runtime(t *testing.T) {
	dsn := os.Getenv("FULFILLMENT_DB328_TEST_DSN")
	if dsn == "" {
		t.Fatal("new empty FULFILLMENT_DB328_TEST_DSN required")
	}
	root := os.Getenv("FULFILLMENT_WORKSPACE")
	if root == "" {
		t.Fatal("FULFILLMENT_WORKSPACE required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	// Pin session settings to one connection for the timezone regression only.
	db.SetMaxOpenConns(1)
	var originalTimezone string
	if err = db.QueryRowContext(ctx, `SHOW TIME ZONE`).Scan(&originalTimezone); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.ExecContext(ctx, `SELECT set_config('TimeZone',$1,false)`, originalTimezone); err != nil {
			t.Error("restore timezone", err)
		}
	}()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE public.users(id bigint PRIMARY KEY); CREATE TABLE public.groups(id bigint PRIMARY KEY); CREATE TABLE public.user_subscriptions(id bigint PRIMARY KEY,user_id bigint,group_id bigint); CREATE TABLE public.accounts(id bigint PRIMARY KEY); CREATE TABLE public.usage_logs(id bigint PRIMARY KEY,user_id bigint,group_id bigint,subscription_id bigint,api_key_id bigint,request_id text,account_id bigint,created_at timestamptz,actual_cost numeric,total_cost numeric);`)
	for _, name := range []string{"up.sql", "guard.sql"} {
		raw, err := os.ReadFile(filepath.Join(root, "contracts/db328-r1/ddl/db328", name))
		if err != nil {
			t.Fatal(err)
		}
		exec(string(raw))
	}
	run := &Runtime{RunID: "runtime:db328-r1:" + strings.Repeat("a", 64), BinarySHA: strings.Repeat("a", 64), ContractSHA: strings.Repeat("b", 64)}
	exec(`INSERT INTO users VALUES(1),(2); INSERT INTO groups VALUES(3); INSERT INTO user_subscriptions VALUES(2,1,3),(6,2,3); INSERT INTO accounts VALUES(32),(39),(99)`)
	exec(`INSERT INTO fulfillment_v1.runs(run_id,input_hash,evidence_hash,highwater) VALUES($1,$2,$3,0)`, run.RunID, run.BinarySHA, run.ContractSHA)
	exec(`INSERT INTO fulfillment_v1.entitlements VALUES(1,2,3); INSERT INTO fulfillment_v1.cycles VALUES(1,2,3,'2026-11-01Z','2026-11-08Z','{}'); INSERT INTO fulfillment_v1.cards VALUES(1,2,3,32,1,'2026-11-01Z',NULL,140,'{}'),(1,2,3,39,2,'2026-12-01Z',NULL,140,'{}')`)
	id := Identity{1, 2, 3}
	settle := func(n int64, at, cost string, rollback bool) error {
		tx, e := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if e != nil {
			return e
		}
		defer tx.Rollback()
		if e = LockRuntime(ctx, tx, id, run); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO usage_logs VALUES($1,1,3,2,10,$2,99,$3::timestamptz,$4::numeric,200)`, n, "request-"+cost+at, at, cost); e != nil {
			return e
		}
		if e = PersistRuntime(ctx, tx, id, n, run); e != nil {
			return e
		}
		if rollback {
			return nil
		}
		return tx.Commit()
	}
	scalar := func(q string, want string) {
		t.Helper()
		var got string
		if err := db.QueryRowContext(ctx, q).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %s want %s err %v", q, got, want, err)
		}
	}
	if err = settle(1, "2026-10-01Z", "1.12345678901", false); err != nil {
		t.Fatal(err)
	}
	scalar(`SELECT reason FROM fulfillment_v1.exceptions WHERE usage_log_id=1`, "inflight_cycle_unproven")
	scalar(`SELECT detail->>'actual' FROM fulfillment_v1.exceptions WHERE usage_log_id=1`, "1.12345678901")
	if err = settle(2, "2026-11-03Z", "2", false); err != nil {
		t.Fatal(err)
	}
	scalar(`SELECT reason FROM fulfillment_v1.exceptions WHERE usage_log_id=2`, "coverage_pending")
	if err = settle(3, "2026-11-03Z", "3", true); err != nil {
		t.Fatal(err)
	}
	scalar(`SELECT count(*)::text FROM usage_logs WHERE id=3`, "0")
	scalar(`SELECT count(*)::text FROM fulfillment_v1.changes WHERE usage_log_id=3`, "0")
	// Separate proven cycle, explicitly certified isolated opening. No auto-init.
	exec(`INSERT INTO fulfillment_v1.cycles VALUES(1,2,3,'2026-11-08Z','2026-11-15Z','{"source":"isolated_fixture"}')`)
	highwater := int64(2)
	approval := InitializationApproval{Identity: id, CycleStart: time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC), CycleEnd: time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), Highwater: &highwater, RunID: run.RunID, DrainReference: "fixture:stopped-no-reserved-ids", OpeningReference: "fixture:complete-retention-zero-opening", CycleReference: "fixture:approved-cycle", OpeningActual: "0", Cards: map[int64]string{32: "fixture:card32", 39: "fixture:card39"}}
	missing := approval
	missing.OpeningReference = ""
	if err = InitializeVerified(ctx, db, missing); err == nil {
		t.Fatal("missing opening accepted")
	}
	missing = approval
	missing.Cards = nil
	if err = InitializeVerified(ctx, db, missing); err == nil {
		t.Fatal("missing card certification accepted")
	}
	scalar(`SELECT count(*)::text FROM fulfillment_v1.shared_state`, "0")
	// Independently exercise missing exact IDs, pending, drift and highwater.
	exec(`INSERT INTO usage_logs VALUES(3,1,3,2,10,'initializer-source',99,'2026-11-10Z',1,2)`)
	if err = InitializeVerified(ctx, db, approval); err == nil {
		t.Fatal("extra highwater accepted")
	}
	highwater = 3
	if err = InitializeVerified(ctx, db, approval); err == nil {
		t.Fatal("missing exact source receipt accepted")
	}
	exec(`INSERT INTO fulfillment_v1.exceptions VALUES($1,3,'coverage_pending',jsonb_build_object('usage_log_id',3,'user_id',1,'subscription_id',2,'group_id',3,'actual','1','at','2026-11-10T00:00:00Z','reason','coverage_pending'))`, run.RunID)
	if err = InitializeVerified(ctx, db, approval); err == nil {
		t.Fatal("pending accepted")
	}
	exec(`DELETE FROM fulfillment_v1.exceptions WHERE usage_log_id=3`)
	exec(`INSERT INTO fulfillment_v1.receipts VALUES(3,1,2,3,'2026-11-08Z',32,1,2,10,'initializer-source',99,'2026-11-10Z',NULL,'{}',$1)`, run.RunID)
	exec(`UPDATE usage_logs SET request_id='mutated' WHERE id=3`)
	if err = InitializeVerified(ctx, db, approval); err == nil {
		t.Fatal("source identity drift accepted")
	}
	exec(`UPDATE usage_logs SET request_id='initializer-source',created_at='2026-11-10T00:00:00.123456Z' WHERE id=3`)
	exec(`UPDATE fulfillment_v1.receipts SET usage_at='2026-11-10T00:00:00.123456Z' WHERE usage_log_id=3`)
	exec(`UPDATE fulfillment_v1.cards SET service_expires_at='2027-01-01T00:00:00.654321Z' WHERE card_account_id=39`)
	exec(`SET TIME ZONE 'UTC'`)
	if err = InitializeVerified(ctx, db, approval); err == nil {
		t.Fatal("nonempty initialization accepted without independent serial order evidence")
	}
	scalar(`SELECT count(*)::text FROM fulfillment_v1.shared_state`, "0")
	approval.SerialOrderReference = "fixture:independently-certified-usage-at-id-order"
	// Both cards are valid; assigning to ordinal two must not certify a skip.
	exec(`UPDATE fulfillment_v1.cards SET effective_at='2026-11-01Z' WHERE card_account_id=39`)
	exec(`UPDATE fulfillment_v1.receipts SET card_account_id=39 WHERE usage_log_id=3`)
	if err = InitializeVerified(ctx, db, approval); err == nil {
		t.Fatal("historical receipt skipped first eligible card")
	}
	scalar(`SELECT count(*)::text FROM fulfillment_v1.shared_state`, "0")
	exec(`UPDATE fulfillment_v1.receipts SET card_account_id=32 WHERE usage_log_id=3`)
	exec(`UPDATE fulfillment_v1.cards SET effective_at='2026-12-01Z' WHERE card_account_id=39`)
	if err = InitializeVerified(ctx, db, approval); err != nil {
		t.Fatal("nonempty verified initialization", err)
	}
	assertTimezoneProof := func() {
		t.Helper()
		proof := `SELECT COALESCE(` + VerifiedCoverageSQL("0") + `,false)::text FROM fulfillment_v1.shared_state s JOIN fulfillment_v1.cycles cy ON cy.user_id=s.user_id AND cy.subscription_id=s.subscription_id AND cy.starts_at=s.cycle_start`
		scalar(proof, "true")
		exec(`SET TIME ZONE 'Europe/Berlin'`)
		defer exec(`SET TIME ZONE 'UTC'`)
		scalar(proof, "true")
	}
	scalar(`SELECT coverage->>'source_count' FROM fulfillment_v1.shared_state`, "1")
	assertTimezoneProof() // Includes a NULL settled_at and NULL card expiry.
	exec(`UPDATE fulfillment_v1.receipts SET settled_at='2026-11-10T01:02:03.987654Z' WHERE usage_log_id=3`)
	if err = InitializeVerified(ctx, db, approval); err != nil {
		t.Fatal("verified initialization with settlement timestamp", err)
	}
	assertTimezoneProof()
	exec(`UPDATE usage_logs SET request_id='post-init-drift' WHERE id=3`)
	var verified bool
	if err = db.QueryRowContext(ctx, `SELECT COALESCE(`+VerifiedCoverageSQL("0")+`,false) FROM fulfillment_v1.shared_state s JOIN fulfillment_v1.cycles cy ON cy.user_id=s.user_id AND cy.subscription_id=s.subscription_id AND cy.starts_at=s.cycle_start`).Scan(&verified); err != nil {
		t.Fatal(err)
	}
	if verified {
		t.Fatal("initialized proof survived source mutation")
	}
	exec(`UPDATE usage_logs SET request_id='initializer-source' WHERE id=3;DELETE FROM fulfillment_v1.shared_state`)
	// Same count and amount, but disjoint source IDs in the same scope.
	exec(`UPDATE usage_logs SET created_at='2026-10-01Z' WHERE id=3`)
	exec(`INSERT INTO usage_logs VALUES(8,1,3,2,10,'replacement',99,'2026-11-10Z',1,2)`)
	highwater = 8
	if err = InitializeVerified(ctx, db, approval); err == nil {
		t.Fatal("equal count/sum replacement accepted")
	}
	scalar(`SELECT count(*)::text FROM fulfillment_v1.shared_state`, "0")
	exec(`DELETE FROM fulfillment_v1.receipts WHERE usage_log_id=3;DELETE FROM usage_logs WHERE id IN (3,8)`)
	highwater = 2
	if err = InitializeVerified(ctx, db, approval); err != nil {
		t.Fatal(err)
	}
	if err = settle(4, "2026-11-10Z", "141.00000000001", false); err != nil {
		t.Fatal(err)
	}
	// These historical runtime calls carry no admission capability. Keep the
	// independent historical initializer replay above, but never invent proof.
	scalar(`SELECT reason FROM fulfillment_v1.exceptions WHERE usage_log_id=4`, "admission_absent")
	scalar(`SELECT count(*)::text FROM fulfillment_v1.receipts WHERE usage_log_id=4`, "0")
	scalar(`SELECT state FROM fulfillment_v1.shared_state`, "pending")
	scalar(`SELECT COALESCE(coverage->>'runtime_receipt_count','0') FROM fulfillment_v1.shared_state`, "0")
	scalar(`SELECT coverage->>'source_count' FROM fulfillment_v1.shared_state`, "0")
	// A missing future cycle cannot clear the current pointer or proof.
	if err = settle(7, "2027-01-01Z", "1", false); err != nil {
		t.Fatal(err)
	}
	scalar(`SELECT state FROM fulfillment_v1.shared_state`, "pending")
	if err = settle(5, "2026-11-10Z", "1", false); err != nil {
		t.Fatal(err)
	}
	scalar(`SELECT reason FROM fulfillment_v1.exceptions WHERE usage_log_id=5`, "coverage_pending")
	scalar(`SELECT count(*)::text FROM fulfillment_v1.receipts WHERE card_account_id=39`, "0")
	if err = settle(6, "2026-11-03Z", "1", false); err != nil {
		t.Fatal(err)
	}
	scalar(`SELECT cycle_start::date::text FROM fulfillment_v1.shared_state`, "2026-11-08")
	scalar(`SELECT count(*)::text FROM fulfillment_v1.changes`, "6")
	var stamped time.Time
	if err = db.QueryRowContext(ctx, `SELECT (detail->>'settled_at')::timestamptz FROM fulfillment_v1.exceptions WHERE usage_log_id=5`).Scan(&stamped); err != nil || stamped.IsZero() {
		t.Fatal(stamped, err)
	}
	// Guard rejects a second canonical state, preserving pending on rollback.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO fulfillment_v1.receipts SELECT 5,1,2,3,'2026-11-08Z',32,1,200,10,request_id,99,created_at,clock_timestamp(),'{}',$1 FROM usage_logs WHERE id=5`, run.RunID)
	if err == nil {
		t.Fatal("guard accepted dual canonical state")
	}
}
