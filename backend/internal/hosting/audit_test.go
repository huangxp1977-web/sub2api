package hosting

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func auditCardRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{
		"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
	})
}

func auditWindowRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{
		"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
	})
}

func auditAttributionRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{
		"usage_log_id", "status", "card_id", "pending_reason", "evidence_ref", "assigned_at",
		"id", "user_id", "created_at", "actual_cost", "usage_at",
	})
}

func TestAuditHostingData_FlagsTermPlanWindowAndAttributionIssues(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()

	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	decStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	thirtyDaysLater := decStart.Add(30 * 24 * time.Hour)
	novStart := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	novEnd := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	assignedAt := time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)

	mock.ExpectQuery(`(?s)FROM\s+hosting\.card\b`).WillReturnRows(
		auditCardRows().
			AddRow(int64(1), int64(10), 1, "default", decStart, nil, "ev:card:1", true, nil).
			AddRow(int64(2), int64(10), 2, nil, decStart, thirtyDaysLater, "ev:card:2", true, nil).
			AddRow(int64(3), int64(20), 1, "   ", novStart, novEnd, "ev:card:3", false, nil),
	)

	mock.ExpectQuery(`(?s)FROM\s+hosting\.card_window\b`).WillReturnRows(
		auditWindowRows().
			// Card 1: 4h instead of 5h; 160h instead of 168h
			AddRow(int64(101), int64(1), "5h", decStart, decStart.Add(4*time.Hour), 30.0, "verified", "ev:w:101").
			AddRow(int64(102), int64(1), "7d", decStart, decStart.Add(160*time.Hour), 200.0, "verified", "ev:w:102").
			// Card 2: overlapping 5h windows + zero capacity + negative unverified 7d capacity
			AddRow(int64(103), int64(2), "5h", decStart, decStart.Add(5*time.Hour), 30.0, "verified", "ev:w:103").
			AddRow(int64(104), int64(2), "5h", decStart.Add(4*time.Hour), decStart.Add(9*time.Hour), 0.0, "verified", "ev:w:104").
			AddRow(int64(105), int64(2), "7d", decStart, decStart.Add(168*time.Hour), -5.0, "unverified", "ev:w:105").
			// Card 3: verified window missing capacity
			AddRow(int64(106), int64(3), "5h", novStart, novStart.Add(5*time.Hour), nil, "verified", "ev:w:106"),
	)

	mock.ExpectQuery(`(?s)FROM\s+hosting\.usage_attribution\b.*LEFT\s+JOIN\s+public\.usage_logs\b`).WillReturnRows(
		auditAttributionRows().
			AddRow(int64(1001), "assigned", int64(2), nil, "ev:a:1001", assignedAt, int64(1001), int64(99), decStart.Add(time.Hour), 1.5, nil).
			AddRow(int64(1002), "assigned", int64(3), nil, "ev:a:1002", assignedAt, int64(1002), int64(20), novEnd, 2.0, nil).
			AddRow(int64(1003), "assigned", int64(3), nil, "ev:a:1003", assignedAt, nil, nil, nil, nil, nil).
			AddRow(int64(1004), "pending", int64(2), "unproven_boundary", "ev:a:1004", nil, int64(1004), int64(10), decStart.Add(2*time.Hour), 0.5, nil).
			AddRow(int64(1005), "assigned", int64(999), nil, "ev:a:1005", assignedAt, int64(1005), int64(20), decStart.Add(time.Hour), 0.2, nil).
			AddRow(int64(1006), "assigned", nil, nil, "ev:a:1006", assignedAt, int64(1006), int64(20), decStart.Add(time.Hour), 0.1, nil).
			AddRow(int64(1007), "assigned", int64(3), nil, "ev:a:1007", assignedAt, int64(1007), int64(20), novStart.Add(-time.Second), 0.3, nil).
			AddRow(int64(1008), "mystery", int64(3), nil, "ev:a:1008", nil, int64(1008), int64(20), novStart.Add(time.Hour), 0.4, nil),
	)

	rt := NewRuntime(db)
	report, err := rt.AuditHostingData(context.Background(), now)
	if err != nil {
		t.Fatalf("AuditHostingData returned error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations not met: %v", err)
	}

	if report.CardCount != 3 || report.WindowCount != 6 || report.AttributionCount != 8 {
		t.Fatalf("unexpected totals: cards=%d windows=%d attrs=%d", report.CardCount, report.WindowCount, report.AttributionCount)
	}
	if report.PendingAttributionCount != 1 {
		t.Fatalf("PendingAttributionCount = %d, want 1", report.PendingAttributionCount)
	}

	// Card term issues: card 1 nil expires_at, card 2 30-day non-calendar expiry
	if len(report.CardTermIssues) != 2 {
		t.Fatalf("CardTermIssues = %+v, want 2", report.CardTermIssues)
	}
	hasTerm := func(cardID int64, reason string) bool {
		for _, it := range report.CardTermIssues {
			if it.CardID == cardID && it.Reason == reason {
				return true
			}
		}
		return false
	}
	if !hasTerm(1, "missing_expires_at") || !hasTerm(2, "non_calendar_month_expiry") {
		t.Fatalf("unexpected CardTermIssues: %+v", report.CardTermIssues)
	}

	// Null/blank plan_code cards: card 2 (nil) and card 3 (whitespace)
	if len(report.NullPlanCodeCards) != 2 {
		t.Fatalf("NullPlanCodeCards = %+v, want 2", report.NullPlanCodeCards)
	}
	if report.NullPlanCodeCards[0].CardID != 2 || report.NullPlanCodeCards[1].CardID != 3 {
		t.Fatalf("unexpected NullPlanCodeCards order/IDs: %+v", report.NullPlanCodeCards)
	}

	// Multiple current cards: user 10 has cards 1 and 2
	if len(report.MultipleCurrentUsers) != 1 || report.MultipleCurrentUsers[0].UserID != 10 || len(report.MultipleCurrentUsers[0].CardIDs) != 2 {
		t.Fatalf("MultipleCurrentUsers = %+v, want user 10 with 2 cards", report.MultipleCurrentUsers)
	}

	// Window issues:
	// 101 invalid_duration, 102 invalid_duration, 104 invalid_capacity,
	// 104 overlap with 103, 105 invalid_capacity, 106 verified_missing_capacity
	hasWin := func(winID int64, reason string) bool {
		for _, it := range report.WindowIssues {
			if it.WindowID == winID && it.Reason == reason {
				return true
			}
		}
		return false
	}
	if len(report.WindowIssues) != 6 {
		t.Fatalf("WindowIssues (%d) = %+v, want 6", len(report.WindowIssues), report.WindowIssues)
	}
	for _, want := range []struct {
		winID  int64
		reason string
	}{
		{101, "invalid_duration"},
		{102, "invalid_duration"},
		{104, "invalid_capacity"},
		{104, "overlap"},
		{105, "invalid_capacity"},
		{106, "verified_missing_capacity"},
	} {
		if !hasWin(want.winID, want.reason) {
			t.Fatalf("missing window issue winID=%d reason=%s in %+v", want.winID, want.reason, report.WindowIssues)
		}
	}

	// Attribution issues: 1001 user_mismatch, 1002 outside term, 1003 missing log,
	// 1005 card not found, 1006 missing card_id, 1007 before effective, 1008 invalid status.
	hasAttr := func(logID int64, reason string) bool {
		for _, it := range report.AttributionIssues {
			if it.UsageLogID == logID && it.Reason == reason {
				return true
			}
		}
		return false
	}
	if len(report.AttributionIssues) != 7 {
		t.Fatalf("AttributionIssues (%d) = %+v, want 7", len(report.AttributionIssues), report.AttributionIssues)
	}
	for _, want := range []struct {
		logID  int64
		reason string
	}{
		{1001, "user_mismatch"},
		{1002, "usage_outside_card_term"},
		{1003, "missing_usage_log"},
		{1005, "card_not_found"},
		{1006, "missing_card_id"},
		{1007, "usage_outside_card_term"},
		{1008, "invalid_status"},
	} {
		if !hasAttr(want.logID, want.reason) {
			t.Fatalf("missing attribution issue logID=%d reason=%s in %+v", want.logID, want.reason, report.AttributionIssues)
		}
	}

	// Total blocking = 2 term + 2 plan + 1 multi-current + 6 window + 7 attribution = 18
	if report.BlockingErrorCount != 18 {
		t.Fatalf("BlockingErrorCount = %d, want 18", report.BlockingErrorCount)
	}
}

func TestAuditHostingData_CleanDatasetProducesZeroBlockingErrorsAndAccurateActualCostSums(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()

	// Card 1: 2026-12-01 00:00+08 -> 2027-01-01 00:00+08
	c1Eff := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)
	c1Exp := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	// Card 2: 2026-01-31 01:00+08 -> 2026-02-28 01:00+08 (PG month-end clamp in Asia/Shanghai)
	c2Eff := time.Date(2026, 1, 30, 17, 0, 0, 0, time.UTC)
	c2Exp := time.Date(2026, 2, 27, 17, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	mock.ExpectQuery(`(?s)FROM\s+hosting\.card\b`).WillReturnRows(
		auditCardRows().
			AddRow(int64(1), int64(10), 1, "default", c1Eff, c1Exp, "ev:card:1", true, nil).
			AddRow(int64(2), int64(20), 1, "claude-max", c2Eff, c2Exp, "ev:card:2", true, nil),
	)

	mock.ExpectQuery(`(?s)FROM\s+hosting\.card_window\b`).WillReturnRows(
		auditWindowRows().
			// Adjacent half-open 5h windows must NOT be flagged as overlap.
			AddRow(int64(11), int64(1), "5h", c1Eff, c1Eff.Add(5*time.Hour), 30.0, "verified", "ev:w:11").
			AddRow(int64(12), int64(1), "5h", c1Eff.Add(5*time.Hour), c1Eff.Add(10*time.Hour), 30.0, "verified", "ev:w:12").
			AddRow(int64(13), int64(1), "7d", c1Eff, c1Eff.Add(168*time.Hour), 200.0, "verified", "ev:w:13").
			AddRow(int64(21), int64(2), "5h", c2Eff, c2Eff.Add(5*time.Hour), 60.0, "verified", "ev:w:21"),
	)

	mock.ExpectQuery(`(?s)FROM\s+hosting\.usage_attribution\b.*LEFT\s+JOIN\s+public\.usage_logs\b`).WillReturnRows(
		auditAttributionRows().
			AddRow(int64(2001), "assigned", int64(1), nil, "ev:a:2001", c1Eff.Add(time.Hour), int64(2001), int64(10), c1Eff.Add(30*time.Minute), 1.25, nil).
			AddRow(int64(2002), "assigned", int64(1), nil, "ev:a:2002", c1Eff.Add(6*time.Hour), int64(2002), int64(10), c1Eff.Add(5*time.Hour), 2.50, nil).
			AddRow(int64(2003), "assigned", int64(2), nil, "ev:a:2003", c2Eff.Add(time.Hour), int64(2003), int64(20), c2Eff.Add(time.Minute), 4.00, nil).
			AddRow(int64(2004), "pending", nil, "awaiting_evidence", "ev:a:2004", nil, int64(2004), int64(10), c1Eff.Add(7*time.Hour), 0.75, nil),
	)

	rt := NewRuntime(db)
	report, err := rt.AuditHostingData(context.Background(), now)
	if err != nil {
		t.Fatalf("AuditHostingData returned error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations not met: %v", err)
	}

	if report.BlockingErrorCount != 0 {
		t.Fatalf("BlockingErrorCount = %d, want 0; report=%+v", report.BlockingErrorCount, report)
	}
	if len(report.CardTermIssues) != 0 || len(report.NullPlanCodeCards) != 0 ||
		len(report.MultipleCurrentUsers) != 0 || len(report.WindowIssues) != 0 || len(report.AttributionIssues) != 0 {
		t.Fatalf("expected zero issues, got %+v", report)
	}
	if report.PendingAttributionCount != 1 {
		t.Fatalf("PendingAttributionCount = %d, want 1", report.PendingAttributionCount)
	}
	if len(report.CardSummaries) != 2 {
		t.Fatalf("CardSummaries = %+v, want 2", report.CardSummaries)
	}

	s1 := report.CardSummaries[0]
	if s1.CardID != 1 || !s1.Active || s1.Window5hCount != 2 || s1.Window7dCount != 1 || s1.AssignedCount != 2 || math.Abs(s1.ActualCostSum-3.75) > 1e-9 {
		t.Fatalf("unexpected card 1 summary: %+v", s1)
	}
	s2 := report.CardSummaries[1]
	if s2.CardID != 2 || s2.Active || s2.Window5hCount != 1 || s2.Window7dCount != 0 || s2.AssignedCount != 1 || math.Abs(s2.ActualCostSum-4.00) > 1e-9 {
		t.Fatalf("unexpected card 2 summary: %+v", s2)
	}
}

func TestAuditHostingData_RejectsNilRuntimeAndPropagatesQueryError(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	if _, err := (*Runtime)(nil).AuditHostingData(context.Background(), now); err == nil {
		t.Fatal("expected error for nil runtime")
	}
	if _, err := NewRuntime((*sql.DB)(nil)).AuditHostingData(context.Background(), now); err == nil {
		t.Fatal("expected error for typed nil *sql.DB querier")
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()

	wantErr := errors.New("boom")
	mock.ExpectQuery(`(?s)FROM\s+hosting\.card\b`).WillReturnError(wantErr)
	if _, err := NewRuntime(db).AuditHostingData(context.Background(), now); !errors.Is(err, wantErr) {
		t.Fatalf("got err=%v, want %v", err, wantErr)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations not met: %v", err)
	}
}

func TestAuditHostingData_ValidLateSettledEvidencePassesAndCountsInSummary(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()

	// Card 1: 2026-12-01 00:00+08 -> 2027-01-01 00:00+08
	c1Eff := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)
	c1Exp := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)

	admittedMicro := c1Exp.Add(-30 * time.Second).Add(123456 * time.Microsecond)
	lateCreated := c1Exp.Add(2 * time.Minute)
	validRef := "hosting_record_v1/3001/1/" + admittedMicro.UTC().Format(time.RFC3339Nano)

	// Also verify exact expiry boundary with whole-second canonical UTC timestamp.
	admittedSec := c1Exp.Add(-time.Minute)
	validBoundaryRef := "hosting_record_v1/3002/1/" + admittedSec.UTC().Format(time.RFC3339Nano)

	mock.ExpectQuery(`(?s)FROM\s+hosting\.card\b`).WillReturnRows(
		auditCardRows().
			AddRow(int64(1), int64(10), 1, "default", c1Eff, c1Exp, "ev:card:1", true, nil),
	)
	mock.ExpectQuery(`(?s)FROM\s+hosting\.card_window\b`).WillReturnRows(
		auditWindowRows().
			AddRow(int64(11), int64(1), "5h", c1Eff, c1Eff.Add(5*time.Hour), 30.0, "verified", "ev:w:11"),
	)
	mock.ExpectQuery(`(?s)FROM\s+hosting\.usage_attribution\b.*LEFT\s+JOIN\s+public\.usage_logs\b`).WillReturnRows(
		auditAttributionRows().
			AddRow(int64(3000), "assigned", int64(1), nil, "ev:a:3000", c1Eff.Add(time.Hour), int64(3000), int64(10), c1Eff.Add(30*time.Minute), 1.25, nil).
			AddRow(int64(3001), "assigned", int64(1), nil, validRef, lateCreated.Add(time.Second), int64(3001), int64(10), lateCreated, 2.50, nil).
			AddRow(int64(3002), "assigned", int64(1), nil, validBoundaryRef, c1Exp.Add(time.Second), int64(3002), int64(10), c1Exp, 3.00, nil),
	)

	report, err := NewRuntime(db).AuditHostingData(context.Background(), now)
	if err != nil {
		t.Fatalf("AuditHostingData returned error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations not met: %v", err)
	}

	if report.BlockingErrorCount != 0 {
		t.Fatalf("BlockingErrorCount = %d, want 0; issues=%+v", report.BlockingErrorCount, report.AttributionIssues)
	}
	if len(report.AttributionIssues) != 0 {
		t.Fatalf("AttributionIssues = %+v, want empty", report.AttributionIssues)
	}
	if report.LateSettledCount != 2 {
		t.Fatalf("LateSettledCount = %d, want 2", report.LateSettledCount)
	}
	if len(report.CardSummaries) != 1 {
		t.Fatalf("CardSummaries = %+v, want 1", report.CardSummaries)
	}
	s := report.CardSummaries[0]
	if s.AssignedCount != 3 || s.LateSettledCount != 2 || math.Abs(s.ActualCostSum-6.75) > 1e-9 {
		t.Fatalf("unexpected card summary: %+v", s)
	}
}

func TestAuditHostingData_InvalidLateSettledEvidenceFlaggedOutsideCardTerm(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()

	c1Eff := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)
	c1Exp := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	lateCreated := c1Exp.Add(5 * time.Minute)
	inTerm := c1Exp.Add(-time.Minute)

	mock.ExpectQuery(`(?s)FROM\s+hosting\.card\b`).WillReturnRows(
		auditCardRows().
			AddRow(int64(1), int64(10), 1, "default", c1Eff, c1Exp, "ev:card:1", true, nil),
	)
	mock.ExpectQuery(`(?s)FROM\s+hosting\.card_window\b`).WillReturnRows(auditWindowRows())
	mock.ExpectQuery(`(?s)FROM\s+hosting\.usage_attribution\b.*LEFT\s+JOIN\s+public\.usage_logs\b`).WillReturnRows(
		auditAttributionRows().
			// Wrong card_id
			AddRow(int64(4001), "assigned", int64(1), nil, "hosting_record_v1/4001/99/"+inTerm.Format(time.RFC3339Nano), lateCreated, int64(4001), int64(10), lateCreated, 1.0, nil).
			// Wrong usage_log_id
			AddRow(int64(4002), "assigned", int64(1), nil, "hosting_record_v1/9999/1/"+inTerm.Format(time.RFC3339Nano), lateCreated, int64(4002), int64(10), lateCreated, 1.0, nil).
			// admitted_at at card expiry (outside [effective_at, expires_at))
			AddRow(int64(4003), "assigned", int64(1), nil, "hosting_record_v1/4003/1/"+c1Exp.Format(time.RFC3339Nano), lateCreated, int64(4003), int64(10), lateCreated, 1.0, nil).
			// admitted_at before card effective_at
			AddRow(int64(4004), "assigned", int64(1), nil, "hosting_record_v1/4004/1/"+c1Eff.Add(-time.Second).Format(time.RFC3339Nano), lateCreated, int64(4004), int64(10), lateCreated, 1.0, nil).
			// Unparseable timestamp / trailing suffix
			AddRow(int64(4005), "assigned", int64(1), nil, "hosting_record_v1/4005/1/2026-02-30T12:00:00Z", lateCreated, int64(4005), int64(10), lateCreated, 1.0, nil).
			// Non-canonical trailing zeros (rejected by repo.go regex)
			AddRow(int64(4006), "assigned", int64(1), nil, "hosting_record_v1/4006/1/2026-12-31T15:59:00.100000Z", lateCreated, int64(4006), int64(10), lateCreated, 1.0, nil).
			// Non-UTC offset
			AddRow(int64(4007), "assigned", int64(1), nil, "hosting_record_v1/4007/1/2026-12-31T15:59:00+00:00", lateCreated, int64(4007), int64(10), lateCreated, 1.0, nil).
			// Sub-microsecond precision (7 fractional digits, rejected by PG regex)
			AddRow(int64(4008), "assigned", int64(1), nil, "hosting_record_v1/4008/1/2026-12-31T15:59:00.1234567Z", lateCreated, int64(4008), int64(10), lateCreated, 1.0, nil).
			// Native usage before card effective_at must never be rescued by hosting_record_v1/
			AddRow(int64(4009), "assigned", int64(1), nil, "hosting_record_v1/4009/1/"+inTerm.Format(time.RFC3339Nano), lateCreated, int64(4009), int64(10), c1Eff.Add(-time.Second), 1.0, nil),
	)

	report, err := NewRuntime(db).AuditHostingData(context.Background(), now)
	if err != nil {
		t.Fatalf("AuditHostingData returned error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations not met: %v", err)
	}

	if report.BlockingErrorCount != 9 || len(report.AttributionIssues) != 9 {
		t.Fatalf("got BlockingErrorCount=%d issues=%+v, want 9", report.BlockingErrorCount, report.AttributionIssues)
	}
	for _, it := range report.AttributionIssues {
		if it.Reason != "usage_outside_card_term" {
			t.Fatalf("unexpected reason for log %d: %s", it.UsageLogID, it.Reason)
		}
	}
	if report.LateSettledCount != 0 {
		t.Fatalf("LateSettledCount = %d, want 0", report.LateSettledCount)
	}
	if s := report.CardSummaries[0]; s.AssignedCount != 0 || s.LateSettledCount != 0 || s.ActualCostSum != 0 {
		t.Fatalf("invalid rows must not enter summary: %+v", s)
	}
}
