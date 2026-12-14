package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestAdminHostingPostgres(t *testing.T) {
	dsn := os.Getenv("AUTHORIZED_LEDGER_TEST_DSN")
	if dsn == "" {
		t.Skip("AUTHORIZED_LEDGER_TEST_DSN is not set")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// All fixture writes are connection-local TEMP tables, never real data.
	_, err = db.ExecContext(ctx, `
CREATE TEMP TABLE users (id bigint, email text, status text, deleted_at timestamptz);
CREATE TEMP TABLE groups (id bigint, name text, status text, platform text, subscription_type text, daily_limit_usd numeric, weekly_limit_usd numeric, monthly_limit_usd numeric, deleted_at timestamptz);
CREATE TEMP TABLE user_allowed_groups (user_id bigint, group_id bigint);
CREATE TEMP TABLE user_subscriptions (id bigint, user_id bigint, group_id bigint, status text, starts_at timestamptz, expires_at timestamptz, daily_window_start timestamptz, weekly_window_start timestamptz, monthly_window_start timestamptz, daily_usage_usd numeric DEFAULT 0, weekly_usage_usd numeric DEFAULT 0, monthly_usage_usd numeric DEFAULT 0, deleted_at timestamptz);
CREATE TEMP TABLE accounts (id bigint, name text, platform text, type text, status text, credentials jsonb, extra jsonb, session_window_end timestamptz, expires_at timestamptz, deleted_at timestamptz);
CREATE TEMP TABLE account_groups (account_id bigint, group_id bigint, created_at timestamptz);
CREATE TEMP TABLE usage_logs (user_id bigint, group_id bigint, subscription_id bigint, account_id bigint, created_at timestamptz, total_cost numeric, actual_cost numeric);
INSERT INTO users VALUES (2,'Owner%_@example.com','active',NULL),(3,'other@example.com','active',NULL),(4,'expired@example.com','disabled',NULL),(5,'deleted@example.com','active',now()),(6,'standard@example.com','disabled',NULL),(7,'unrelated@example.com','active',NULL),(8,'deletedgroup@example.com','active',NULL);
INSERT INTO groups VALUES (10,'primary','active','anthropic','subscription',20,200,600,NULL),(11,'secondary','active','anthropic','subscription',NULL,NULL,NULL,NULL),(12,'disabled group','disabled','anthropic','subscription',NULL,NULL,NULL,NULL),(13,'standard','disabled','anthropic','standard',NULL,NULL,NULL,NULL),(14,'deleted','active','anthropic','subscription',NULL,NULL,NULL,now());
INSERT INTO user_allowed_groups VALUES (6,13),(8,14);
INSERT INTO user_subscriptions (id,user_id,group_id,status,starts_at,expires_at,daily_window_start,weekly_window_start,monthly_window_start,weekly_usage_usd) VALUES
 (20,2,10,'active',now()-interval '2 days',now()+interval '20 days',now()-interval '1 hour',now()-interval '1 day',now()-interval '2 days',140.012),
 (21,2,11,'active',now()-interval '2 days',now()+interval '20 days',NULL,NULL,NULL,0),
 (30,3,10,'active',now()-interval '2 days',now()+interval '20 days',NULL,now()-interval '1 day',NULL,9),
 (40,4,12,'disabled',now()-interval '40 days',now()-interval '10 days',NULL,NULL,NULL,7),
 (50,5,10,'active',now()-interval '2 days',now()+interval '20 days',NULL,NULL,NULL,0),
 (80,8,14,'active',now()-interval '2 days',now()+interval '20 days',NULL,NULL,NULL,0);
INSERT INTO accounts (id,name,platform,type,status,credentials,extra,session_window_end,expires_at) VALUES
 (41,'first','anthropic','oauth','active','{"plan_type":"max","access_token":"CREDENTIAL_SECRET","nested":{"refresh_token":"NESTED_SECRET"}}','{"private":{"cookie":"EXTRA_SECRET"},"session_window_utilization":0.25}',now()+interval '1 hour',NULL),
 (42,'second','claude','oauth','paused','{"plan_type":"pro","refresh_token":"REFRESH_SECRET"}','{"nested":{"authorization":"AUTH_SECRET"}}',NULL,now()+interval '3 days'),
 (43,'new','anthropic','oauth','active','{}','{}',NULL,NULL),
 (44,'api','anthropic','apikey','active','{}','{}',NULL,NULL),
 (45,'unknown','unknown','oauth','active','{}','{}',NULL,NULL),
 (46,'ag','antigravity','oauth','active','{}','{}',NULL,NULL);
INSERT INTO account_groups SELECT id,10,now()-interval '3 days' FROM accounts;
INSERT INTO usage_logs VALUES (2,10,20,41,now()-interval '2 hours',100,100),(2,10,20,42,now()-interval '1 hour',10,8.866),(3,10,30,41,now()-interval '1 hour',9,9);
`)
	require.NoError(t, err)
	s := &SubscriptionService{entClient: dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))}
	page, err := s.ListAdminHostingUsers(ctx, "", 1, 20)
	require.NoError(t, err)
	require.EqualValues(t, 3, page.Total)
	require.Equal(t, []int64{2, 3, 4}, []int64{page.Items[0].ID, page.Items[1].ID, page.Items[2].ID})
	seen := map[int64]bool{}
	for n := 1; n <= 3; n++ {
		part, e := s.ListAdminHostingUsers(ctx, "", n, 1)
		require.NoError(t, e)
		require.EqualValues(t, 3, part.Total)
		require.Len(t, part.Items, 1)
		require.False(t, seen[part.Items[0].ID])
		seen[part.Items[0].ID] = true
	}
	require.Len(t, seen, 3)
	require.EqualValues(t, 2, page.Items[0].SubscriptionCount)
	require.EqualValues(t, 1, page.Items[2].ExpiredSubscriptionCount)
	for _, search := range []string{"OWNER%_", "2"} {
		page, err = s.ListAdminHostingUsers(ctx, search, 1, 99)
		require.NoError(t, err)
		require.Equal(t, 50, page.PageSize)
		require.EqualValues(t, 1, page.Total)
		require.EqualValues(t, 2, page.Items[0].ID)
	}
	page, err = s.ListAdminHostingUsers(ctx, "not-present", 1000000, 20)
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.EqualValues(t, 1, page.Pages)
	for _, excluded := range []string{"standard@", "6", "deletedgroup@"} {
		filtered, e := s.ListAdminHostingUsers(ctx, excluded, 1, 20)
		require.NoError(t, e)
		require.Zero(t, filtered.Total)
		require.Empty(t, filtered.Items)
	}
	page, err = s.ListAdminHostingUsers(ctx, "", 4, 1)
	require.NoError(t, err)
	require.EqualValues(t, 3, page.Total)
	require.Empty(t, page.Items)
	page, err = s.ListAdminHostingUsers(ctx, "", 2, 1)
	require.NoError(t, err)
	require.EqualValues(t, 3, page.Pages)
	require.EqualValues(t, 3, page.Items[0].ID)

	detail, err := s.GetAdminHostingUser(ctx, 2)
	require.NoError(t, err)
	wire, err := json.Marshal(detail)
	require.NoError(t, err)
	var decoded AdminHostingUserDetail
	require.NoError(t, json.Unmarshal(wire, &decoded))
	require.Equal(t, "current_active_entitlements_only", decoded.ProjectionScope)
	require.Len(t, decoded.ServiceStatuses, 2)
	require.Len(t, decoded.SubscriptionSummaries, 2)
	require.Len(t, decoded.Accounts, 3)
	require.InDelta(t, 140.012, decoded.ServiceStatuses[0].Weekly.UsageUSD, 1e-9)
	require.NotNil(t, decoded.ServiceStatuses[0].Weekly.ResetsAt)
	require.Nil(t, decoded.ServiceStatuses[1].Weekly.WindowStart)
	require.Nil(t, decoded.ServiceStatuses[1].Weekly.ResetsAt)
	require.Nil(t, decoded.ServiceStatuses[1].Weekly.LimitUSD)
	comparison := decoded.SubscriptionSummaries[0].CounterComparison["seven_day"]
	require.NotNil(t, comparison.LedgerActualCostUSD)
	require.NotNil(t, comparison.DeltaUSD)
	require.InDelta(t, 108.866, *comparison.LedgerActualCostUSD, 1e-9)
	require.InDelta(t, 31.146, *comparison.DeltaUSD, 1e-9)
	for i, card := range decoded.Accounts {
		require.EqualValues(t, 41+i, card.AccountID)
		require.Equal(t, "legacy_plan_estimate_not_upstream_verified", card.CardLimitSource)
		require.Equal(t, "not_verified_by_this_endpoint", card.PlanVerification)
		if card.AccountID == 41 {
			require.NotNil(t, card.UpstreamUsage)
			require.NotNil(t, card.FiveHour)
			require.Equal(t, "upstream_passive", card.FiveHour.Source)
			require.NotNil(t, card.ServiceExpiresAt)
			expiry, e := time.Parse(time.RFC3339Nano, *card.ServiceExpiresAt)
			require.NoError(t, e)
			require.WithinDuration(t, decoded.ServiceStatuses[0].ExpiresAt, expiry, time.Microsecond)
		} else {
			require.Nil(t, card.FiveHour)
		}
		if card.AccountID == 42 {
			require.Equal(t, "paused", card.Status)
			require.NotNil(t, card.ServiceExpiresAt)
			expiry, e := time.Parse(time.RFC3339Nano, *card.ServiceExpiresAt)
			require.NoError(t, e)
			require.WithinDuration(t, time.Now().Add(72*time.Hour), expiry, 10*time.Second)
		}
		if card.AccountID == 43 {
			require.Nil(t, card.ServiceExpiresAt)
			require.NotNil(t, card.CumulativeRequests)
			require.Zero(t, *card.CumulativeRequests)
		}
	}
	// Recursively check keys as well as nonempty canary values: nested secrets
	// must not leak through upstream_usage or any other descendant object.
	var tree any
	require.NoError(t, json.Unmarshal(wire, &tree))
	var check func(any)
	check = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			for key, child := range v {
				require.NotContains(t, []string{"credentials", "extra", "access_token", "refresh_token", "cookie", "authorization", "private", "nested"}, key)
				check(child)
			}
		case []any:
			for _, child := range v {
				check(child)
			}
		case string:
			for _, secret := range []string{"CREDENTIAL_SECRET", "NESTED_SECRET", "EXTRA_SECRET", "REFRESH_SECRET", "AUTH_SECRET"} {
				require.NotContains(t, v, secret)
			}
		}
	}
	check(tree)
	disabled, err := s.GetAdminHostingUser(ctx, 4)
	require.NoError(t, err)
	require.Empty(t, disabled.Accounts)
	require.Empty(t, disabled.SubscriptionSummaries)
	require.Len(t, disabled.ServiceStatuses, 1)
	require.Equal(t, "disabled", disabled.Status)
	require.Equal(t, "disabled", disabled.ServiceStatuses[0].Status)
	require.NotNil(t, disabled.ServiceStatuses[0].GroupStatus)
	require.Equal(t, "disabled", *disabled.ServiceStatuses[0].GroupStatus)
	require.True(t, disabled.ServiceStatuses[0].ExpiresAt.Before(time.Now()))
	for _, id := range []int64{5, 999} {
		_, err = s.GetAdminHostingUser(ctx, id)
		require.ErrorIs(t, err, ErrUserNotFound)
	}
}
