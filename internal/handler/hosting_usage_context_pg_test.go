package handler

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestHostingAdmissionSurvivesAsyncUsageContext(t *testing.T) {
	dsn := os.Getenv("HOSTING_TEST_DSN")
	if dsn == "" {
		t.Skip("HOSTING_TEST_DSN is required for the isolated PostgreSQL test")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	effectiveAt := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	fiveHourStart := effectiveAt.Add(24 * time.Hour)
	admittedAt := fiveHourStart.Add(time.Hour + 123*time.Nanosecond)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	var userID, cardID int64
	require.NoError(t, tx.QueryRowContext(ctx, `
		INSERT INTO public.users (email, password_hash) VALUES ($1, 'unused-test-password-hash')
		RETURNING id`, "hosting-async-"+uuid.NewString()+"@example.invalid").Scan(&userID))
	require.NoError(t, tx.QueryRowContext(ctx, `
		INSERT INTO hosting.card (user_id, ordinal, effective_at, expires_at, evidence_ref)
		VALUES ($1, 1, $2, $3, 'test:hosting:async-usage') RETURNING card_id`,
		userID, effectiveAt, hosting.BeijingCalendarMonthExpiry(effectiveAt)).Scan(&cardID))
	_, err = tx.ExecContext(ctx, `
		INSERT INTO hosting.card_window
			(card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref)
		VALUES ($1, '5h', $2, $3, 30, 'verified', 'test:hosting:async-usage'),
		       ($1, '7d', $4, $5, 200, 'verified', 'test:hosting:async-usage')`,
		cardID, fiveHourStart, fiveHourStart.Add(hosting.Period5h), effectiveAt, effectiveAt.Add(hosting.Period7d))
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	// AuthorizeRequest uses its own transaction, so fixtures must be committed first.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := db.ExecContext(cleanupCtx, `DELETE FROM hosting.card_window WHERE card_id=$1`, cardID)
		require.NoError(t, err)
		_, err = db.ExecContext(cleanupCtx, `DELETE FROM hosting.card WHERE card_id=$1`, cardID)
		require.NoError(t, err)
		_, err = db.ExecContext(cleanupCtx, `DELETE FROM public.users WHERE id=$1`, userID)
		require.NoError(t, err)
	}()

	admission, decision, err := hosting.NewRuntime(db).AuthorizeRequest(ctx, userID, cardID, admittedAt)
	require.NoError(t, err)
	require.True(t, decision.Allowed, "%+v", decision)

	type contextKey string
	const parentKey, workerKey contextKey = "parent-only", "worker-only"
	request := context.WithValue(context.Background(), ctxkey.RequestID, " async-request ")
	request = context.WithValue(request, ctxkey.ClientRequestID, " async-client-request ")
	request = context.WithValue(request, parentKey, true)
	admitted, err := hosting.WithRequestAdmission(request, admission)
	require.NoError(t, err)
	parent, cancelParent := context.WithCancel(admitted)
	cancelParent()
	require.ErrorIs(t, parent.Err(), context.Canceled)

	worker, cancelWorker := context.WithTimeout(context.WithValue(context.Background(), workerKey, true), time.Minute)
	defer cancelWorker()
	var got context.Context
	task, _ := wrapUsageRecordTaskContext(parent, func(ctx context.Context) { got = ctx })
	task(worker)
	require.NotNil(t, got)
	require.NoError(t, got.Err())
	require.Equal(t, worker.Done(), got.Done())
	require.Equal(t, true, got.Value(workerKey))
	require.Nil(t, got.Value(parentKey))
	require.Equal(t, "async-request", got.Value(ctxkey.RequestID))
	require.Equal(t, "async-client-request", got.Value(ctxkey.ClientRequestID))
	original, ok := hosting.RequestAdmissionFromContext(got)
	require.True(t, ok)
	require.Equal(t, userID, original.UserID())
	require.Equal(t, cardID, original.CardID())
	require.Equal(t, admittedAt, original.AdmittedAt())

	got = nil
	task, _ = wrapUsageRecordTaskContext(request, func(ctx context.Context) { got = ctx })
	task(worker)
	require.NotNil(t, got)
	require.Equal(t, "async-request", got.Value(ctxkey.RequestID))
	_, ok = hosting.RequestAdmissionFromContext(got)
	require.False(t, ok)
}
