//go:build unit

package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func mockHostingAdmission(t *testing.T, userID, cardID int64, now time.Time) hosting.RequestAdmission {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	eff := now.Add(-time.Hour)
	exp := now.Add(24 * time.Hour)
	plan := "pro"
	win5Start := now.Add(-time.Minute)
	win7Start := now.Add(-time.Minute)
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id FROM public\.users`).WithArgs(userID).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(userID))
	mock.ExpectQuery(`FROM hosting\.card`).WithArgs(userID).WillReturnRows(
		sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}).
			AddRow(cardID, userID, 1, plan, eff, exp, "ev-card", true, int64(501)))
	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(userID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(501), "c@example.com"))
	mock.ExpectQuery(`FROM hosting\.card_window`).WithArgs(cardID, "5h", sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(1), cardID, "5h", win5Start, win5Start.Add(5*time.Hour), 10.0, "verified", "ev-5h"))
	mock.ExpectQuery(`SELECT COALESCE\(SUM`).WithArgs(cardID, userID, win5Start, win5Start.Add(5*time.Hour)).WillReturnRows(
		sqlmock.NewRows([]string{"used", "complete"}).AddRow(0.0, true))
	mock.ExpectQuery(`FROM hosting\.card_window`).WithArgs(cardID, "7d", sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(2), cardID, "7d", win7Start, win7Start.Add(168*time.Hour), 100.0, "verified", "ev-7d"))
	mock.ExpectQuery(`SELECT COALESCE\(SUM`).WithArgs(cardID, userID, win7Start, win7Start.Add(168*time.Hour)).WillReturnRows(
		sqlmock.NewRows([]string{"used", "complete"}).AddRow(0.0, true))
	mock.ExpectCommit()

	adm, decision, err := hosting.NewRuntime(db).SelectRequestAdmission(context.Background(), userID, now)
	require.NoError(t, err)
	require.True(t, decision.Allowed)
	return adm
}

func TestUsageBillingRepository_Apply_HostingAtomicWithoutBalanceOrSub(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	const (
		userID     int64 = 101
		groupID    int64 = 202
		apiKeyID   int64 = 303
		accountID  int64 = 404
		cardID     int64 = 505
		usageLogID int64 = 606
	)
	adm := mockHostingAdmission(t, userID, cardID, now)
	eff := now.Add(-time.Hour)
	exp := now.Add(24 * time.Hour)
	plan := "pro"
	win5Start := now.Add(-time.Minute)
	win7Start := now.Add(-time.Minute)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	// 1. dedup claim
	mock.ExpectQuery(`INSERT INTO usage_billing_dedup`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(1)))
	mock.ExpectQuery(`SELECT request_fingerprint\s+FROM usage_billing_dedup_archive`).
		WillReturnError(sql.ErrNoRows)

	// 2. usage_logs insert inside same tx
	mock.ExpectQuery(`INSERT INTO usage_logs`).
		WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(usageLogID, now))

	// 3. hosting.RecordSettledUsage (pure hosting: subscription_id IS NULL AND billing_type = 2)
	mock.ExpectQuery(`SELECT created_at FROM public\.usage_logs`).
		WithArgs(usageLogID, userID, groupID, 2).
		WillReturnRows(sqlmock.NewRows([]string{"created_at"}).AddRow(now))
	mock.ExpectQuery(`FROM hosting\.card\s+WHERE user_id=\$1 AND card_id=\$2 FOR NO KEY UPDATE`).
		WithArgs(userID, cardID).
		WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}).
			AddRow(cardID, userID, 1, plan, eff, exp, "ev-card", true, int64(501)))
	// readSettledUsageAttribution (first read -> ErrNoRows)
	mock.ExpectQuery(`SELECT status, card_id, pending_reason, assigned_at FROM hosting\.usage_attribution`).
		WithArgs(usageLogID).
		WillReturnError(sql.ErrNoRows)
	// resolveDemandDrivenUsageAt (both 5h and 7d already exist & verified)
	mock.ExpectQuery(`FROM hosting\.card_window`).
		WithArgs(cardID, "5h", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(11), cardID, "5h", win5Start, win5Start.Add(5*time.Hour), 10.0, "verified", "ev-5h"))
	mock.ExpectQuery(`FROM hosting\.card_window`).
		WithArgs(cardID, "7d", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(12), cardID, "7d", win7Start, win7Start.Add(168*time.Hour), 100.0, "verified", "ev-7d"))
	// transaction_timestamp() + AssignAttribution with usage_at + re-read
	mock.ExpectQuery(`SELECT transaction_timestamp\(\)`).
		WillReturnRows(sqlmock.NewRows([]string{"transaction_timestamp"}).AddRow(now))
	mock.ExpectExec(`INSERT INTO hosting\.usage_attribution`).
		WithArgs(usageLogID, cardID, "settled_usage:606:card:505", now, now).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT card_id, status FROM hosting\.usage_attribution WHERE usage_log_id=\$1`).
		WithArgs(usageLogID).
		WillReturnRows(sqlmock.NewRows([]string{"card_id", "status"}).AddRow(cardID, "assigned"))
	mock.ExpectQuery(`SELECT status, card_id, pending_reason, assigned_at FROM hosting\.usage_attribution`).
		WithArgs(usageLogID).
		WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "assigned_at"}).
			AddRow("assigned", cardID, nil, now))
	// read assigned usage_at & evidence
	mock.ExpectQuery(`SELECT t\.usage_at, a\.evidence_ref FROM public\.usage_logs`).
		WithArgs(usageLogID, cardID).
		WillReturnRows(sqlmock.NewRows([]string{"usage_at", "evidence_ref"}).AddRow(now, "settled_usage:606:card:505"))
	// recordDemandDrivenWindow (5h & 7d reuse existing verified windows)
	mock.ExpectQuery(`FROM hosting\.card_window`).
		WithArgs(cardID, "5h", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(11), cardID, "5h", win5Start, win5Start.Add(5*time.Hour), 10.0, "verified", "ev-5h"))
	mock.ExpectQuery(`FROM hosting\.card_window`).
		WithArgs(cardID, "7d", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(12), cardID, "7d", win7Start, win7Start.Add(168*time.Hour), 100.0, "verified", "ev-7d"))

	// Commit succeeds with ZERO UPDATE users / UPDATE user_subscriptions queries.
	mock.ExpectCommit()

	repo := NewUsageBillingRepository(nil, db)
	gid := groupID
	res, err := repo.Apply(context.Background(), &service.UsageBillingCommand{
		RequestID:        "req_atomic_hosting_1",
		APIKeyID:         apiKeyID,
		UserID:           userID,
		AccountID:        accountID,
		AccountType:      service.AccountTypeAPIKey,
		Model:            "claude-sonnet-4-5",
		BillingType:      service.BillingTypeHosting,
		BalanceCost:      99.0, // must still be ignored by repo for BillingTypeHosting
		SubscriptionCost: 99.0, // must still be ignored by repo for BillingTypeHosting
		HostingScope:     hosting.RequestWindowScope{UserID: userID, SubscriptionID: nil, GroupID: groupID},
		HostingAdmission: adm,
		UsageLog: &service.UsageLog{
			UserID:      userID,
			APIKeyID:    apiKeyID,
			AccountID:   accountID,
			GroupID:     &gid,
			RequestID:   "req_atomic_hosting_1",
			Model:       "claude-sonnet-4-5",
			BillingType: service.BillingTypeHosting,
			ActualCost:  0.1234,
			TotalCost:   0.1234,
			CreatedAt:   now,
		},
	})
	require.NoError(t, err)
	require.True(t, res.Applied)
	require.True(t, res.UsageLogPersisted)
	require.Nil(t, res.NewBalance)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageBillingRepository_Apply_HostingRequiresUsageLog(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO usage_billing_dedup`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(1)))
	mock.ExpectQuery(`SELECT request_fingerprint\s+FROM usage_billing_dedup_archive`).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()

	repo := NewUsageBillingRepository(nil, db)
	_, err = repo.Apply(context.Background(), &service.UsageBillingCommand{
		RequestID:   "req_hosting_no_log",
		APIKeyID:    1,
		UserID:      1,
		AccountID:   1,
		BillingType: service.BillingTypeHosting,
	})
	require.ErrorIs(t, err, service.ErrHostingUnavailable)
	require.NoError(t, mock.ExpectationsWereMet())
}
