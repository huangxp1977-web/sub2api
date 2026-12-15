//go:build fulfillmentpg

package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
)

// Separate tag avoids the legacy integration TestMain and its Docker/migration
// harness. Requires a dedicated EMPTY database; never drops existing objects.
func TestDB328FinancialRepository(t *testing.T) {
	dsn, root := os.Getenv("FULFILLMENT_DB328_TEST_DSN"), os.Getenv("FULFILLMENT_WORKSPACE")
	if dsn == "" || root == "" {
		t.Fatal("empty dedicated FULFILLMENT_DB328_TEST_DSN and FULFILLMENT_WORKSPACE required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`CREATE TABLE users(id bigint PRIMARY KEY,balance numeric NOT NULL DEFAULT 100,deleted_at timestamptz,updated_at timestamptz);
 CREATE TABLE groups(id bigint PRIMARY KEY,deleted_at timestamptz);
 CREATE TABLE user_subscriptions(id bigint PRIMARY KEY,user_id bigint,group_id bigint,daily_usage_usd numeric DEFAULT 0,weekly_usage_usd numeric DEFAULT 0,monthly_usage_usd numeric DEFAULT 0,deleted_at timestamptz,updated_at timestamptz);
 CREATE TABLE accounts(id bigint PRIMARY KEY);
 CREATE TABLE usage_billing_dedup(id bigserial PRIMARY KEY,request_id text,api_key_id bigint,request_fingerprint text,UNIQUE(request_id,api_key_id));
 CREATE TABLE usage_billing_dedup_archive(LIKE usage_billing_dedup INCLUDING ALL);`)
	// Keep source fixture aligned with the production insert argument contract.
	names := strings.Fields(`user_id api_key_id account_id request_id model requested_model upstream_model upstream_response_model upstream_model_mismatch group_id subscription_id input_tokens output_tokens cache_creation_tokens cache_read_tokens cache_creation_5m_tokens cache_creation_1h_tokens image_output_tokens image_output_cost image_input_tokens image_input_cost input_cost output_cost cache_creation_cost cache_read_cost total_cost actual_cost rate_multiplier account_rate_multiplier billing_type request_type stream openai_ws_mode duration_ms first_token_ms user_agent ip_address image_count image_size image_input_size image_output_size image_size_source image_size_breakdown video_count video_resolution video_duration_seconds service_tier reasoning_effort requested_reasoning_effort inbound_endpoint upstream_endpoint cache_ttl_overridden long_context_billing_applied channel_id model_mapping_chain billing_tier billing_mode account_stats_cost upstream_request_id session_id native_compaction_v2 cache_creation_30m_tokens cache_creation_12h_tokens created_at`)
	if len(names) != len(usageLogInsertArgTypes) {
		t.Fatal("source insert fixture drift")
	}
	columns := []string{"id bigserial PRIMARY KEY"}
	for i, n := range names {
		columns = append(columns, n+" "+usageLogInsertArgTypes[i])
	}
	exec("CREATE TABLE usage_logs(" + strings.Join(columns, ",") + ",UNIQUE(request_id,api_key_id))")
	for _, name := range []string{"up.sql", "guard.sql"} {
		raw, e := os.ReadFile(filepath.Join(root, "contracts/db328-r1/ddl/db328", name))
		if e != nil {
			t.Fatal(e)
		}
		exec(string(raw))
	}
	binary, contract := strings.Repeat("a", 64), strings.Repeat("b", 64)
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_DB328_SCOPES", "1:2:3,1:4:5,6:7:5")
	t.Setenv("FULFILLMENT_BINARY_SHA256", binary)
	t.Setenv("FULFILLMENT_CONTRACT_SHA256", contract)
	exec(`INSERT INTO users(id) VALUES(1),(6);INSERT INTO groups VALUES(3,NULL),(5,NULL);INSERT INTO user_subscriptions(id,user_id,group_id) VALUES(2,1,3),(4,1,5),(7,6,5);INSERT INTO accounts VALUES(99)`)
	exec(`INSERT INTO fulfillment_v1.runs VALUES($1,$2,$3,0,clock_timestamp())`, "runtime:db328-r1:"+binary, binary, contract)
	repo := &usageBillingRepository{db: db}
	at := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	command := func(request string, user, sub, group, key int64) *service.UsageBillingCommand {
		return &service.UsageBillingCommand{RequestID: request, UserID: user, APIKeyID: key, AccountID: 99, SubscriptionID: &sub, SubscriptionCost: 1.25, BalanceCost: 0.25, UsageLog: &service.UsageLog{RequestID: request, UserID: user, APIKeyID: key, AccountID: 99, SubscriptionID: &sub, GroupID: &group, ActualCost: 1.25, TotalCost: 2, CreatedAt: at}}
	}
	assert := func(q string, want string) {
		t.Helper()
		var got string
		if e := db.QueryRowContext(ctx, q).Scan(&got); e != nil || got != want {
			t.Fatalf("%s: got %q want %q err %v", q, got, want, e)
		}
	}
	// Conflicting original subscription identity must fail before any effects.
	conflicting := command("source-sub-conflict", 1, 2, 3, 40)
	originalSub := int64(4)
	conflicting.UsageLog.SubscriptionID = &originalSub
	if _, e := repo.Apply(ctx, conflicting); e == nil {
		t.Fatal("conflicting source subscription accepted")
	}
	if *conflicting.UsageLog.SubscriptionID != 4 {
		t.Fatal("original source subscription rewritten")
	}
	assert(`SELECT count(*)::text FROM usage_logs WHERE request_id='source-sub-conflict'`, "0")
	assert(`SELECT count(*)::text FROM usage_billing_dedup WHERE request_id='source-sub-conflict'`, "0")
	assert(`SELECT (daily_usage_usd=0)::text FROM user_subscriptions WHERE id=2`, "true")
	assert(`SELECT (balance=100)::text FROM users WHERE id=1`, "true")
	// Multi-Key concurrency must produce one financial effect and canonical pending
	// per request, despite duplicates racing on the same entitlement.
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, e := repo.Apply(ctx, command(fmt.Sprintf("concurrent-%d", i%12), 1, 2, 3, int64(10+i%2)))
			errs <- e
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	assert(`SELECT count(*)::text FROM usage_logs`, "12")
	assert(`SELECT count(*)::text FROM fulfillment_v1.exceptions`, "12")
	assert(`SELECT count(*)::text FROM fulfillment_v1.changes`, "12")
	assert(`SELECT (daily_usage_usd=15 AND weekly_usage_usd=15 AND monthly_usage_usd=15)::text FROM user_subscriptions WHERE id=2`, "true")
	assert(`SELECT (balance=97)::text FROM users WHERE id=1`, "true")
	for _, c := range []*service.UsageBillingCommand{command("other-group", 1, 4, 5, 20), command("other-tenant", 6, 7, 5, 21)} {
		if _, e := repo.Apply(ctx, c); e != nil {
			t.Fatal(e)
		}
	}
	assert(`SELECT count(*)::text FROM fulfillment_v1.exceptions WHERE (detail->>'group_id')::bigint=5`, "2")
	assert(`SELECT (daily_usage_usd=1.25)::text FROM user_subscriptions WHERE id=4`, "true")
	assert(`SELECT (daily_usage_usd=1.25)::text FROM user_subscriptions WHERE id=7`, "true")
	// An archived duplicate with existing canonical attribution cannot reapply.
	exec(`INSERT INTO usage_billing_dedup_archive SELECT * FROM usage_billing_dedup WHERE request_id='other-group';DELETE FROM usage_billing_dedup WHERE request_id='other-group'`)
	result, e := repo.Apply(ctx, command("other-group", 1, 4, 5, 20))
	if e != nil || result.Applied {
		t.Fatalf("archive repeat: %v %v", result, e)
	}
	// Certified isolated empty earlier window, initialized by the actual verifier;
	// financial pending/conservation assertions above remain unchanged.
	runID := "runtime:db328-r1:" + binary
	exec(`INSERT INTO fulfillment_v1.entitlements VALUES(6,7,5);INSERT INTO fulfillment_v1.cycles VALUES(6,7,5,'2026-11-08Z','2026-11-15Z','{"source":"isolated_fixture"}');INSERT INTO fulfillment_v1.cards VALUES(6,7,5,99,1,'2026-11-08Z',NULL,1,'{"source":"isolated_fixture"}')`)
	highwater := int64(0)
	if e := fulfillment.InitializeVerified(ctx, db, fulfillment.InitializationApproval{Identity: fulfillment.Identity{UserID: 6, SubscriptionID: 7, GroupID: 5}, CycleStart: time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC), CycleEnd: time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), Highwater: &highwater, RunID: runID, DrainReference: "isolated-fixture:drained", OpeningReference: "isolated-fixture:retention-zero", CycleReference: "isolated-fixture:cycle", OpeningActual: "0", Cards: map[int64]string{99: "isolated-fixture:certified-card"}}); e != nil {
		t.Fatal(e)
	}
	crossing := command("crossing", 6, 7, 5, 30)
	crossing.UsageLog.CreatedAt = at.AddDate(0, 0, -6)
	if _, e := repo.Apply(ctx, crossing); e != nil {
		t.Fatal(e)
	}
	// Historical requests have no admission proof: do not retroactively invent it.
	assert(`SELECT count(*)::text FROM fulfillment_v1.receipts`, "0")
	assert(`SELECT reason FROM fulfillment_v1.exceptions WHERE detail->>'request_id'='crossing'`, "admission_absent")
	assert(`SELECT state FROM fulfillment_v1.shared_state WHERE user_id=6`, "pending")
	// Unknown future business cycle is pending, never clears the old proof/pointer.
	if _, e := repo.Apply(ctx, command("unknown-future", 6, 7, 5, 31)); e != nil {
		t.Fatal(e)
	}
	assert(`SELECT state FROM fulfillment_v1.shared_state WHERE user_id=6`, "pending")
	late := command("unknown-old", 6, 7, 5, 32)
	late.UsageLog.CreatedAt = at.AddDate(0, 0, -30)
	if _, e := repo.Apply(ctx, late); e != nil {
		t.Fatal(e)
	}
	assert(`SELECT state FROM fulfillment_v1.shared_state WHERE user_id=6`, "pending")
	// Inject canonical failure AFTER financial effects and source insertion.
	exec(`CREATE FUNCTION reject_test_pending() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.detail->>'request_id'='rollback' THEN RAISE EXCEPTION 'injected canonical failure'; END IF; RETURN NEW; END $$;CREATE TRIGGER reject_test_pending BEFORE INSERT ON fulfillment_v1.exceptions FOR EACH ROW EXECUTE FUNCTION reject_test_pending()`)
	_, e = repo.Apply(ctx, command("rollback", 1, 4, 5, 22))
	if e == nil {
		t.Fatal("expected canonical failure")
	}
	assert(`SELECT count(*)::text FROM usage_logs WHERE request_id='rollback'`, "0")
	assert(`SELECT count(*)::text FROM usage_billing_dedup WHERE request_id='rollback'`, "0")
	assert(`SELECT (daily_usage_usd=1.25)::text FROM user_subscriptions WHERE id=4`, "true")
	assert(`SELECT (balance=96.75)::text FROM users WHERE id=1`, "true")
	assert(`SELECT count(*)::text FROM fulfillment_v1.receipts`, "0")

	t.Run("B4 admission through actual financial repository", func(t *testing.T) {
		exec(`ALTER TABLE user_subscriptions ADD COLUMN status varchar(20) NOT NULL DEFAULT 'active', ADD COLUMN starts_at timestamptz NOT NULL DEFAULT (clock_timestamp()-interval '1 day'), ADD COLUMN expires_at timestamptz NOT NULL DEFAULT (clock_timestamp()+interval '30 days');
 CREATE TABLE api_keys(id bigint PRIMARY KEY,user_id bigint NOT NULL,group_id bigint,status varchar(20) NOT NULL DEFAULT 'active',expires_at timestamptz,deleted_at timestamptz);
 INSERT INTO users(id) VALUES(10);INSERT INTO user_subscriptions(id,user_id,group_id) VALUES(11,10,3);INSERT INTO api_keys(id,user_id,group_id) VALUES(50,10,3)`)
		t.Setenv("FULFILLMENT_DB328_SCOPES", "1:2:3,1:4:5,6:7:5,10:11:3")
		id := fulfillment.Identity{UserID: 10, SubscriptionID: 11, GroupID: 3}
		var evaluated time.Time
		if e := db.QueryRow(`SELECT clock_timestamp()`).Scan(&evaluated); e != nil {
			t.Fatal(e)
		}
		start, end := evaluated.Add(-time.Hour), evaluated.Add(time.Hour)
		exec(`INSERT INTO fulfillment_v1.entitlements VALUES(10,11,3)`)
		exec(`INSERT INTO fulfillment_v1.cards VALUES(10,11,3,99,1,$1,NULL,1,'{"source":"synthetic-B4"}')`, start)
		exec(`INSERT INTO fulfillment_v1.cycles VALUES(10,11,3,$1,$2,'{"source":"synthetic-B4"}')`, start, end)
		highwater := int64(0)
		if e := fulfillment.InitializeVerified(ctx, db, fulfillment.InitializationApproval{Identity: id, CycleStart: start, CycleEnd: end, Highwater: &highwater, RunID: runID, DrainReference: "synthetic-B4:drain", OpeningReference: "synthetic-B4:zero", CycleReference: "synthetic-B4:cycle", OpeningActual: "0", Cards: map[int64]string{99: "synthetic-B4:card"}}); e != nil {
			t.Fatal(e)
		}
		// Exercise both production Gin entry points. Repository snapshots model
		// stale auth/subscription caches; capability ownership comes from PG.
		gin.SetMode(gin.TestMode)
		entClient := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		cfg := &config.Config{RunMode: config.RunModeStandard}
		groupSnapshot := &service.Group{ID: 3, Status: service.StatusActive, Hydrated: true, SubscriptionType: service.SubscriptionTypeSubscription}
		keySnapshot := &service.APIKey{ID: 50, UserID: 10, GroupID: &groupSnapshot.ID, Status: service.StatusActive, User: &service.User{ID: 10, Status: service.StatusActive, Role: service.RoleUser}, Group: groupSnapshot}
		subSnapshot := &service.UserSubscription{ID: 11, UserID: 10, GroupID: 3, Status: service.SubscriptionStatusActive, StartsAt: start, ExpiresAt: end, WeeklyWindowStart: &evaluated}
		keyRepo := &b4CachedKeyRepo{key: keySnapshot}
		subRepo := &b4CachedSubscriptionRepo{sub: subSnapshot}
		keyService := service.NewAPIKeyService(keyRepo, nil, nil, nil, nil, nil, cfg)
		subService := service.NewSubscriptionService(nil, subRepo, nil, entClient, cfg)
		defer subService.Stop()
		enter := func(google bool) (int, *fulfillment.Admission) {
			t.Helper()
			r := gin.New()
			if google {
				r.Use(middleware.APIKeyAuthWithSubscriptionGoogle(keyService, subService, cfg))
			} else {
				r.Use(gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keyService, subService, cfg)))
			}
			var a *fulfillment.Admission
			r.POST("/generate", func(c *gin.Context) {
				// Same detached context path used by asynchronous usage workers.
				a = fulfillment.AdmissionFromContext(fulfillment.CopyAdmission(c.Request.Context(), context.Background()))
				c.Status(http.StatusNoContent)
			})
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/generate", nil)
			req.Header.Set("Authorization", "Bearer fixture-B4")
			r.ServeHTTP(w, req)
			return w.Code, a
		}
		for _, google := range []bool{false, true} {
			for _, q := range []string{
				`UPDATE api_keys SET user_id=1 WHERE id=50`,
				`UPDATE api_keys SET group_id=5 WHERE id=50`,
				`UPDATE api_keys SET status='disabled' WHERE id=50`,
				`UPDATE user_subscriptions SET group_id=5 WHERE id=11`,
				`UPDATE user_subscriptions SET status='suspended' WHERE id=11`,
			} {
				exec(q)
				status, a := enter(google)
				if status != http.StatusForbidden || a != nil {
					t.Fatalf("stale cache google=%v query=%s status=%d admission=%v", google, q, status, a)
				}
				exec(`UPDATE api_keys SET user_id=10,group_id=3,status='active' WHERE id=50; UPDATE user_subscriptions SET group_id=3,status='active' WHERE id=11`)
			}
		}
		status, a := enter(false)
		if status != http.StatusNoContent || a == nil {
			t.Fatalf("standard admission: status=%d admission=%v", status, a)
		}
		exec(`INSERT INTO api_keys(id,user_id,group_id) VALUES(51,10,3)`)
		keySnapshot.ID = 51
		// A different Key/entry races on the same shared entitlement.
		status, b := enter(true)
		if status != http.StatusNoContent || b == nil {
			t.Fatalf("google admission: status=%d admission=%v", status, b)
		}
		keySnapshot.ID = 50
		if a.BusinessAt().Before(start) || !a.BusinessAt().Before(end) {
			t.Fatal("DB admission outside proven cycle")
		}
		makeTrusted := func(request string, a *fulfillment.Admission) *service.UsageBillingCommand {
			key := int64(50)
			if a == b {
				key = 51
			}
			c := command(request, 10, 11, 3, key)
			// Original usage construction time; never rewrite it to admission.
			c.UsageLog.CreatedAt = time.Now().UTC()
			c.Admission = fulfillment.BindAdmission(fulfillment.WithAdmission(ctx, a), request)
			return c
		}
		first := makeTrusted("B4-crossing", a)
		if _, e := repo.Apply(ctx, first); e != nil {
			t.Fatal(e)
		}
		assert(`SELECT (evidence->>'admission_status'='verified' AND evidence->>'legal_inflight_overage'='true' AND (evidence->>'overage_actual')::numeric=0.25 AND usage_at>=(evidence->'admission'->>'evaluated_at')::timestamptz)::text FROM fulfillment_v1.receipts WHERE request_id='B4-crossing'`, "true")
		if _, e := repo.Apply(ctx, makeTrusted("B4-no-next", b)); e != nil {
			t.Fatal(e)
		}
		assert(`SELECT reason FROM fulfillment_v1.exceptions WHERE detail->>'request_id'='B4-no-next'`, "legal_inflight_no_capacity")
		// Reusing the capability under a different key is canonical pending,
		// not a legal label; financial effects remain exactly once.
		forged := makeTrusted("B4-key-mismatch", a)
		forged.APIKeyID, forged.UsageLog.APIKeyID = 51, 51
		if _, e := repo.Apply(ctx, forged); e != nil {
			t.Fatal(e)
		}
		assert(`SELECT detail->>'admission_status' FROM fulfillment_v1.exceptions WHERE detail->>'request_id'='B4-key-mismatch'`, "mismatched")
		missing := command("B4-missing", 10, 11, 3, 50)
		missing.UsageLog.CreatedAt = a.BusinessAt()
		if _, e := repo.Apply(ctx, missing); e != nil {
			t.Fatal(e)
		}
		assert(`SELECT detail->>'admission_status' FROM fulfillment_v1.exceptions WHERE detail->>'request_id'='B4-missing'`, "absent")
		zero := command("B4-forged-zero", 10, 11, 3, 50)
		zero.Admission = &fulfillment.Admission{}
		zero.UsageLog.CreatedAt = a.BusinessAt()
		if _, e := repo.Apply(ctx, zero); e != nil {
			t.Fatal(e)
		}
		assert(`SELECT detail->>'admission_status' FROM fulfillment_v1.exceptions WHERE detail->>'request_id'='B4-forged-zero'`, "mismatched")
		assert(`SELECT (daily_usage_usd=6.25)::text FROM user_subscriptions WHERE id=11`, "true")
		result, e := repo.Apply(ctx, first)
		if e != nil || result.Applied {
			t.Fatalf("repeat: %v %v", result, e)
		}
		assert(`SELECT count(*)::text FROM fulfillment_v1.receipts WHERE user_id=10`, "1")

		// A fresh scope with two effective cards: both entry points admit eight
		// in-flight requests before any settle, then original SQL transactions
		// serialize whole requests across cards (not the admission card).
		exec(`INSERT INTO users(id) VALUES(12); INSERT INTO user_subscriptions(id,user_id,group_id) VALUES(13,12,3); INSERT INTO api_keys(id,user_id,group_id) VALUES(60,12,3),(61,12,3); INSERT INTO accounts VALUES(100); INSERT INTO fulfillment_v1.entitlements VALUES(12,13,3)`)
		t.Setenv("FULFILLMENT_DB328_SCOPES", "1:2:3,1:4:5,6:7:5,10:11:3,12:13:3")
		exec(`INSERT INTO fulfillment_v1.cycles VALUES(12,13,3,$1,$2,'{"source":"synthetic-concurrent"}')`, start, end)
		for ordinal, card := range []int64{99, 100} {
			exec(`INSERT INTO fulfillment_v1.cards VALUES(12,13,3,$1,$2,$3,NULL,1,'{"source":"synthetic-concurrent"}')`, card, ordinal+1, start)
		}
		if e := fulfillment.InitializeVerified(ctx, db, fulfillment.InitializationApproval{Identity: fulfillment.Identity{UserID: 12, SubscriptionID: 13, GroupID: 3}, CycleStart: start, CycleEnd: end, Highwater: &highwater, RunID: runID, DrainReference: "fixture:drain", OpeningReference: "fixture:zero", CycleReference: "fixture:cycle", OpeningActual: "0", Cards: map[int64]string{99: "fixture:card99", 100: "fixture:card100"}}); e != nil {
			t.Fatal(e)
		}
		keySnapshot.UserID = 12
		keySnapshot.User = &service.User{ID: 12, Status: service.StatusActive, Role: service.RoleUser}
		subSnapshot.ID, subSnapshot.UserID = 13, 12
		commands := make([]*service.UsageBillingCommand, 8)
		for i := range commands {
			keySnapshot.ID = 60 + int64(i%2)
			status, proof := enter(i%2 == 1)
			if status != http.StatusNoContent || proof == nil {
				t.Fatalf("concurrent admission %d status=%d", i, status)
			}
			request := fmt.Sprintf("B4-parallel-%d", i)
			c := command(request, 12, 13, 3, keySnapshot.ID)
			c.UsageLog.CreatedAt = time.Now().UTC()
			c.Admission = fulfillment.BindAdmission(fulfillment.WithAdmission(ctx, proof), request)
			commands[i] = c
		}
		parallelErrors := make(chan error, len(commands))
		for _, c := range commands {
			wg.Add(1)
			go func(c *service.UsageBillingCommand) {
				defer wg.Done()
				_, err := repo.Apply(ctx, c)
				parallelErrors <- err
			}(c)
		}
		wg.Wait()
		close(parallelErrors)
		for err := range parallelErrors {
			if err != nil {
				t.Fatal(err)
			}
		}
		assert(`SELECT count(*)::text FROM fulfillment_v1.receipts WHERE user_id=12`, "2")
		assert(`SELECT count(DISTINCT card_account_id)::text FROM fulfillment_v1.receipts WHERE user_id=12`, "2")
		assert(`SELECT count(*)::text FROM fulfillment_v1.exceptions WHERE detail->>'user_id'='12' AND detail->>'admission_status'='verified'`, "6")
		assert(`SELECT (daily_usage_usd=10 AND weekly_usage_usd=10 AND monthly_usage_usd=10)::text FROM user_subscriptions WHERE id=13`, "true")
		assert(`SELECT (balance=98)::text FROM users WHERE id=12`, "true")
		assert(`SELECT bool_and(evidence->'admission'->>'card_account_id'='99')::text FROM fulfillment_v1.receipts WHERE user_id=12`, "true")
		for _, google := range []bool{false, true} {
			status, proof := enter(google)
			if proof != nil {
				t.Fatal("pending scope issued capability")
			}
			if status != http.StatusNoContent {
				t.Fatalf("pending scope changed native admission: %d", status)
			}
		}

		// Lateness uses original usage.created_at, not write time: allow both
		// real entry points now, then end the proven cycle before settlement.
		// Explicit fixture SQL ends it only AFTER capabilities were captured;
		// to avoid forging proof, keep the original frozen boundaries and wait.
		exec(`INSERT INTO users(id) VALUES(14); INSERT INTO user_subscriptions(id,user_id,group_id) VALUES(15,14,3); INSERT INTO api_keys(id,user_id,group_id) VALUES(70,14,3); INSERT INTO fulfillment_v1.entitlements VALUES(14,15,3)`)
		t.Setenv("FULFILLMENT_DB328_SCOPES", "1:2:3,1:4:5,6:7:5,10:11:3,12:13:3,14:15:3")
		var lateStart time.Time
		if err := db.QueryRow(`SELECT clock_timestamp()`).Scan(&lateStart); err != nil {
			t.Fatal(err)
		}
		lateEnd := lateStart.Add(3 * time.Second)
		exec(`INSERT INTO fulfillment_v1.cycles VALUES(14,15,3,$1,$2,'{"source":"synthetic-late"}')`, lateStart, lateEnd)
		exec(`INSERT INTO fulfillment_v1.cards VALUES(14,15,3,99,1,$1,NULL,10,'{"source":"synthetic-late"}')`, lateStart)
		if err := fulfillment.InitializeVerified(ctx, db, fulfillment.InitializationApproval{Identity: fulfillment.Identity{UserID: 14, SubscriptionID: 15, GroupID: 3}, CycleStart: lateStart, CycleEnd: lateEnd, Highwater: &highwater, RunID: runID, DrainReference: "fixture:drain", OpeningReference: "fixture:zero", CycleReference: "fixture:cycle", OpeningActual: "0", Cards: map[int64]string{99: "fixture:card"}}); err != nil {
			t.Fatal(err)
		}
		keySnapshot.ID, keySnapshot.UserID = 70, 14
		keySnapshot.User = &service.User{ID: 14, Status: service.StatusActive, Role: service.RoleUser}
		subSnapshot.ID, subSnapshot.UserID = 15, 14
		status, proof := enter(true)
		if status != http.StatusNoContent || proof == nil {
			t.Fatalf("late admission status=%d", status)
		}
		lateCommand := command("B4-late", 14, 15, 3, 70)
		lateCommand.UsageLog.CreatedAt = time.Now().UTC()
		lateCommand.Admission = fulfillment.BindAdmission(fulfillment.WithAdmission(ctx, proof), lateCommand.RequestID)
		if !lateCommand.UsageLog.CreatedAt.Before(lateEnd) {
			t.Fatal("fixture admission missed short window")
		}
		time.Sleep(time.Until(lateEnd.Add(20 * time.Millisecond)))
		if _, err := repo.Apply(ctx, lateCommand); err != nil {
			t.Fatal(err)
		}
		assert(`SELECT (usage_at<cy.ends_at AND settled_at>cy.ends_at AND r.evidence->>'admission_status'='verified')::text FROM fulfillment_v1.receipts r JOIN fulfillment_v1.cycles cy ON cy.user_id=r.user_id AND cy.subscription_id=r.subscription_id AND cy.starts_at=r.cycle_start WHERE r.request_id='B4-late'`, "true")
		t.Run("Review348 drift rollback and recoverable retry", func(t *testing.T) {
			drift := command("review348-group-drift", 14, 15, 3, 70)
			drift.UsageLog.CreatedAt = lateCommand.UsageLog.CreatedAt
			drift.Admission = fulfillment.BindAdmission(fulfillment.WithAdmission(ctx, proof), drift.RequestID)
			exec(`UPDATE user_subscriptions SET group_id=5 WHERE id=15`)
			if _, err := repo.Apply(ctx, drift); !errors.Is(err, fulfillment.ErrConflict) {
				t.Fatalf("drift: %v", err)
			}
			assert(`SELECT count(*)::text FROM usage_billing_dedup WHERE request_id='review348-group-drift'`, "0")
			assert(`SELECT count(*)::text FROM usage_logs WHERE request_id='review348-group-drift'`, "0")
			assert(`SELECT (daily_usage_usd=1.25)::text FROM user_subscriptions WHERE id=15`, "true")
			assert(`SELECT (balance=99.75)::text FROM users WHERE id=14`, "true")
			exec(`UPDATE user_subscriptions SET group_id=3 WHERE id=15`)
			// Neither rejection nor retry rewrites the external consumption.
			if drift.UsageLog.ActualCost != 1.25 || !drift.UsageLog.CreatedAt.Equal(lateCommand.UsageLog.CreatedAt) {
				t.Fatal("consumption mutated")
			}
			if result, err := repo.Apply(ctx, drift); err != nil || !result.Applied {
				t.Fatalf("retry: %+v %v", result, err)
			}
			if result, err := repo.Apply(ctx, drift); err != nil || result.Applied {
				t.Fatalf("duplicate retry: %+v %v", result, err)
			}
			assert(`SELECT count(*)::text FROM fulfillment_v1.receipts WHERE request_id='review348-group-drift'`, "1")
			assert(`SELECT (daily_usage_usd=2.5)::text FROM user_subscriptions WHERE id=15`, "true")
		})
		t.Run("transactional group change is checked after row lock wait", func(t *testing.T) {
			updater, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer updater.Rollback()
			if _, err := updater.Exec(`UPDATE user_subscriptions SET group_id=5 WHERE id=15`); err != nil {
				t.Fatal(err)
			}
			c := command("row-lock-drift", 14, 15, 3, 70)
			c.Admission = fulfillment.BindAdmission(fulfillment.WithAdmission(ctx, proof), c.RequestID)
			done := make(chan error, 1)
			go func() { _, err := repo.Apply(ctx, c); done <- err }()
			deadline := time.Now().Add(5 * time.Second)
			for {
				var waiting bool
				if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%SELECT group_id FROM public.user_subscriptions%')`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("Apply did not wait on subscription identity lock")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := updater.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if !errors.Is(err, fulfillment.ErrConflict) {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("identity wait stuck")
			}
			assert(`SELECT count(*)::text FROM usage_billing_dedup WHERE request_id='row-lock-drift'`, "0")
			assert(`SELECT (daily_usage_usd=2.5)::text FROM user_subscriptions WHERE id=15`, "true")
			exec(`UPDATE user_subscriptions SET group_id=3 WHERE id=15`)
		})
		t.Run("scope switching cannot discard original proof", func(t *testing.T) {
			original := os.Getenv("FULFILLMENT_DB328_SCOPES")
			defer os.Setenv("FULFILLMENT_DB328_SCOPES", original)
			for _, scopes := range []string{"14:15:5", "1:2:3"} {
				t.Setenv("FULFILLMENT_DB328_SCOPES", scopes)
				c := command("scope-switch", 14, 15, 3, 70)
				c.Admission = fulfillment.BindAdmission(fulfillment.WithAdmission(ctx, proof), c.RequestID)
				if _, err := repo.Apply(ctx, c); !errors.Is(err, fulfillment.ErrConflict) {
					t.Fatalf("scope switch: %v", err)
				}
			}
			t.Setenv("FULFILLMENT_DB328_ENABLED", "0")
			c := command("disabled-proof", 14, 15, 3, 70)
			c.Admission = fulfillment.BindAdmission(fulfillment.WithAdmission(ctx, proof), c.RequestID)
			if _, err := repo.Apply(ctx, c); !errors.Is(err, fulfillment.ErrConflict) {
				t.Fatal(err)
			}
			assert(`SELECT count(*)::text FROM usage_billing_dedup WHERE request_id IN ('scope-switch','disabled-proof')`, "0")
		})
		t.Run("configured identity without proof and source mismatch", func(t *testing.T) {
			c := command("no-proof-drift", 14, 15, 3, 70)
			exec(`UPDATE user_subscriptions SET group_id=5 WHERE id=15`)
			if _, err := repo.Apply(ctx, c); !errors.Is(err, fulfillment.ErrConflict) {
				t.Fatal(err)
			}
			exec(`UPDATE user_subscriptions SET group_id=3 WHERE id=15`)
			c.UsageLog.GroupID = func() *int64 { v := int64(5); return &v }()
			if _, err := repo.Apply(ctx, c); !errors.Is(err, fulfillment.ErrConflict) {
				t.Fatal(err)
			}
			// Source still managed even if command subscription is replaced.
			other := int64(4)
			c.SubscriptionID = &other
			if _, err := repo.Apply(ctx, c); err == nil {
				t.Fatal("source scope escaped")
			}
			assert(`SELECT count(*)::text FROM usage_billing_dedup WHERE request_id='no-proof-drift'`, "0")
		})
		t.Run("unmanaged legacy control", func(t *testing.T) {
			exec(`INSERT INTO users(id) VALUES(80); INSERT INTO user_subscriptions(id,user_id,group_id) VALUES(81,80,5)`)
			c := command("legacy-control", 80, 81, 5, 82)
			if result, err := repo.Apply(ctx, c); err != nil || !result.Applied {
				t.Fatalf("legacy: %+v %v", result, err)
			}
			assert(`SELECT (daily_usage_usd=1.25)::text FROM user_subscriptions WHERE id=81`, "true")
			assert(`SELECT count(*)::text FROM usage_logs WHERE request_id='legacy-control'`, "0")
		})
	})
}

// Embedded ports deliberately panic on unexercised methods. Only auth lookup
// and last-used bookkeeping are fixture adapters, never the admission query.
type b4CachedKeyRepo struct {
	service.APIKeyRepository
	key *service.APIKey
}

func (r *b4CachedKeyRepo) GetByKeyForAuth(context.Context, string) (*service.APIKey, error) {
	cp := *r.key
	return &cp, nil
}
func (r *b4CachedKeyRepo) UpdateLastUsed(context.Context, int64, time.Time) error { return nil }

type b4CachedSubscriptionRepo struct {
	service.UserSubscriptionRepository
	sub *service.UserSubscription
}

func (r *b4CachedSubscriptionRepo) GetActiveByUserIDAndGroupID(context.Context, int64, int64) (*service.UserSubscription, error) {
	cp := *r.sub
	return &cp, nil
}
