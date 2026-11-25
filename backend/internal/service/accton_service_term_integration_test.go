//go:build acctonlocal

package service

import (
	"context"
	"database/sql"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"os"
	"testing"
	"time"
)

func TestAcctonIsolatedServiceTerm(t *testing.T) {
	dsn := os.Getenv("ACCTON_ISOLATED_TEST_DSN")
	if dsn == "" {
		t.Skip("explicit isolated DSN required")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`DROP SCHEMA IF EXISTS accton_term_test CASCADE; CREATE SCHEMA accton_term_test; SET search_path=accton_term_test;
 CREATE TABLE accounts(id bigint primary key,credentials jsonb,platform text,deleted_at timestamptz,expires_at timestamptz);
 CREATE TABLE account_groups(account_id bigint,group_id bigint);
 CREATE TABLE user_subscriptions(id bigint primary key,user_id bigint,group_id bigint,starts_at timestamptz,expires_at timestamptz,deleted_at timestamptz,updated_at timestamptz,service_term_initialized_at timestamptz,service_term_source_account_id bigint);
 CREATE TABLE payment_orders(user_id bigint,subscription_group_id bigint,status text);
 INSERT INTO accounts VALUES(11,'{"subscription_created_at":"2026-01-31T12:00:00Z"}','anthropic',NULL,NULL);
 INSERT INTO account_groups VALUES(11,1);
 INSERT INTO user_subscriptions(id,user_id,group_id) VALUES(1,101,1),(2,202,1),(3,303,1);
 INSERT INTO payment_orders VALUES(202,1,'completed');`)
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	svc := &SubscriptionService{entClient: client}
	require.NoError(t, svc.InitializeServiceTerm(context.Background(), 1, 11))
	var start, end time.Time
	require.NoError(t, db.QueryRow(`SELECT starts_at,expires_at FROM user_subscriptions WHERE id=1`).Scan(&start, &end))
	require.Equal(t, "2026-01-31T12:00:00Z", start.UTC().Format(time.RFC3339))
	require.Equal(t, "2026-02-28T12:00:00Z", end.UTC().Format(time.RFC3339))
	require.Error(t, svc.InitializeServiceTerm(context.Background(), 1, 11))
	require.Error(t, svc.InitializeServiceTerm(context.Background(), 2, 11))
	require.Error(t, svc.InitializeServiceTerm(context.Background(), 3, 99))
	var untouched bool
	require.NoError(t, db.QueryRow(`SELECT expires_at IS NULL FROM accounts WHERE id=11`).Scan(&untouched))
	require.True(t, untouched)
	// Real platform renewal extends the platform term; initialization cannot undo it.
	_, err = db.Exec(`UPDATE user_subscriptions SET expires_at='2026-03-31T12:00:00Z' WHERE id=1`)
	require.NoError(t, err)
	require.Error(t, svc.InitializeServiceTerm(context.Background(), 1, 11))
	require.NoError(t, db.QueryRow(`SELECT expires_at FROM user_subscriptions WHERE id=1`).Scan(&end))
	require.Equal(t, "2026-03-31T12:00:00Z", end.UTC().Format(time.RFC3339))
}
