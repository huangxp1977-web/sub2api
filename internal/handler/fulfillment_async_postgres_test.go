//go:build fulfillmentpg

package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
)

type async351Logs struct{ service.UsageLogRepository }

func (*async351Logs) Create(context.Context, *service.UsageLog) (bool, error) {
	panic("managed failure must not be rewritten as zero-cost legacy usage")
}

// Real production RecordUsage builds the UsageLog and billing command. The real
// handler submitter, wrapper, pond queue, detached contexts and BindAdmission run;
// only the upstream result is synthetic, with no supplier/network calls.
func TestFulfillment353RecoveryProcess(t *testing.T) {
	if os.Getenv("BILLING_RECOVERY_CHILD") != "1" {
		t.Skip("independent subprocess entry")
	}
	db, e := sql.Open("postgres", os.Getenv("FULFILLMENT_DB328_ASYNC_TEST_DSN"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	n, e := service.DefaultBillingJournal().Replay(context.Background(), repository.NewUsageBillingRepository(nil, db))
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("independent process recovered_events=%d", n)
}

func TestFulfillment351ProductionAsyncUsage(t *testing.T) {
	dsn, root := os.Getenv("FULFILLMENT_DB328_ASYNC_TEST_DSN"), os.Getenv("FULFILLMENT_WORKSPACE")
	if dsn == "" || root == "" {
		t.Fatal("dedicated empty async PG required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"candidate/backend/internal/handler/testdata/fulfillment351-public.sql", "contracts/db328-r1/ddl/db328/up.sql", "contracts/db328-r1/ddl/db328/guard.sql"} {
		b, e := os.ReadFile(filepath.Join(root, p))
		if e != nil {
			t.Fatal(e)
		}
		exec(string(b))
	}
	exec(`CREATE TABLE api_keys(id bigint PRIMARY KEY,user_id bigint,group_id bigint,status text,expires_at timestamptz,deleted_at timestamptz);
 INSERT INTO users(id) VALUES(14); INSERT INTO groups VALUES(3,NULL),(5,NULL); INSERT INTO accounts VALUES(99);
 INSERT INTO user_subscriptions(id,user_id,group_id) VALUES(15,14,3);
 INSERT INTO api_keys VALUES(70,14,3,'active',NULL,NULL);
 INSERT INTO fulfillment_v1.entitlements VALUES(14,15,3)`)
	binary, contract := strings.Repeat("a", 64), strings.Repeat("b", 64)
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_DB328_SCOPES", "14:15:3")
	t.Setenv("FULFILLMENT_BINARY_SHA256", binary)
	t.Setenv("FULFILLMENT_CONTRACT_SHA256", contract)
	run := "runtime:db328-r1:" + binary
	exec(`INSERT INTO fulfillment_v1.runs VALUES($1,$2,$3,0,clock_timestamp())`, run, binary, contract)
	start, end := time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(time.Hour)
	exec(`INSERT INTO fulfillment_v1.cycles VALUES(14,15,3,$1,$2,'{"source":"async351"}')`, start, end)
	exec(`INSERT INTO fulfillment_v1.cards VALUES(14,15,3,99,1,$1,NULL,100,'{"source":"async351"}')`, start)
	high := int64(0)
	id := fulfillment.Identity{UserID: 14, SubscriptionID: 15, GroupID: 3}
	if err := fulfillment.InitializeVerified(ctx, db, fulfillment.InitializationApproval{Identity: id, CycleStart: start, CycleEnd: end, Highwater: &high, RunID: run, DrainReference: "fixture:drained", OpeningReference: "fixture:zero", CycleReference: "fixture:cycle", OpeningActual: "0", Cards: map[int64]string{99: "fixture:card"}}); err != nil {
		t.Fatal(err)
	}
	proof, err := fulfillment.CaptureAdmission(ctx, db, id, 70)
	if err != nil || proof == nil {
		t.Fatalf("capture %v", err)
	}
	repo := repository.NewUsageBillingRepository(nil, db)
	t.Setenv("DATA_DIR", t.TempDir())
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	svc := service.NewOpenAIGatewayService(nil, &async351Logs{}, repo, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, &service.BillingCacheService{}, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 8, TaskTimeout: 10 * time.Second})
	defer pool.Stop()
	h := &OpenAIGatewayHandler{usageRecordWorkerPool: pool}
	group := &service.Group{ID: 3, RateMultiplier: 1, SubscriptionType: service.SubscriptionTypeSubscription}
	input := func(request string) *service.OpenAIRecordUsageInput {
		return &service.OpenAIRecordUsageInput{
			Result: &service.OpenAIForwardResult{RequestID: request, Model: "gpt-5.1", Usage: service.OpenAIUsage{InputTokens: 100, OutputTokens: 50}},
			APIKey: &service.APIKey{ID: 70, UserID: 14, GroupID: &group.ID, Group: group}, User: &service.User{ID: 14}, Account: &service.Account{ID: 99, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey}, Subscription: &service.UserSubscription{ID: 15, UserID: 14, GroupID: 3},
		}
	}
	expected := map[string]*service.UsageBillingCommand{}
	for _, tc := range []string{"db-group-drift", "scope-switch", "disabled"} {
		t.Run(tc, func(t *testing.T) {
			// Occupy the only worker: the queued task must survive original cancellation.
			entered, release := make(chan struct{}), make(chan struct{})
			pool.Submit(func(context.Context) { close(entered); <-release })
			<-entered
			parent, cancel := context.WithCancel(fulfillment.WithAdmission(ctx, proof))
			done := make(chan error, 1)
			h.submitUsageRecordTask(parent, func(worker context.Context) {
				if e := svc.RecordUsage(worker, input("async351-"+tc)); e != nil {
					t.Logf("production-style openai.record_usage_failed: %v", e)
				}
				close(done)
			})
			cancel()
			switch tc {
			case "db-group-drift":
				exec(`UPDATE user_subscriptions SET group_id=5 WHERE id=15`)
			case "scope-switch":
				t.Setenv("FULFILLMENT_DB328_SCOPES", "14:15:5")
			case "disabled":
				t.Setenv("FULFILLMENT_DB328_ENABLED", "0")
			}
			close(release)
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("queue timed out")
			}
			// Inspect only persisted production events, never a test-retained command.
			entries, e := os.ReadDir(service.DefaultBillingJournal().Dir)
			if e != nil {
				t.Fatal(e)
			}
			var c *service.UsageBillingCommand
			for _, entry := range entries {
				if !strings.HasSuffix(entry.Name(), ".json") {
					continue
				}
				b, e := os.ReadFile(filepath.Join(service.DefaultBillingJournal().Dir, entry.Name()))
				if e != nil {
					t.Fatal(e)
				}
				var event struct {
					Command   *service.UsageBillingCommand
					Admission json.RawMessage
				}
				if e := json.Unmarshal(b, &event); e != nil {
					t.Fatal(e)
				}
				if event.Command.RequestID == "async351-"+tc {
					c = event.Command
					c.Admission, e = fulfillment.RestoreRecoveryAdmission(event.Admission)
					if e != nil {
						t.Fatal(e)
					}
				}
			}
			if c == nil {
				t.Fatal("already-consumed command lost after production callback")
			}
			if c.Admission == nil || c.UsageLog.ActualCost <= 0 || c.SubscriptionCost != service.QuantizeUsageBillingAmount(c.UsageLog.ActualCost) || c.UsageLog.CreatedAt.Before(proof.BusinessAt()) {
				t.Fatalf("actual construction/binding lost: %+v", c)
			}
			expected[c.RequestID] = c
			t.Logf("recoverable consumption request=%s user=%d key=%d sub=%d group=%d actual=%.12f business_at=%s fingerprint=%s; conflict leaves original command intact", c.RequestID, c.UserID, c.APIKeyID, *c.SubscriptionID, *c.UsageLog.GroupID, c.UsageLog.ActualCost, c.UsageLog.CreatedAt.Format(time.RFC3339Nano), c.RequestFingerprint)
			var n int
			if err := db.QueryRow(`SELECT (SELECT count(*) FROM usage_billing_dedup)+(SELECT count(*) FROM usage_logs)`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("financial/source leaked: %d %v", n, err)
			}
			exec(`UPDATE user_subscriptions SET group_id=3 WHERE id=15`)
			os.Setenv("FULFILLMENT_DB328_SCOPES", "14:15:3")
			os.Setenv("FULFILLMENT_DB328_ENABLED", "1")
		})
	}
	// Independent recovery after worker completion; no test-only object replay.
	pool.Stop()
	for i := 0; i < 2; i++ {
		var child *osexec.Cmd
		if binary := os.Getenv("BILLING_RECOVERY_BINARY"); binary != "" {
			child = osexec.Command(binary, "--recover-usage-billing")
			child.Env = append(os.Environ(), "USAGE_BILLING_RECOVERY_DSN="+dsn)
		} else {
			child = osexec.Command(os.Args[0], "-test.run=^TestFulfillment353RecoveryProcess$", "-test.v")
			child.Env = append(os.Environ(), "BILLING_RECOVERY_CHILD=1")
		}
		output, e := child.CombinedOutput()
		t.Log(string(output))
		if e != nil {
			t.Fatal(e)
		}
	}
	var total float64
	for request, c := range expected {
		var cost float64
		var at time.Time
		var fingerprint string
		e := db.QueryRow(`SELECT r.actual_cost,r.usage_at,d.request_fingerprint FROM fulfillment_v1.receipts r JOIN usage_billing_dedup d ON d.request_id=r.request_id WHERE r.request_id=$1 AND r.user_id=14 AND r.subscription_id=15 AND r.group_id=3`, request).Scan(&cost, &at, &fingerprint)
		// PG driver rounds timestamps to microseconds; compare via the same PG conversion.
		var original time.Time
		if e2 := db.QueryRow(`SELECT $1::timestamptz`, c.UsageLog.CreatedAt).Scan(&original); e2 != nil {
			t.Fatal(e2)
		}
		if e != nil || cost != c.SubscriptionCost || !at.Equal(original) || fingerprint != c.RequestFingerprint {
			t.Fatalf("original event altered: request=%s cost=%v time=%v fingerprint=%s err=%v", request, cost, at, fingerprint, e)
		}
		total += c.SubscriptionCost
	}
	var counter float64
	if e := db.QueryRow(`SELECT daily_usage_usd FROM user_subscriptions WHERE id=15`).Scan(&counter); e != nil || service.QuantizeUsageBillingAmount(counter) != service.QuantizeUsageBillingAmount(total) {
		t.Fatalf("counter exact once %v %v", counter, e)
	}
	var count int
	if e := db.QueryRow(`SELECT count(*) FROM fulfillment_v1.receipts WHERE request_id LIKE 'async351-%' AND evidence->>'admission_status'='verified'`).Scan(&count); e != nil || count != 3 {
		t.Fatalf("recovered count %d %v", count, e)
	}
	entries, e := os.ReadDir(service.DefaultBillingJournal().Dir)
	if e != nil || len(entries) != 0 {
		t.Fatalf("journal retirement %v %v", entries, e)
	}
	// A new real worker verifies the normal path after recovery.
	pool = service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 8, TaskTimeout: 10 * time.Second})
	defer pool.Stop()
	h.usageRecordWorkerPool = pool
	// Normal path also traverses the real production queue/construction/service.
	done := make(chan error, 1)
	h.submitUsageRecordTask(fulfillment.WithAdmission(ctx, proof), func(worker context.Context) { done <- svc.RecordUsage(worker, input("async351-normal")) })
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("normal queue timeout")
	}
	if e := db.QueryRow(`SELECT count(*) FROM fulfillment_v1.receipts WHERE request_id='async351-normal' AND evidence->>'admission_status'='verified'`).Scan(&count); e != nil || count != 1 {
		t.Fatalf("normal %d %v", count, e)
	}
}
