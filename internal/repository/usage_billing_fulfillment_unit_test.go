//go:build unit

package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestUsageBillingFulfillmentFailureRollsBackFinancialAndUsage(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_DB328_SCOPES", "1:2:3")
	t.Setenv("FULFILLMENT_BINARY_SHA256", strings.Repeat("a", 64))
	t.Setenv("FULFILLMENT_CONTRACT_SHA256", strings.Repeat("b", 64))
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Resolve command intent in memory. The transaction locks runtime, entitlement,
	// shared state, then the original subscription before any financial write.
	m.ExpectBegin()
	m.ExpectExec(`SELECT pg_advisory_xact_lock_shared`).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT input_hash").WithArgs("runtime:db328-r1:"+strings.Repeat("a", 64), strings.Repeat("a", 64), strings.Repeat("b", 64)).WillReturnRows(sqlmock.NewRows([]string{"valid"}).AddRow(true))
	m.ExpectExec(`SELECT pg_advisory_xact_lock\(`).WithArgs(int64(1), int64(2)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT user_id FROM fulfillment_v1.entitlements").WithArgs(int64(1), int64(2), int64(3)).WillReturnRows(sqlmock.NewRows([]string{"user_id"}).AddRow(1))
	m.ExpectQuery("SELECT user_id FROM fulfillment_v1.shared_state").WithArgs(int64(1), int64(2)).WillReturnRows(sqlmock.NewRows([]string{"user_id"}))
	m.ExpectQuery("SELECT group_id FROM public.user_subscriptions").WithArgs(int64(2), int64(1)).WillReturnRows(sqlmock.NewRows([]string{"group_id"}).AddRow(3))
	m.ExpectQuery("INSERT INTO usage_billing_dedup").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	m.ExpectQuery("SELECT request_fingerprint.*FROM usage_billing_dedup_archive").WillReturnError(sql.ErrNoRows)
	m.ExpectExec("UPDATE user_subscriptions us").WithArgs(1.25, int64(2)).WillReturnResult(sqlmock.NewResult(0, 1))
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	m.ExpectQuery("INSERT INTO usage_logs").WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(99, now))
	injected := errors.New("canonical write unavailable")
	m.ExpectQuery("SELECT user_id,group_id,subscription_id").WithArgs(int64(99)).WillReturnError(injected)
	m.ExpectRollback()
	sub, group := int64(2), int64(3)
	cmd := &service.UsageBillingCommand{RequestID: "atomic", UserID: 1, APIKeyID: 10, AccountID: 20, SubscriptionID: &sub, SubscriptionCost: 1.25, UsageLog: &service.UsageLog{RequestID: "atomic", UserID: 1, APIKeyID: 10, AccountID: 20, GroupID: &group, SubscriptionID: &sub, ActualCost: 1.25, TotalCost: 2, CreatedAt: now}}
	_, err = (&usageBillingRepository{db: db}).Apply(context.Background(), cmd)
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if cmd.UsageLog.ID != 0 {
		t.Fatal("uncommitted source ID leaked")
	}
}
