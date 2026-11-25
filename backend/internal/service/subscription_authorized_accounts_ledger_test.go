package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"os"
	"regexp"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/lib/pq"
)

func ledgerTestNow() time.Time { return time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC) }
func ledgerTestNear(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-8 {
		t.Fatalf("got %.10f want %.10f", got, want)
	}
}
func ledgerTestSub() authorizedLedgerSubscription {
	now := ledgerTestNow()
	five, week := now.Add(-time.Hour), now.Add(-48*time.Hour)
	return authorizedLedgerSubscription{ID: 1, GroupID: 2, StartsAt: now.Add(-20 * 24 * time.Hour), ExpiresAt: now.Add(10 * 24 * time.Hour), FiveStart: &five, WeekStart: &week, FiveLimit: ledgerFloat(40), WeekLimit: ledgerFloat(280), FiveCounter: 99, WeekCounter: 99,
		Cards:   []authorizedLedgerCard{{ID: 3, Name: "one@example.test", Platform: "anthropic", Status: "active"}, {ID: 4, Name: "two@example.test", Platform: "anthropic", Status: "error"}},
		Buckets: []authorizedLedgerBucket{{CardID: ledgerInt(3), Requests: 10, Total: 40, Actual: 20, FiveRequests: 1, FiveTotal: 2, FiveActual: 1, WeekRequests: 4, WeekTotal: 12, WeekActual: 6}, {CardID: ledgerInt(4), Requests: 20, Total: 80, Actual: 40, FiveRequests: 2, FiveTotal: 4, FiveActual: 2, WeekRequests: 8, WeekTotal: 24, WeekActual: 12}, {Requests: 5, Total: 30, Actual: 15, FiveRequests: 1, FiveTotal: 8, FiveActual: 4, WeekRequests: 3, WeekTotal: 18, WeekActual: 9}}}
}

func TestAuthorizedLedgerMultiCardProjection(t *testing.T) {
	sub := ledgerTestSub()
	out := projectAuthorizedLedger([]authorizedLedgerSubscription{sub}, nil, ledgerTestNow())
	if len(out.Accounts) != 2 || len(out.SubscriptionSummaries) != 1 {
		t.Fatalf("wrong output sizes: %+v", out)
	}
	a, b, s := out.Accounts[0], out.Accounts[1], out.SubscriptionSummaries[0]
	ledgerTestNear(t, *a.CumulativeValueUSD, 40)
	ledgerTestNear(t, *b.CumulativeValueUSD, 80)
	ledgerTestNear(t, *a.CumulativeActualCostUSD, 20)
	ledgerTestNear(t, s.CumulativeValueUSD, 150)
	ledgerTestNear(t, s.CumulativeActualCostUSD, 75)
	ledgerTestNear(t, *a.SevenDay.LimitUSD, 140)
	ledgerTestNear(t, *b.FiveHour.LimitUSD, 20)
	ledgerTestNear(t, *a.SevenDay.UsageUSD, 6)
	ledgerTestNear(t, *b.SevenDay.UsageUSD, 12)
	ledgerTestNear(t, *s.SevenDay.UsageUSD, 27)
	ledgerTestNear(t, *a.SevenDay.UsageUSD+*b.SevenDay.UsageUSD+*s.UnassignedUsage.SevenDay.UsageUSD, *s.SevenDay.UsageUSD)
	ledgerTestNear(t, *a.CumulativeValueUSD+*b.CumulativeValueUSD+s.UnassignedUsage.ServicePeriod.TotalCostUSD, s.CumulativeValueUSD)
	if s.AttributionComplete || s.UnassignedUsage.ServicePeriod.Requests != 5 {
		t.Fatal("unassigned fallback hidden")
	}
	if a.PlanType != nil || a.UpdatedAt != nil || a.SubscriptionWeeklyQuota != nil {
		t.Fatal("invented plan, sampling time, or per-card shared pool")
	}
	if b.Status != "error" || s.AccountCount != 2 {
		t.Fatal("error-status card excluded")
	}
	if s.FiveHour.UsageCostField != "actual_cost" || !*s.CounterComparison["seven_day"].Discrepancy {
		t.Fatal("cost field or counter discrepancy missing")
	}
	ledgerTestNear(t, *s.CounterComparison["seven_day"].DeltaUSD, 72)
	if *a.FiveHour.ResetsAt != sub.FiveStart.Add(5*time.Hour).Format(time.RFC3339Nano) || a.FiveHour.RemainingSeconds != 14400 {
		t.Fatal("fake reset/countdown")
	}
	if s.CumulativeScope != "service_period" || s.CumulativeRequests != 35 {
		t.Fatal("weekly confused with cumulative")
	}
}

func TestAuthorizedLedgerTargetDoesNotChangeDenominator(t *testing.T) {
	out := projectAuthorizedLedger([]authorizedLedgerSubscription{ledgerTestSub()}, ledgerInt(4), ledgerTestNow())
	if len(out.Accounts) != 1 || out.Accounts[0].AccountID != 4 {
		t.Fatal("target not filtered")
	}
	ledgerTestNear(t, *out.Accounts[0].SevenDay.LimitUSD, 140)
	ledgerTestNear(t, *out.SubscriptionSummaries[0].SevenDay.UsageUSD, 27)
	if out.SubscriptionSummaries[0].AccountCount != 2 {
		t.Fatal("target changed card count")
	}
	unauthorized := projectAuthorizedLedger([]authorizedLedgerSubscription{ledgerTestSub()}, ledgerInt(999), ledgerTestNow())
	if len(unauthorized.Accounts) != 0 || len(unauthorized.SubscriptionSummaries) != 0 {
		t.Fatal("unauthorized target leaked summary")
	}
}

func TestAuthorizedLedgerWindowSemantics(t *testing.T) {
	now := ledgerTestNow()
	expired := now.Add(-5 * time.Hour)
	future := now.Add(time.Minute)
	active := now.Add(-time.Hour)
	for _, tc := range []struct {
		name     string
		anchor   *time.Time
		requests int64
		counter  float64
		status   string
		unknown  bool
	}{
		{"absent with ledger", nil, 1, 0, "unknown_anchor", true}, {"absent with counter", nil, 0, 2, "unknown_anchor", true},
		{"authoritative not started", nil, 0, 0, "not_started", false}, {"expired boundary", &expired, 5, 7, "expired", false},
		{"future anchor", &future, 0, 0, "invalid_future_anchor", true}, {"active zero", &active, 0, 0, "active", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := ledgerWindow(tc.anchor, 5*time.Hour, now, ledgerFloat(20), tc.requests, tc.counter, LedgerPeriodUsage{}, "card_attributed")
			if w.Status != tc.status || (w.UsageUSD == nil) != tc.unknown {
				t.Fatalf("unexpected window: %+v", w)
			}
			if tc.unknown && (w.Utilization != nil || w.TotalCostUSD != nil) {
				t.Fatal("unknown coerced to zero")
			}
			if !tc.unknown {
				ledgerTestNear(t, *w.UsageUSD, 0)
			}
			if tc.anchor == nil && w.ResetsAt != nil {
				t.Fatal("invented reset")
			}
			if tc.status == "expired" && ledgerCounter(7, w).DeltaUSD != nil {
				t.Fatal("expired counter compared to new zero window")
			}
		})
	}
}

func TestAuthorizedLedgerEmptyArrays(t *testing.T) {
	out := projectAuthorizedLedger(nil, nil, ledgerTestNow())
	data, err := json.Marshal(out)
	if err != nil || string(data) != "{\"accounts\":[],\"subscription_summaries\":[]}" {
		t.Fatalf("empty payload: %s %v", data, err)
	}
}

func TestAuthorizedLedgerServiceReadErrors(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &SubscriptionService{entClient: dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))}
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		rows     *sqlmock.Rows
		queryErr error
		wantErr  bool
	}{
		{name: "empty", rows: sqlmock.NewRows([]string{"id"})},
		{name: "query failure", queryErr: errors.New("read failure"), wantErr: true},
		{name: "row iteration failure", rows: sqlmock.NewRows([]string{"id"}).AddRow(1).RowError(0, errors.New("iteration failure")), wantErr: true},
		{name: "scan failure", rows: sqlmock.NewRows([]string{"id"}).AddRow(1), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exp := mock.ExpectQuery(regexp.QuoteMeta(authorizedAccountsLedgerQuery)).WithArgs(int64(2), sqlmock.AnyArg())
			if tc.queryErr != nil {
				exp.WillReturnError(tc.queryErr)
			} else {
				exp.WillReturnRows(tc.rows)
			}
			out, err := svc.ListAuthorizedAccountsUsageProjection(ctx, 2, nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("out=%+v err=%v", out, err)
			}
			if err == nil && (out.Accounts == nil || out.SubscriptionSummaries == nil) {
				t.Fatal("null arrays")
			}
		})
	}
	if _, err := svc.ListAuthorizedAccountsUsageProjection(ctx, 2, ledgerInt(0)); err == nil {
		t.Fatal("invalid target accepted")
	}
	if _, err := svc.ListAuthorizedAccountsUsageProjection(ctx, 0, nil); err == nil {
		t.Fatal("invalid user accepted")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// This test uses TEMP tables on an explicitly provided isolated PostgreSQL DSN.
// It never connects to production and never changes persistent tables.
func TestAuthorizedLedgerPostgres(t *testing.T) {
	dsn := os.Getenv("AUTHORIZED_LEDGER_TEST_DSN")
	if dsn == "" {
		t.Skip("set AUTHORIZED_LEDGER_TEST_DSN to an isolated PostgreSQL database")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	fixtures := `
 CREATE TEMP TABLE groups(id bigint,deleted_at timestamptz,status text,five_hour_limit_enabled bool,five_hour_limit_usd numeric,weekly_limit_usd numeric);
 CREATE TEMP TABLE user_subscriptions(id bigint,user_id bigint,group_id bigint,starts_at timestamptz,expires_at timestamptz,status text,deleted_at timestamptz,five_hour_window_start timestamptz,weekly_window_start timestamptz,five_hour_usage_usd numeric,weekly_usage_usd numeric);
 CREATE TEMP TABLE user_allowed_groups(user_id bigint,group_id bigint);
 CREATE TEMP TABLE accounts(id bigint,name text,platform text,status text,deleted_at timestamptz,schedulable bool,credentials jsonb,extra jsonb);
 CREATE TEMP TABLE account_groups(account_id bigint,group_id bigint);
 CREATE TEMP TABLE usage_logs(id bigint,user_id bigint,group_id bigint,subscription_id bigint,account_id bigint,created_at timestamptz,total_cost numeric,actual_cost numeric);
 INSERT INTO groups VALUES (2,NULL,'active',true,40,280),(4,NULL,'active',true,20,140),(6,NULL,'active',true,20,140),(7,NULL,'active',true,20,140),(8,NULL,'active',true,20,140),(9,NULL,'active',true,20,140);
 INSERT INTO user_subscriptions VALUES
 (1,2,2,'2026-11-01','2026-12-01','active',NULL,'2026-11-12 11:00Z','2026-11-10',7,50),
 (2,3,4,'2026-11-01','2026-12-01','active',NULL,'2026-11-12 11:00Z','2026-11-10',1,1),
 (3,2,6,'2026-11-01','2026-12-01','active',NULL,NULL,NULL,0,0),
 (4,2,7,'2026-10-01','2026-11-12 12:00Z','active',NULL,NULL,NULL,0,0),
 (5,2,8,'2026-11-13','2026-12-13','active',NULL,NULL,NULL,0,0),
 (6,2,9,'2026-11-01','2026-12-01','cancelled',NULL,NULL,NULL,0,0),
 (90,2,2,'2026-11-05','2026-11-06','expired','2026-11-07',NULL,NULL,0,0);
 INSERT INTO user_allowed_groups VALUES (2,2),(2,4),(3,4),(2,7),(2,8),(2,9);
 INSERT INTO accounts VALUES
 (3,'one','anthropic','active',NULL,true,'{}','{}'),(4,'two','anthropic','error',NULL,false,'{}','{}'),
 (5,'single','anthropic','error',NULL,false,'{}','{}'),(18,'fallback','antigravity','active',NULL,true,'{}','{}');
 INSERT INTO account_groups VALUES (3,2),(4,2),(5,4);
 INSERT INTO usage_logs VALUES
 (1,2,2,1,3,'2026-11-12 11:30Z',10,5),
 (2,2,2,NULL,4,'2026-11-11',20,10),
 (3,2,2,1,18,'2026-11-12 11:40Z',30,15),
 (4,2,2,1,3,'2026-11-02',40,20),
 (5,2,2,1,3,'2026-11-10',50,25),
 (6,2,2,1,4,'2026-11-12 11:00Z',2,1),
 (7,3,4,NULL,18,'2026-11-12 11:30Z',70,35),
 (8,2,2,NULL,3,'2026-11-05 12:00Z',1000,500),
 (9,2,2,999,3,'2026-11-12 11:30Z',1000,500),
 (10,3,2,1,3,'2026-11-12 11:30Z',1000,500),
 (11,2,4,1,3,'2026-11-12 11:30Z',1000,500),
 (12,2,2,1,3,'2026-10-31',1000,500),
 (13,2,2,1,3,'2026-12-01',1000,500),
 (14,2,2,1,3,'2026-11-12 13:00Z',1000,500),
 (15,2,2,NULL,3,'2026-11-01',4,2);
 `
	if _, err = db.ExecContext(ctx, fixtures); err != nil {
		t.Fatal(err)
	}
	query := func(user int64) []authorizedLedgerSubscription {
		t.Helper()
		rows, err := db.QueryContext(ctx, authorizedAccountsLedgerQuery, user, ledgerTestNow())
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := []authorizedLedgerSubscription{}
		for rows.Next() {
			var s authorizedLedgerSubscription
			var c, b []byte
			if err := rows.Scan(&s.ID, &s.GroupID, &s.StartsAt, &s.ExpiresAt, &s.FiveStart, &s.WeekStart, &s.FiveLimit, &s.WeekLimit, &s.FiveCounter, &s.WeekCounter, &c, &b); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(c, &s.Cards); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &s.Buckets); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	subs := query(2)
	if len(subs) != 1 {
		t.Fatalf("entitlement leaked: %+v", subs)
	}
	out := projectAuthorizedLedger(subs, nil, ledgerTestNow())
	s := out.SubscriptionSummaries[0]
	if s.CumulativeRequests != 7 {
		t.Fatalf("scope/ambiguous NULL subscription filter failed: %+v", s)
	}
	ledgerTestNear(t, s.CumulativeValueUSD, 156)
	ledgerTestNear(t, s.CumulativeActualCostUSD, 78)
	ledgerTestNear(t, *s.SevenDay.UsageUSD, 56)
	ledgerTestNear(t, *s.FiveHour.UsageUSD, 21)
	ledgerTestNear(t, s.UnassignedUsage.ServicePeriod.ActualCostUSD, 15)
	if len(out.Accounts) != 2 || *out.Accounts[0].CumulativeRequests != 4 || *out.Accounts[1].CumulativeRequests != 2 {
		t.Fatalf("native attribution failed: %+v", out.Accounts)
	}
	ledgerTestNear(t, *out.Accounts[1].SevenDay.UsageUSD, 11)
	single := projectAuthorizedLedger(query(3), nil, ledgerTestNow())
	if len(single.Accounts) != 1 || !single.SubscriptionSummaries[0].AttributionComplete {
		t.Fatalf("single fallback failed: %+v", single)
	}
	ledgerTestNear(t, *single.Accounts[0].CumulativeValueUSD, 70)
	ledgerTestNear(t, *single.Accounts[0].CumulativeActualCostUSD, 35)
	if len(query(999)) != 0 {
		t.Fatal("other user leaked")
	}
}
