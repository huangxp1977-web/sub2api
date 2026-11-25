//go:build acctonlocal

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"net/url"
	"os"
	"sync"
	"testing"
)

// This suite accepts only the dedicated disposable container database.
func TestAcctonIsolatedBilling(t *testing.T) {
	dsn := os.Getenv("ACCTON_ISOLATED_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated DSN not provided")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	require.Equal(t, "/accton_p0_test", u.Path)
	require.Equal(t, "accton-p0-test-pg", u.Hostname())
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	_, err = db.ExecContext(ctx, `CREATE TABLE groups(id bigint primary key,deleted_at timestamptz);
 INSERT INTO groups VALUES(1,NULL),(2,NULL);
 CREATE TABLE api_keys(id bigint primary key,user_id bigint,group_id bigint,deleted_at timestamptz);
 CREATE TABLE user_subscriptions(id bigint primary key,user_id bigint,group_id bigint,deleted_at timestamptz,updated_at timestamptz,five_hour_window_start timestamptz,five_hour_usage_usd numeric(20,8) default 0,daily_usage_usd numeric(20,8) default 0,weekly_usage_usd numeric(20,8) default 0,monthly_usage_usd numeric(20,8) default 0);
 CREATE TABLE usage_billing_dedup(id bigserial,request_id text,api_key_id bigint,request_fingerprint text,unique(request_id,api_key_id));
 CREATE TABLE usage_billing_dedup_archive(request_id text,api_key_id bigint,request_fingerprint text);
 INSERT INTO api_keys VALUES(1,101,1,NULL),(2,101,1,NULL),(3,202,2,NULL);
 INSERT INTO user_subscriptions(id,user_id,group_id) VALUES(1,101,1),(2,202,2);`)
	require.NoError(t, err)
	var legacyCount int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename LIKE 'subscription_service_card_%'`).Scan(&legacyCount))
	require.Zero(t, legacyCount)
	repo := &usageBillingRepository{db: db}
	sid := int64(1)
	apply := func(id string, key, user int64, cost float64) (*service.UsageBillingApplyResult, error) {
		return repo.Apply(ctx, &service.UsageBillingCommand{RequestID: id, APIKeyID: key, UserID: user, AccountID: 99, SubscriptionID: &sid, SubscriptionCost: cost})
	}
	getUsage := func() float64 {
		var v float64
		require.NoError(t, db.QueryRow(`SELECT five_hour_usage_usd FROM user_subscriptions WHERE id=1`).Scan(&v))
		return v
	}
	got, err := apply("one", 1, 101, 3)
	require.NoError(t, err)
	require.True(t, got.Applied)
	got, err = apply("one", 1, 101, 3)
	require.NoError(t, err)
	require.False(t, got.Applied)
	_, err = apply("two", 2, 101, 4)
	require.NoError(t, err)
	require.Equal(t, 7.0, getUsage())
	_, err = apply("one", 1, 101, 9)
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	require.Equal(t, 7.0, getUsage())
	_, err = apply("cross-user", 1, 202, 9)
	require.Error(t, err)
	_, err = apply("cross-key-group", 3, 101, 9)
	require.Error(t, err)
	var claims int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM usage_billing_dedup WHERE request_id IN ('cross-user','cross-key-group')`).Scan(&claims))
	require.Zero(t, claims)
	require.Equal(t, 7.0, getUsage())
	// Failing a later effect must roll back the earlier subscription update and dedup claim.
	_, err = repo.Apply(ctx, &service.UsageBillingCommand{RequestID: "rollback", APIKeyID: 1, UserID: 101, AccountID: 99, SubscriptionID: &sid, SubscriptionCost: 2, BalanceCost: 1})
	require.Error(t, err)
	require.Equal(t, 7.0, getUsage())
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM usage_billing_dedup WHERE request_id='rollback'`).Scan(&claims))
	require.Zero(t, claims)
	_, err = apply("rollback", 1, 101, 2)
	require.NoError(t, err)
	require.Equal(t, 9.0, getUsage())
	_, err = db.Exec(`UPDATE user_subscriptions SET five_hour_window_start=now()-interval '6 hours' WHERE id=1`)
	require.NoError(t, err)
	parallelDB, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer parallelDB.Close()
	parallelDB.SetMaxOpenConns(6)
	parallelRepo := &usageBillingRepository{db: parallelDB}
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, e := parallelRepo.Apply(ctx, &service.UsageBillingCommand{RequestID: fmt.Sprintf("parallel-%d", i/2), APIKeyID: 1, UserID: 101, AccountID: 99, SubscriptionID: &sid, SubscriptionCost: 1})
			errs <- e
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}
	require.Equal(t, 6.0, getUsage())
	for _, col := range []string{"daily_usage_usd", "weekly_usage_usd", "monthly_usage_usd"} {
		var v float64
		require.NoError(t, db.QueryRow(`SELECT `+col+` FROM user_subscriptions WHERE id=1`).Scan(&v))
		require.Equal(t, 15.0, v)
	}
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM usage_billing_dedup WHERE request_id LIKE 'parallel-%'`).Scan(&claims))
	require.Equal(t, 6, claims)
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename LIKE 'subscription_service_card_%'`).Scan(&legacyCount))
	require.Zero(t, legacyCount)
}
