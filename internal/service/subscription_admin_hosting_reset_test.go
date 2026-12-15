package service

import (
	"context"
	"database/sql"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestAdminHostingAdmissionResetSemantics(t *testing.T) {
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
SET TIME ZONE 'UTC';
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

	originalZone := timezone.Location().String()
	originalLocal := time.Local
	require.NoError(t, timezone.Init("UTC"))
	t.Cleanup(func() { require.NoError(t, timezone.Init(originalZone)); time.Local = originalLocal })

	// Historical first-midnight anchors and non-midnight daily anchors are
	// supported by the existing admission model, not synthetic bad rows.
	starts := time.Date(2026, 11, 13, 12, 30, 0, 0, time.UTC)
	midnight := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	daily := time.Date(2026, 11, 15, 10, 30, 0, 0, time.UTC)
	expiry := starts.Add(40 * 24 * time.Hour)
	_, err = db.ExecContext(ctx, `UPDATE user_subscriptions SET starts_at=$1,expires_at=$2,daily_window_start=$3,weekly_window_start=$4,monthly_window_start=$4 WHERE id=20`, starts, expiry, daily, midnight)
	require.NoError(t, err)
	detail, err := s.GetAdminHostingUser(ctx, 2)
	require.NoError(t, err)
	got := detail.ServiceStatuses[0]
	model := UserSubscription{StartsAt: got.StartsAt, ExpiresAt: got.ExpiresAt, DailyWindowStart: got.Daily.WindowStart, WeeklyWindowStart: got.Weekly.WindowStart, MonthlyWindowStart: got.Monthly.WindowStart}
	for _, v := range []struct {
		name             string
		actual, expected *time.Time
	}{
		{"daily", got.Daily.ResetsAt, model.DailyResetTime()},
		{"weekly", got.Weekly.ResetsAt, model.WeeklyResetTime()},
		{"monthly", got.Monthly.ResetsAt, model.MonthlyResetTime()},
	} {
		t.Run(v.name, func(t *testing.T) {
			require.NotNil(t, v.actual)
			require.NotNil(t, v.expected)
			require.True(t, v.actual.Equal(*v.expected), "admin=%s admission=%s", v.actual, v.expected)
		})
	}
	t.Run("ordinary_control", func(t *testing.T) {
		anchor := midnight.Add(24 * time.Hour)
		_, e := db.ExecContext(ctx, `UPDATE user_subscriptions SET daily_window_start=$1,weekly_window_start=$1,monthly_window_start=$1 WHERE id=20`, anchor)
		require.NoError(t, e)
		d, e := s.GetAdminHostingUser(ctx, 2)
		require.NoError(t, e)
		v := d.ServiceStatuses[0]
		normal := UserSubscription{StartsAt: v.StartsAt, ExpiresAt: v.ExpiresAt, DailyWindowStart: v.Daily.WindowStart, WeeklyWindowStart: v.Weekly.WindowStart, MonthlyWindowStart: v.Monthly.WindowStart}
		require.True(t, d.ServiceStatuses[0].Daily.ResetsAt.Equal(*normal.DailyResetTime()))
		require.True(t, d.ServiceStatuses[0].Weekly.ResetsAt.Equal(*normal.WeeklyResetTime()))
		require.True(t, d.ServiceStatuses[0].Monthly.ResetsAt.Equal(*normal.MonthlyResetTime()))
	})
	t.Run("configured_timezone_readonly", func(t *testing.T) {
		for _, zone := range []string{"UTC", "Asia/Shanghai", "America/New_York"} {
			t.Run(zone, func(t *testing.T) {
				require.NoError(t, timezone.Init(zone))
				loc := timezone.Location()
				// New York crosses the spring DST boundary: next midnight is
				// 23 elapsed hours after this midnight, not a fixed 24h.
				start := time.Date(2026, 3, 8, 12, 30, 0, 0, loc)
				initial := time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
				daily := time.Date(2026, 3, 8, 10, 30, 0, 0, loc)
				end := start.Add(40 * 24 * time.Hour)
				for _, scenario := range []string{"legacy", "ordinary", "short", "nil"} {
					t.Run(scenario, func(t *testing.T) {
						anchor := initial
						d := &daily
						w := &anchor
						m := &anchor
						expires := end
						if scenario == "ordinary" {
							anchor = initial.AddDate(0, 0, 1)
							d = &anchor
						}
						if scenario == "short" {
							expires = start.Add(18 * time.Hour)
							d = &start
						}
						if scenario == "nil" {
							d = nil
							w = nil
							m = nil
						}
						_, e := db.ExecContext(ctx, `SET default_transaction_read_only=off`)
						require.NoError(t, e)
						_, e = db.ExecContext(ctx, `UPDATE user_subscriptions SET starts_at=$1,expires_at=$2,daily_window_start=$3,weekly_window_start=$4,monthly_window_start=$5,daily_usage_usd=12.34,weekly_usage_usd=140.012,monthly_usage_usd=234.56 WHERE id=20`, start, expires, d, w, m)
						require.NoError(t, e)
						snapshot := func() string {
							var raw string
							require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(us)::text FROM user_subscriptions us WHERE id=20`).Scan(&raw))
							return raw
						}
						before := snapshot()
						_, e = db.ExecContext(ctx, `SET default_transaction_read_only=on`)
						require.NoError(t, e)
						result, e := s.GetAdminHostingUser(ctx, 2)
						require.NoError(t, e)
						got := result.ServiceStatuses[0]
						// Compare the same hydrated timestamps used by the repository;
						// lib/pq supplies the database session zone, not the input Location.
						model := UserSubscription{StartsAt: got.StartsAt, ExpiresAt: got.ExpiresAt, DailyWindowStart: got.Daily.WindowStart, WeeklyWindowStart: got.Weekly.WindowStart, MonthlyWindowStart: got.Monthly.WindowStart}
						require.Equal(t, before, snapshot())
						require.InDelta(t, 12.34, got.Daily.UsageUSD, 1e-9)
						require.InDelta(t, 140.012, got.Weekly.UsageUSD, 1e-9)
						require.InDelta(t, 234.56, got.Monthly.UsageUSD, 1e-9)
						equalTime := func(a, b *time.Time) {
							if b == nil {
								require.Nil(t, a)
								return
							}
							require.NotNil(t, a)
							require.True(t, a.Equal(*b), "got %v expected %v", a, b)
						}
						equalTime(got.Daily.WindowStart, d)
						equalTime(got.Weekly.WindowStart, w)
						equalTime(got.Monthly.WindowStart, m)
						equalTime(got.Daily.ResetsAt, model.DailyResetTime())
						equalTime(got.Weekly.ResetsAt, model.WeeklyResetTime())
						equalTime(got.Monthly.ResetsAt, model.MonthlyResetTime())
						if scenario == "nil" {
							return
						}
						expectedDaily := time.Date(2026, 3, 9, 0, 0, 0, 0, loc)
						if scenario == "ordinary" {
							expectedDaily = time.Date(2026, 3, 10, 0, 0, 0, 0, loc)
						}
						if scenario == "short" {
							expectedDaily = expires
						}
						equalTime(got.Daily.ResetsAt, &expectedDaily)
						base := anchor
						// Existing windowResetAnchor retains the hydrated source zone.
						// Only a first-midnight value in that zone is corrected.
						sourceStart := start.In(got.StartsAt.Location())
						sourceMidnight := time.Date(sourceStart.Year(), sourceStart.Month(), sourceStart.Day(), 0, 0, 0, 0, sourceStart.Location())
						if anchor.Equal(sourceMidnight) && sourceMidnight.Before(sourceStart) {
							base = start
						}
						expectedWeek := base.Add(7 * 24 * time.Hour)
						expectedMonth := base.Add(30 * 24 * time.Hour)
						equalTime(got.Weekly.ResetsAt, &expectedWeek)
						equalTime(got.Monthly.ResetsAt, &expectedMonth)
					})
				}
			})
		}
		_, e := db.ExecContext(ctx, `SET default_transaction_read_only=off`)
		require.NoError(t, e)
		require.NoError(t, timezone.Init("UTC"))
	})
	t.Run("short_daily_quota", func(t *testing.T) {
		shortEnd := starts.Add(18 * time.Hour)
		_, e := db.ExecContext(ctx, `UPDATE user_subscriptions SET starts_at=$1,expires_at=$2,daily_window_start=$1 WHERE id=20`, starts, shortEnd)
		require.NoError(t, e)
		d, e := s.GetAdminHostingUser(ctx, 2)
		require.NoError(t, e)
		v := d.ServiceStatuses[0]
		short := UserSubscription{StartsAt: v.StartsAt, ExpiresAt: v.ExpiresAt, DailyWindowStart: v.Daily.WindowStart}
		require.True(t, d.ServiceStatuses[0].Daily.ResetsAt.Equal(*short.DailyResetTime()), "admin=%s admission=%s", d.ServiceStatuses[0].Daily.ResetsAt, short.DailyResetTime())
	})
}
