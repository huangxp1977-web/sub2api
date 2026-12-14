package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
)

func TestFulfillmentAdmissionViaUsageLimits(t *testing.T) {
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_DB328_SCOPES", "1:2:3")
	t.Setenv("FULFILLMENT_BINARY_SHA256", strings.Repeat("a", 64))
	t.Setenv("FULFILLMENT_CONTRACT_SHA256", strings.Repeat("b", 64))
	for _, tc := range []struct {
		name      string
		row       bool
		exhausted bool
		want      error
	}{
		{name: "pending legacy fallback"},
		{name: "complete available", row: true},
		{name: "complete exhausted", row: true, exhausted: true, want: ErrWeeklyLimitExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, m, e := sqlmock.New()
			if e != nil {
				t.Fatal(e)
			}
			defer db.Close()
			s := &SubscriptionService{entClient: dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))}
			rows := sqlmock.NewRows([]string{"exhausted"})
			if tc.row {
				rows.AddRow(tc.exhausted)
			}
			m.ExpectQuery("SELECT NOT EXISTS").WithArgs(int64(1), int64(2), int64(3)).WillReturnRows(rows)
			e = s.CheckUsageLimits(context.Background(), &UserSubscription{ID: 2, UserID: 1, GroupID: 3}, &Group{}, 0)
			if e != tc.want {
				t.Fatalf("got %v want %v", e, tc.want)
			}
			if e = m.ExpectationsWereMet(); e != nil {
				t.Fatal(e)
			}
		})
	}
	// Unlisted subjects require neither schema nor a database client.
	s := &SubscriptionService{}
	if e := s.CheckUsageLimits(context.Background(), &UserSubscription{ID: 9, UserID: 9, GroupID: 9}, &Group{}, 0); e != nil {
		t.Fatal(e)
	}
	projection := &AuthorizedAccountsUsageProjection{Accounts: []UserAuthorizedAccountUsage{{SubscriptionID: 9, GroupID: 9}}}
	if e := s.attachPersistentFulfillment(context.Background(), 9, nil, projection, time.Now()); e != nil {
		t.Fatal(e)
	}
	// Membership is independent of legacy projection rows; absent card provenance
	// must not be published as approved evidence.
	db, m, e := sqlmock.New()
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	scoped := &SubscriptionService{entClient: dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))}
	now := time.Now()
	empty := &AuthorizedAccountsUsageProjection{}
	m.ExpectQuery("SELECT c.user_id").WithArgs(int64(1), now).WillReturnRows(sqlmock.NewRows([]string{"user", "sub", "group", "card", "ordinal", "effective", "expiry", "capacity", "start", "end", "coverage", "actual", "updated", "capacity_source", "expiry_source", "lifecycle", "pristine"}).AddRow(1, 2, 3, 99, 1, now.Add(-time.Hour), nil, "140", now.Add(-time.Hour), now.Add(time.Hour), "complete", "0", nil, "", "", "null", false))
	if e = scoped.attachPersistentFulfillment(context.Background(), 1, nil, empty, now); e != nil {
		t.Fatal(e)
	}
	if len(empty.Accounts) != 1 || empty.Accounts[0].Fulfillment.Status != "pending" || empty.Accounts[0].Fulfillment.CapacitySource != nil {
		t.Fatalf("unproven card projection: %+v", empty.Accounts)
	}
	if e = m.ExpectationsWereMet(); e != nil {
		t.Fatal(e)
	}
	t.Setenv("FULFILLMENT_BINARY_SHA256", "bad")
	if managed, e := fulfillmentUsageManaged(&UsageLog{UserID: 9, SubscriptionID: func() *int64 { v := int64(9); return &v }()}); e != nil || managed {
		t.Fatal(managed, e)
	}
	// Native quotas are independent and run before the shared gate.
	limit := 1.0
	if e := s.CheckUsageLimits(context.Background(), &UserSubscription{ID: 2, UserID: 1, GroupID: 3, WeeklyUsageUSD: 2}, &Group{WeeklyLimitUSD: &limit}, 0); e != ErrWeeklyLimitExceeded {
		t.Fatal(e)
	}
}
