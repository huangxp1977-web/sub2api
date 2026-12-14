package main

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSubscriptionBackfillPostgres(t *testing.T) {
	dsn := os.Getenv("SUBSCRIPTION_ERROR_TEST_DSN")
	if dsn == "" {
		t.Skip("set SUBSCRIPTION_ERROR_TEST_DSN to a disposable database")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	exec(`CREATE TEMP TABLE ops_error_logs (
		id bigint PRIMARY KEY, created_at timestamptz NOT NULL DEFAULT '2026-12-03T01:00:00Z',
		status_code integer NOT NULL DEFAULT 403, error_phase text NOT NULL DEFAULT 'request',
		error_source text NOT NULL DEFAULT 'client_request', error_type text NOT NULL DEFAULT 'api_error',
		is_business_limited bool DEFAULT true, account_id bigint, upstream_status_code int,
		upstream_error_message text, upstream_error_detail text, upstream_errors jsonb,
		error_body text, error_message text DEFAULT 'No active subscription found for this group')`)
	good := `{"code":"SUBSCRIPTION_NOT_FOUND","message":"No active subscription found for this group"}`
	for i, body := range []string{good, `{"code":"SUBSCRIPTION_INVALID"}`, `broken`, `{"code":"SUBSCRIPTION_INVALID","message":"\u0000"}`, `{"error":{"code":"SUBSCRIPTION_INVALID"}}`, `{}`, good, good, good, good, good, good, good, good, good, good} {
		exec(`INSERT INTO ops_error_logs(id,error_body) VALUES($1,$2)`, i+1, body)
	}
	exec(`UPDATE ops_error_logs SET status_code=429 WHERE id=7`)
	exec(`UPDATE ops_error_logs SET account_id=2 WHERE id=8`)
	exec(`UPDATE ops_error_logs SET upstream_status_code=403 WHERE id=9`)
	exec(`UPDATE ops_error_logs SET upstream_error_message='upstream' WHERE id=10`)
	exec(`UPDATE ops_error_logs SET upstream_error_detail='upstream' WHERE id=11`)
	exec(`UPDATE ops_error_logs SET upstream_errors='[{}]' WHERE id=12`)
	exec(`UPDATE ops_error_logs SET error_phase='auth' WHERE id=13`)
	exec(`UPDATE ops_error_logs SET error_source='upstream_http' WHERE id=14`)
	exec(`UPDATE ops_error_logs SET created_at='2026-12-04T00:00:00Z' WHERE id=15`)
	exec(`UPDATE ops_error_logs SET is_business_limited=false WHERE id=16`)
	opt, err := parseArgs([]string{"--from=" + lower, "--before=" + upper})
	require.NoError(t, err)
	snapshot := func(includeType bool) string {
		t.Helper()
		var result string
		if includeType {
			require.NoError(t, db.QueryRow(`SELECT jsonb_agg(to_jsonb(e) ORDER BY id)::text FROM ops_error_logs e`).Scan(&result))
		} else {
			require.NoError(t, db.QueryRow(`SELECT jsonb_agg(to_jsonb(e)-'error_type' ORDER BY id)::text FROM ops_error_logs e`).Scan(&result))
		}
		return result
	}
	initial, rest := snapshot(true), snapshot(false)
	m, n, err := runBackfill(ctx, db, opt, Manifest{})
	require.NoError(t, err)
	require.Zero(t, n)
	require.Equal(t, []Candidate{{1, "SUBSCRIPTION_NOT_FOUND", "api_error"}, {2, "SUBSCRIPTION_INVALID", "api_error"}}, m.Rows)
	require.Equal(t, initial, snapshot(true))
	opt.Mode = modeApply
	exec(`UPDATE ops_error_logs SET error_body='{}' WHERE id=2`)
	drift := snapshot(true)
	_, _, err = runBackfill(ctx, db, opt, m)
	require.Error(t, err)
	require.Equal(t, drift, snapshot(true))
	exec(`UPDATE ops_error_logs SET error_body='{"code":"SUBSCRIPTION_INVALID"}' WHERE id=2`)
	_, n, err = runBackfill(ctx, db, opt, m)
	require.NoError(t, err)
	require.Equal(t, int64(2), n)
	require.Equal(t, rest, snapshot(false))
	var ids string
	require.NoError(t, db.QueryRow(`SELECT string_agg(id::text, ',' ORDER BY id) FROM ops_error_logs WHERE error_type IN ('billing_error','subscription_error')`).Scan(&ids))
	require.Equal(t, "1,2", ids)
	_, n, err = runBackfill(ctx, db, opt, m)
	require.NoError(t, err)
	require.Zero(t, n)
	opt.Mode = modeRollback
	_, n, err = runBackfill(ctx, db, opt, m)
	require.NoError(t, err)
	require.Equal(t, int64(2), n)
	require.Equal(t, initial, snapshot(true))
	exec(`INSERT INTO ops_error_logs(id,error_body) SELECT i,$1 FROM generate_series(100,597) i`, good)
	opt.Mode = modePreview
	full, _, err := runBackfill(ctx, db, opt, Manifest{})
	require.NoError(t, err)
	require.Len(t, full.Rows, 500)
	exec(`INSERT INTO ops_error_logs(id,error_body) VALUES(598,$1)`, good)
	_, _, err = runBackfill(ctx, db, opt, Manifest{})
	require.ErrorContains(t, err, "500")
}
