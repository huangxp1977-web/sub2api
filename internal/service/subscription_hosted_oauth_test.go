package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/lib/pq"
)

func TestHostedOAuthPostgres(t *testing.T) {
	dsn := os.Getenv("AUTHORIZED_LEDGER_TEST_DSN")
	if dsn == "" {
		t.Skip("AUTHORIZED_LEDGER_TEST_DSN is not set")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("fixture SQL: %v", err)
		}
	}
	// TEMP tables shadow production names without changing persistent data.
	exec(`CREATE TEMP TABLE users (id bigint PRIMARY KEY, status text, deleted_at timestamptz);
CREATE TEMP TABLE groups (id bigint PRIMARY KEY, subscription_type text, status text, deleted_at timestamptz, weekly_limit_usd double precision);
CREATE TEMP TABLE user_allowed_groups (user_id bigint, group_id bigint);
CREATE TEMP TABLE user_subscriptions (id bigint PRIMARY KEY, user_id bigint, group_id bigint, status text, deleted_at timestamptz, starts_at timestamptz, expires_at timestamptz, weekly_window_start timestamptz, weekly_usage_usd double precision);
CREATE TEMP TABLE accounts (id bigint PRIMARY KEY, name text, platform text, type text, status text, schedulable boolean, deleted_at timestamptz, credentials jsonb, extra jsonb, expires_at timestamptz, session_window_end timestamptz);
CREATE TEMP TABLE account_groups (account_id bigint, group_id bigint, created_at timestamptz);
CREATE TEMP TABLE usage_logs (id bigint PRIMARY KEY, user_id bigint, group_id bigint, subscription_id bigint, account_id bigint, created_at timestamptz, total_cost double precision, actual_cost double precision);`)

	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(-20 * 24 * time.Hour)
	end := now.Add(10 * 24 * time.Hour)
	week := now.Add(-48 * time.Hour)
	old := now.Add(-15 * 24 * time.Hour)
	recent := now.Add(-24 * time.Hour)
	expires41 := now.Add(2 * 24 * time.Hour)
	expires42 := now.Add(-time.Hour)
	exec(`INSERT INTO users VALUES (2,'active',NULL),(3,'active',NULL);
INSERT INTO groups VALUES
 (10,'subscription','active',NULL,700),
 (11,'subscription','active',NULL,700),
 (12,'standard','active',NULL,700),
 (13,'standard','active',NULL,700),
 (14,'standard','active',NULL,700);
INSERT INTO user_allowed_groups VALUES (2,12),(2,13),(2,14);`)
	for _, sub := range []struct{ id, group, counter int64 }{{100, 10, 105}, {101, 11, 40}, {102, 14, 50}} {
		exec(`INSERT INTO user_subscriptions VALUES ($1,2,$2,'active',NULL,$3,$4,$5,$6)`, sub.id, sub.group, start, end, week, sub.counter)
	}
	exec(`INSERT INTO accounts (id,name,platform,type,status,schedulable,credentials,extra,expires_at,session_window_end) VALUES
 (41,'first','AnThRoPiC','oauth','active',true,'{}','{}',$1,$3),
 (42,'paused','CLAUDE','oauth','paused',false,'{}','{}',$2,$3),
 (43,'api','anthropic','apikey','active',true,'{}','{}',NULL,NULL),
 (44,'unknown','anthropic','unknown','active',true,'{}','{}',NULL,NULL),
 (45,'null-type','claude',NULL,'active',true,'{}','{}',NULL,NULL),
 (46,'other-platform','antigravity','oauth','active',true,'{}','{}',NULL,NULL),
 (51,'standard-first','ANTHROPIC','oauth','active',true,'{}','{}',NULL,$3),
 (52,'standard-paused','Claude','oauth','paused',false,'{}','{}',NULL,$3),
 (53,'standard-api','anthropic','apikey','active',true,'{}','{}',NULL,NULL),
 (54,'standard-unknown','claude','unknown','active',true,'{}','{}',NULL,NULL),
 (55,'standard-null','anthropic',NULL,'active',true,'{}','{}',NULL,NULL),
 (56,'standard-other','antigravity','oauth','active',true,'{}','{}',NULL,NULL)`, expires41, expires42, now.Add(time.Hour))
	// Card 42 has the earliest membership, not the smallest account ID.
	// Old usage predates both memberships; recent usage follows both.
	exec(`INSERT INTO account_groups VALUES (41,10,$1),(42,10,$2),
 (43,10,$2),(44,10,$2),(45,10,$2),(46,10,$2),
 (43,11,$2),(51,12,$2),(52,12,$2),(53,12,$2),
 (54,12,$2),(55,12,$2),(56,12,$2),(53,13,$2),(53,14,$2)`, now.Add(-8*24*time.Hour), now.Add(-12*24*time.Hour))
	exec(`INSERT INTO usage_logs VALUES
 (1,2,10,100,41,$1,10,5),
 (2,2,10,100,42,$2,20,10),
 (3,2,10,100,43,$2,30,15),
 (4,2,10,100,46,$2,40,20),
 (5,2,10,100,44,$2,50,25),
 (6,2,10,100,45,$1,60,30),
 (7,2,10,NULL,NULL,$2,70,35),
 (8,2,11,101,43,$2,80,40),
 (9,2,11,101,43,$1,90,45),
 (10,2,14,102,53,$2,100,50),
 (11,3,10,100,41,$2,10000,10000),
 (12,2,10,999,41,$2,10000,10000),
 (13,2,10,100,41,$3,10000,10000),
 (14,2,10,100,41,$4,10000,10000)`, old, recent, start.Add(-time.Hour), now.Add(time.Hour))

	near := func(got, want float64) {
		t.Helper()
		if math.IsNaN(got) || math.Abs(got-want) > 1e-8 {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	// Exercise the actual ledger SQL independently of the service projection.
	rows, err := db.QueryContext(ctx, authorizedAccountsLedgerQuery, int64(2), now)
	if err != nil {
		t.Fatal(err)
	}
	raw := make(map[int64]authorizedLedgerSubscription)
	for rows.Next() {
		var sub authorizedLedgerSubscription
		var cards, buckets []byte
		if err := rows.Scan(&sub.ID, &sub.GroupID, &sub.StartsAt, &sub.ExpiresAt, &sub.WeekStart, &sub.WeekLimit, &sub.WeekCounter, &cards, &buckets); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(cards, &sub.Cards); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(buckets, &sub.Buckets); err != nil {
			t.Fatal(err)
		}
		raw[sub.ID] = sub
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 3 || len(raw[100].Cards) != 2 || len(raw[101].Cards) != 0 || len(raw[102].Cards) != 0 {
		t.Fatalf("incorrect ledger inventory: %+v", raw)
	}
	mixed := raw[100]
	if mixed.Cards[0].ID != 41 || mixed.Cards[1].ID != 42 || mixed.Cards[1].Status != "paused" {
		t.Fatalf("OAuth cards or paused card missing: %+v", mixed.Cards)
	}
	if len(mixed.Buckets) != 2 {
		t.Fatalf("unexpected mixed buckets: %+v", mixed.Buckets)
	}
	for _, b := range mixed.Buckets {
		if b.CardID == nil {
			t.Fatalf("mixed usage unexpectedly unassigned: %+v", b)
		}
		switch *b.CardID {
		case 41:
			if b.Requests != 1 || b.WeekRequests != 0 {
				t.Fatalf("direct attribution changed: %+v", b)
			}
			near(b.Total, 10)
			near(b.Actual, 5)
			near(b.WeekTotal, 0)
			near(b.WeekActual, 0)
		case 42:
			if b.Requests != 6 || b.WeekRequests != 5 {
				t.Fatalf("existing membership-order fallback changed: %+v", b)
			}
			near(b.Total, 270)
			near(b.Actual, 135)
			near(b.WeekTotal, 210)
			near(b.WeekActual, 105)
		default:
			t.Fatalf("non-OAuth bucket: %+v", b)
		}
	}
	for _, id := range []int64{101, 102} {
		buckets := raw[id].Buckets
		if len(buckets) != 1 || buckets[0].CardID != nil {
			t.Fatalf("API-only subscription %d must be unassigned: %+v", id, buckets)
		}
	}

	stdRows, err := db.QueryContext(ctx, authorizedStandardInventoryQuery, int64(2))
	if err != nil {
		t.Fatal(err)
	}
	var standardIDs []int64
	for stdRows.Next() {
		var card authorizedLedgerCard
		var groupID int64
		var extra []byte
		if err := stdRows.Scan(&card.ID, &groupID, &card.Platform, &card.Status, &card.Name, &card.PlanType, &card.SubscriptionCreatedAt, &extra, &card.SessionWindowEnd); err != nil {
			t.Fatal(err)
		}
		if groupID != 12 {
			t.Fatalf("unexpected standard group: %d", groupID)
		}
		standardIDs = append(standardIDs, card.ID)
	}
	if err := stdRows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := stdRows.Close(); err != nil {
		t.Fatal(err)
	}
	if len(standardIDs) != 2 || standardIDs[0] != 51 || standardIDs[1] != 52 {
		t.Fatalf("incorrect standard OAuth inventory: %v", standardIDs)
	}

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	svc := &SubscriptionService{entClient: client}
	out, err := svc.ListAuthorizedAccountsUsageProjection(ctx, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Accounts) != 4 || len(out.SubscriptionSummaries) != 3 {
		t.Fatalf("incorrect projection sizes: %+v", out)
	}
	accounts := make(map[int64]UserAuthorizedAccountUsage)
	for _, a := range out.Accounts {
		if _, exists := accounts[a.AccountID]; exists {
			t.Fatalf("duplicate account: %d", a.AccountID)
		}
		accounts[a.AccountID] = a
		switch a.AccountID {
		case 41, 42:
			if a.SubscriptionID != 100 {
				t.Fatalf("incorrect subscription: %+v", a)
			}
		case 51, 52:
			if a.SubscriptionID != 0 || a.GroupID != 12 || a.Source != "retained_standard_inventory" || a.CumulativeRequests != nil {
				t.Fatalf("standard inventory gained a synthetic ledger: %+v", a)
			}
		default:
			t.Fatalf("non-hosted-OAuth account exposed: %+v", a)
		}
	}
	for id, expiry := range map[int64]time.Time{41: expires41, 42: expires42} {
		a := accounts[id]
		if a.ServiceExpiresAt == nil || *a.ServiceExpiresAt != expiry.Format(time.RFC3339Nano) {
			t.Fatalf("explicit expiry changed for %d: %+v", id, a.ServiceExpiresAt)
		}
	}
	if accounts[42].Status != "paused" || accounts[52].Status != "paused" {
		t.Fatal("paused unschedulable OAuth cards were filtered")
	}
	if accounts[41].CumulativeRequests == nil || *accounts[41].CumulativeRequests != 1 || accounts[42].CumulativeRequests == nil || *accounts[42].CumulativeRequests != 6 {
		t.Fatal("service projection changed direct or fallback attribution")
	}

	var allRequests, allWeekRequests int64
	var allTotal, allActual, allWeekTotal, allWeekActual float64
	for _, summary := range out.SubscriptionSummaries {
		var total authorizedLedgerBucket
		for _, b := range raw[summary.SubscriptionID].Buckets {
			addLedgerBucket(&total, b)
		}
		if summary.CumulativeRequests != total.Requests || summary.SevenDay == nil || summary.SevenDay.Requests == nil || *summary.SevenDay.Requests != total.WeekRequests {
			t.Fatalf("summary request conservation failed: %+v", summary)
		}
		near(summary.CumulativeValueUSD, total.Total)
		near(summary.CumulativeActualCostUSD, total.Actual)
		if summary.SevenDay.TotalCostUSD == nil || summary.SevenDay.ActualCostUSD == nil {
			t.Fatalf("missing weekly costs: %+v", summary)
		}
		near(*summary.SevenDay.TotalCostUSD, total.WeekTotal)
		near(*summary.SevenDay.ActualCostUSD, total.WeekActual)
		requests := summary.UnassignedUsage.ServicePeriod.Requests
		value := summary.UnassignedUsage.ServicePeriod.TotalCostUSD
		actual := summary.UnassignedUsage.ServicePeriod.ActualCostUSD
		unassignedWeek := summary.UnassignedUsage.SevenDay
		if unassignedWeek == nil || unassignedWeek.Requests == nil || unassignedWeek.TotalCostUSD == nil || unassignedWeek.ActualCostUSD == nil {
			t.Fatalf("missing unassigned weekly ledger: %+v", summary)
		}
		weekRequests := *unassignedWeek.Requests
		weekValue := *unassignedWeek.TotalCostUSD
		weekActual := *unassignedWeek.ActualCostUSD
		for _, a := range out.Accounts {
			if a.SubscriptionID != summary.SubscriptionID {
				continue
			}
			requests += *a.CumulativeRequests
			value += *a.CumulativeValueUSD
			actual += *a.CumulativeActualCostUSD
			weekRequests += *a.SevenDay.Requests
			weekValue += *a.SevenDay.TotalCostUSD
			weekActual += *a.SevenDay.ActualCostUSD
		}
		if requests != total.Requests || weekRequests != total.WeekRequests {
			t.Fatalf("card/unassigned request conservation failed: %+v", summary)
		}
		near(value, total.Total)
		near(actual, total.Actual)
		near(weekValue, total.WeekTotal)
		near(weekActual, total.WeekActual)
		if summary.SubscriptionID == 100 {
			if summary.AccountCount != 2 || !summary.AttributionComplete || summary.UnassignedUsage.ServicePeriod.Requests != 0 {
				t.Fatalf("mixed subscription attribution changed: %+v", summary)
			}
		} else if summary.AccountCount != 0 || summary.AttributionComplete || summary.UnassignedUsage.ServicePeriod.Requests != total.Requests {
			t.Fatalf("API-only usage not retained as unassigned: %+v", summary)
		}
		allRequests += total.Requests
		allTotal += total.Total
		allActual += total.Actual
		allWeekRequests += total.WeekRequests
		allWeekTotal += total.WeekTotal
		allWeekActual += total.WeekActual
	}
	if allRequests != 10 || allWeekRequests != 7 {
		t.Fatalf("scoped requests lost or leaked: service=%d weekly=%d", allRequests, allWeekRequests)
	}
	near(allTotal, 550)
	near(allActual, 275)
	near(allWeekTotal, 390)
	near(allWeekActual, 195)

	apiID := int64(43)
	filtered, err := svc.ListAuthorizedAccountsUsageProjection(ctx, 2, &apiID)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Accounts) != 0 || len(filtered.SubscriptionSummaries) != 0 {
		t.Fatalf("target API account exposed: %+v", filtered)
	}
	for _, target := range []*int64{nil, &apiID, ledgerInt(41), ledgerInt(51)} {
		other, err := svc.ListAuthorizedAccountsUsageProjection(ctx, 3, target)
		if err != nil {
			t.Fatal(err)
		}
		if len(other.Accounts) != 0 || len(other.SubscriptionSummaries) != 0 {
			t.Fatalf("cross-tenant inventory or ledger exposed: %+v", other)
		}
	}
}
