package hosting

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func int64Ptr(v int64) *int64 { return &v }

func TestPublishPolicy_TrimsPlanCode(t *testing.T) {
	t.Run("trims surrounding whitespace", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		pub := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)

		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs(settingsKey).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT transaction_timestamp\(\)`).
			WillReturnRows(sqlmock.NewRows([]string{"transaction_timestamp"}).AddRow(pub))
		mock.ExpectExec(`INSERT INTO public\.settings`).
			WithArgs(settingsKey, sqlmock.AnyArg(), pub).
			WillReturnResult(sqlmock.NewResult(1, 1))

		got, err := NewRuntime(db).PublishPolicy(context.Background(), PolicyVersion{
			PlanCode:      "  pro  ",
			Capacity5hUSD: 40,
			Capacity7dUSD: 250,
			EffectiveAt:   eff,
			PublishedBy:   "admin",
			EvidenceRef:   "policy:pro:v1",
		})
		if err != nil {
			t.Fatalf("PublishPolicy returned error: %v", err)
		}
		if got.PlanCode != "pro" {
			t.Fatalf("PlanCode = %q, want %q", got.PlanCode, "pro")
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})

	t.Run("whitespace-only normalizes to default", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		pub := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)

		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs(settingsKey).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT transaction_timestamp\(\)`).
			WillReturnRows(sqlmock.NewRows([]string{"transaction_timestamp"}).AddRow(pub))
		mock.ExpectExec(`INSERT INTO public\.settings`).
			WillReturnResult(sqlmock.NewResult(1, 1))

		got, err := NewRuntime(db).PublishPolicy(context.Background(), PolicyVersion{
			PlanCode:      "   ",
			Capacity5hUSD: 30,
			Capacity7dUSD: 200,
			EffectiveAt:   eff,
			PublishedBy:   "admin",
			EvidenceRef:   "policy:default:v1",
		})
		if err != nil {
			t.Fatalf("PublishPolicy returned error: %v", err)
		}
		if got.PlanCode != "default" {
			t.Fatalf("PlanCode = %q, want %q", got.PlanCode, "default")
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})
}

func TestCheckCardAdmission_DemandDrivenVirtualWindowWhenIdle(t *testing.T) {
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	policyJSON := func(versions ...PolicyVersion) string {
		raw, err := json.Marshal(versions)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		return string(raw)
	}
	defaultPolicy := PolicyVersion{
		PolicyID:      1,
		PlanCode:      "default",
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff.Add(-time.Hour),
		PublishedAt:   eff.Add(-time.Hour),
		PublishedBy:   "admin",
		EvidenceRef:   "policy:default:v1",
	}

	cardRows := func(plan any) *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(100), int64(10), 1, plan, eff, exp, "ev:card:100", true, int64(500))
	}
	emptyWindowRows := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}

	t.Run("idle card with default policy allows with full virtual balances without DB writes", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE card_id=\$1`).
			WithArgs(int64(100)).
			WillReturnRows(cardRows(nil))

		for _, kind := range []WindowKind{Window5h, Window7d} {
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
				WithArgs(int64(100), string(kind), now).
				WillReturnRows(emptyWindowRows())
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
				WithArgs(int64(100), string(kind), now.Truncate(time.Microsecond)).
				WillReturnRows(emptyWindowRows())
			mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
				WithArgs(int64(100), int64(10), eff, exp).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
				WithArgs(int64(100), int64(10), eff, exp, string(kind)).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
				WithArgs(settingsKey).
				WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(policyJSON(defaultPolicy)))
		}

		adm, err := NewRuntime(db).CheckAdmission(context.Background(), 100, now)
		if err != nil {
			t.Fatalf("CheckAdmission returned error: %v", err)
		}
		if !adm.Allowed || len(adm.Blocked) != 0 || len(adm.PendingReasons) != 0 {
			t.Fatalf("unexpected admission: %+v", adm)
		}
		if adm.FiveHour == nil || adm.FiveHour.Pending || adm.FiveHour.Coverage != CoverageVerified ||
			adm.FiveHour.CapacityUSD == nil || *adm.FiveHour.CapacityUSD != 30 ||
			adm.FiveHour.UsedUSD != 0 || adm.FiveHour.RemainingUSD != 30 {
			t.Fatalf("unexpected 5h virtual window: %+v", adm.FiveHour)
		}
		if adm.SevenDay == nil || adm.SevenDay.Pending || adm.SevenDay.Coverage != CoverageVerified ||
			adm.SevenDay.CapacityUSD == nil || *adm.SevenDay.CapacityUSD != 200 ||
			adm.SevenDay.UsedUSD != 0 || adm.SevenDay.RemainingUSD != 200 {
			t.Fatalf("unexpected 7d virtual window: %+v", adm.SevenDay)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})

	t.Run("missing policy fails closed with policy_missing", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE card_id=\$1`).
			WithArgs(int64(100)).
			WillReturnRows(cardRows("pro"))

		for _, kind := range []WindowKind{Window5h, Window7d} {
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
				WithArgs(int64(100), string(kind), now).
				WillReturnRows(emptyWindowRows())
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
				WithArgs(int64(100), string(kind), now.Truncate(time.Microsecond)).
				WillReturnRows(emptyWindowRows())
			mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
				WithArgs(int64(100), int64(10), eff, exp).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
				WithArgs(int64(100), int64(10), eff, exp, string(kind)).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
				WithArgs(settingsKey).
				WillReturnError(sql.ErrNoRows)
		}

		adm, err := NewRuntime(db).CheckAdmission(context.Background(), 100, now)
		if err != nil {
			t.Fatalf("CheckAdmission returned error: %v", err)
		}
		if adm.Allowed || adm.FiveHour != nil || adm.SevenDay != nil {
			t.Fatalf("expected fail-closed admission, got %+v", adm)
		}
		joined := strings.Join(adm.PendingReasons, ",")
		if !strings.Contains(joined, "5h:policy_missing") || !strings.Contains(joined, "7d:policy_missing") {
			t.Fatalf("PendingReasons = %v, want 5h:policy_missing and 7d:policy_missing", adm.PendingReasons)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})

	t.Run("pending or unassigned hosting log fails closed", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE card_id=\$1`).
			WithArgs(int64(100)).
			WillReturnRows(cardRows("default"))

		for _, kind := range []WindowKind{Window5h, Window7d} {
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
				WithArgs(int64(100), string(kind), now).
				WillReturnRows(emptyWindowRows())
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
				WithArgs(int64(100), string(kind), now.Truncate(time.Microsecond)).
				WillReturnRows(emptyWindowRows())
			mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*FROM \(.*public\.usage_logs u`).
				WithArgs(int64(100), int64(10), eff, exp).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		}

		adm, err := NewRuntime(db).CheckAdmission(context.Background(), 100, now)
		if err != nil {
			t.Fatalf("CheckAdmission returned error: %v", err)
		}
		if adm.Allowed || adm.FiveHour != nil || adm.SevenDay != nil {
			t.Fatalf("expected fail-closed admission when gap exists, got %+v", adm)
		}
		joined := strings.Join(adm.PendingReasons, ",")
		if !strings.Contains(joined, "5h:window_missing") || !strings.Contains(joined, "7d:window_missing") {
			t.Fatalf("PendingReasons = %v, want 5h:window_missing and 7d:window_missing", adm.PendingReasons)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})

	t.Run("closed previous window does not block new idle cycle virtual window", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		prevEnd := now.Add(-time.Hour)
		prevStart := prevEnd.Add(-Period5h)
		prev5h := sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(int64(11), int64(100), "5h", prevStart, prevEnd, 30.0, "verified", "ev:w:11")
		prev7d := sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(int64(12), int64(100), "7d", prevEnd.Add(-Period7d), prevEnd, 200.0, "verified", "ev:w:12")

		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE card_id=\$1`).
			WithArgs(int64(100)).
			WillReturnRows(cardRows("default"))

		for _, tc := range []struct {
			kind WindowKind
			prev *sqlmock.Rows
		}{
			{Window5h, prev5h},
			{Window7d, prev7d},
		} {
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
				WithArgs(int64(100), string(tc.kind), now).
				WillReturnRows(emptyWindowRows())
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
				WithArgs(int64(100), string(tc.kind), now.Truncate(time.Microsecond)).
				WillReturnRows(tc.prev)
			// First checks unassigned/pending across card term.
			mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
				WithArgs(int64(100), int64(10), eff, exp).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			// Then checks any assigned row on this card uncovered by a verified window of kind.
			mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
				WithArgs(int64(100), int64(10), eff, exp, string(tc.kind)).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
				WithArgs(settingsKey).
				WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(policyJSON(defaultPolicy)))
		}

		adm, err := NewRuntime(db).CheckAdmission(context.Background(), 100, now)
		if err != nil {
			t.Fatalf("CheckAdmission returned error: %v", err)
		}
		if !adm.Allowed || adm.FiveHour == nil || adm.SevenDay == nil ||
			adm.FiveHour.RemainingUSD != 30 || adm.SevenDay.RemainingUSD != 200 {
			t.Fatalf("unexpected admission: %+v", adm)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})
}

func TestWindowUsageRows_IgnoresNonHostingLogsOfMultiGroupUser(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		sqlText := windowUsageRows("actual_cost", scoped, false)
		if !strings.Contains(sqlText, "u.billing_type = 2") ||
			!strings.Contains(sqlText, "a.usage_log_id IS NOT NULL") ||
			!strings.Contains(sqlText, "EXISTS (SELECT 1 FROM hosting.usage_attribution ua WHERE ua.usage_log_id = u.id)") {
			t.Fatalf("scoped=%v: windowUsageRows missing hosting scope filter:\n%s", scoped, sqlText)
		}
		if strings.Contains(sqlText, "u.subscription_id>0") {
			t.Fatalf("scoped=%v: windowUsageRows must not require u.subscription_id>0:\n%s", scoped, sqlText)
		}
		if !strings.Contains(sqlText, "a.usage_at") {
			t.Fatalf("scoped=%v: windowUsageRows must read a.usage_at:\n%s", scoped, sqlText)
		}
		if scoped && !strings.Contains(sqlText, "$5::bigint IS NULL") {
			t.Fatalf("scoped=true: windowUsageRows must support nullable subscription_id $5:\n%s", sqlText)
		}
	}
}

func TestRecordSettledUsage_PureHostingNullSubscriptionIDAndCrossExpiryUsageAt(t *testing.T) {
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	admittedAt := exp.Add(-30 * time.Second)
	nativeAt := exp.Add(15 * time.Second)
	assignedAt := exp.Add(16 * time.Second)
	policyJSON, err := json.Marshal([]PolicyVersion{{
		PolicyID:      1,
		PlanCode:      "default",
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff.Add(-time.Hour),
		PublishedAt:   eff.Add(-time.Hour),
		PublishedBy:   "admin",
		EvidenceRef:   "policy:default:v1",
	}})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	t.Run("rejects non-nil non-positive subscription_id", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		tx, err := db.Begin()
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		scope := RequestWindowScope{UserID: 10, GroupID: 20, SubscriptionID: int64Ptr(0)}
		if _, err := RecordSettledUsage(context.Background(), tx, scope, 500, RequestAdmission{}); !errors.Is(err, ErrInvalidEvent) {
			t.Fatalf("got err=%v, want ErrInvalidEvent", err)
		}
	})

	t.Run("cross-expiry settlement writes usage_at and creates verified demand-driven windows", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		scope := RequestWindowScope{UserID: 10, GroupID: 20, SubscriptionID: nil}
		frozen := RequestAdmission{userID: 10, cardID: 100, admittedAt: admittedAt}

		mock.ExpectBegin()
		mock.ExpectQuery(`(?s)SELECT created_at FROM public\.usage_logs.*subscription_id IS NULL AND billing_type=\$4`).
			WithArgs(int64(5001), int64(10), int64(20), int64(2)).
			WillReturnRows(sqlmock.NewRows([]string{"created_at"}).AddRow(nativeAt))
		mock.ExpectQuery(`SELECT .* FROM hosting\.card\s+WHERE user_id=\$1 AND card_id=\$2 FOR NO KEY UPDATE`).
			WithArgs(int64(10), int64(100)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).AddRow(int64(100), int64(10), 1, nil, eff, exp, "ev:card:100", true, int64(500)))
		// First read: no existing attribution.
		mock.ExpectQuery(`SELECT status, card_id, pending_reason, assigned_at FROM hosting\.usage_attribution`).
			WithArgs(int64(5001)).
			WillReturnError(sql.ErrNoRows)
		emptyWin := func() *sqlmock.Rows {
			return sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			})
		}
		// resolveDemandDrivenUsageAt checks both 5h and 7d before inserting assigned.
		for _, tc := range []struct {
			kind   WindowKind
			period time.Duration
		}{
			{Window5h, Period5h},
			{Window7d, Period7d},
		} {
			end := admittedAt.Add(tc.period)
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
				WithArgs(int64(100), string(tc.kind), admittedAt).
				WillReturnRows(emptyWin())
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<\$3 AND ends_at>\$4`).
				WithArgs(int64(100), string(tc.kind), end, admittedAt).
				WillReturnRows(emptyWin())
		}
		mock.ExpectQuery(`SELECT transaction_timestamp\(\)`).
			WillReturnRows(sqlmock.NewRows([]string{"transaction_timestamp"}).AddRow(assignedAt))
		mock.ExpectExec(`(?s)INSERT INTO hosting\.usage_attribution\s+\(usage_log_id, card_id, status, pending_reason, evidence_ref, assigned_at, usage_at\)`).
			WithArgs(int64(5001), int64(100), "settled_usage:5001:card:100", assignedAt, admittedAt).
			WillReturnResult(sqlmock.NewResult(1, 1))
		// Re-read inserted attribution inside AssignAttribution.
		mock.ExpectQuery(`SELECT card_id, status FROM hosting\.usage_attribution WHERE usage_log_id=\$1`).
			WithArgs(int64(5001)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "status"}).AddRow(int64(100), "assigned"))
		// Re-read canonical attribution for result.
		mock.ExpectQuery(`SELECT status, card_id, pending_reason, assigned_at FROM hosting\.usage_attribution`).
			WithArgs(int64(5001)).
			WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "assigned_at"}).
				AddRow("assigned", int64(100), nil, assignedAt))
		// Re-read usage_at and evidence for pure hosting row.
		mock.ExpectQuery(`(?s)SELECT t\.usage_at, a\.evidence_ref FROM public\.usage_logs u`).
			WithArgs(int64(5001), int64(100)).
			WillReturnRows(sqlmock.NewRows([]string{"usage_at", "evidence_ref"}).
				AddRow(admittedAt, "settled_usage:5001:card:100"))

		for _, tc := range []struct {
			kind   WindowKind
			period time.Duration
			capUSD float64
			winID  int64
		}{
			{Window5h, Period5h, 30, 701},
			{Window7d, Period7d, 200, 702},
		} {
			end := admittedAt.Add(tc.period)
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
				WithArgs(int64(100), string(tc.kind), admittedAt).
				WillReturnRows(emptyWin())
			mock.ExpectQuery(`(?s)SELECT EXISTS \(SELECT 1 FROM hosting\.card_window`).
				WithArgs(int64(100), string(tc.kind), end, admittedAt).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
				WithArgs(settingsKey).
				WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyJSON)))
			mock.ExpectQuery(`(?s)SELECT NOT EXISTS \(.*FROM \(.*public\.usage_logs u`).
				WithArgs(int64(100), int64(10), admittedAt, exp).
				WillReturnRows(sqlmock.NewRows([]string{"complete"}).AddRow(true))
			mock.ExpectQuery(`(?s)INSERT INTO hosting\.card_window.*'verified'`).
				WithArgs(int64(100), string(tc.kind), admittedAt, end, tc.capUSD, "settled_usage:5001:card:100").
				WillReturnRows(sqlmock.NewRows([]string{"window_id"}).AddRow(tc.winID))
		}
		mock.ExpectCommit()

		tx, err := db.Begin()
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		res, err := RecordSettledUsage(context.Background(), tx, scope, 5001, frozen)
		if err != nil {
			t.Fatalf("RecordSettledUsage returned error: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		if res.Status != AttrAssigned || res.CardID != 100 || res.PendingReason != "" {
			t.Fatalf("unexpected attribution result: %+v", res)
		}
		if res.FiveHour.WindowID != 701 || res.FiveHour.PendingReason != "" {
			t.Fatalf("unexpected 5h window result: %+v", res.FiveHour)
		}
		if res.SevenDay.WindowID != 702 || res.SevenDay.PendingReason != "" {
			t.Fatalf("unexpected 7d window result: %+v", res.SevenDay)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})
}

func TestAuditHostingData_UsageAtCrossExpiryAndOutOfTerm(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	c1Eff := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)
	c1Exp := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	admittedInTerm := c1Exp.Add(-10 * time.Second)
	lateCreated := c1Exp.Add(20 * time.Second)

	mock.ExpectQuery(`(?s)FROM\s+hosting\.card\b`).WillReturnRows(
		auditCardRows().
			AddRow(int64(1), int64(10), 1, "default", c1Eff, c1Exp, "ev:card:1", true, nil),
	)
	mock.ExpectQuery(`(?s)FROM\s+hosting\.card_window\b`).WillReturnRows(auditWindowRows())
	mock.ExpectQuery(`(?s)FROM\s+hosting\.usage_attribution\b.*LEFT\s+JOIN\s+public\.usage_logs\b`).WillReturnRows(
		auditAttributionRows().
			// Valid Phase 2 cross-expiry settlement proven by usage_at column (non-hosting_record_v1 evidence_ref).
			AddRow(int64(6001), "assigned", int64(1), nil, "settled_usage:6001:card:1", lateCreated.Add(time.Second), int64(6001), int64(10), lateCreated, 1.5, admittedInTerm).
			// Invalid non-NULL usage_at outside card term must be flagged even if created_at is in-term.
			AddRow(int64(6002), "assigned", int64(1), nil, "settled_usage:6002:card:1", c1Eff.Add(time.Hour), int64(6002), int64(10), c1Eff.Add(time.Minute), 2.0, c1Exp),
	)

	report, err := NewRuntime(db).AuditHostingData(context.Background(), now)
	if err != nil {
		t.Fatalf("AuditHostingData returned error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
	if report.LateSettledCount != 1 {
		t.Fatalf("LateSettledCount = %d, want 1", report.LateSettledCount)
	}
	if len(report.AttributionIssues) != 1 || report.AttributionIssues[0].UsageLogID != 6002 || report.AttributionIssues[0].Reason != "usage_outside_card_term" {
		t.Fatalf("AttributionIssues = %+v, want single usage_outside_card_term for 6002", report.AttributionIssues)
	}
	if s := report.CardSummaries[0]; s.AssignedCount != 1 || s.LateSettledCount != 1 || s.ActualCostSum != 1.5 {
		t.Fatalf("unexpected summary: %+v", s)
	}
}

func TestRecordSettledUsage_OutOfOrderIdleWindowAlignsToWinner(t *testing.T) {
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	admittedA := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	admittedB := time.Date(2026, 12, 10, 10, 0, 1, 0, time.UTC)
	assignedAt := time.Date(2026, 12, 10, 10, 0, 2, 0, time.UTC)

	winRow := func(id int64, kind WindowKind, capUSD float64) *sqlmock.Rows {
		p, _ := Period(kind)
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(id, int64(100), string(kind), admittedB, admittedB.Add(p), capUSD, "verified", "settled_usage:6002:card:100")
	}
	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	scope := RequestWindowScope{UserID: 10, GroupID: 20, SubscriptionID: nil}
	frozenA := RequestAdmission{userID: 10, cardID: 100, admittedAt: admittedA}

	mock.ExpectBegin()
	mock.ExpectQuery(`(?s)SELECT created_at FROM public\.usage_logs.*subscription_id IS NULL AND billing_type=\$4`).
		WithArgs(int64(6001), int64(10), int64(20), int64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"created_at"}).AddRow(assignedAt))
	mock.ExpectQuery(`SELECT .* FROM hosting\.card\s+WHERE user_id=\$1 AND card_id=\$2 FOR NO KEY UPDATE`).
		WithArgs(int64(10), int64(100)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(100), int64(10), 1, "default", eff, exp, "ev:card:100", true, int64(500)))
	mock.ExpectQuery(`SELECT status, card_id, pending_reason, assigned_at FROM hosting\.usage_attribution`).
		WithArgs(int64(6001)).
		WillReturnError(sql.ErrNoRows)

	// resolveDemandDrivenUsageAt: 5h misses at 10:00:00, overlaps B's verified [10:00:01, 15:00:01), aligns to 10:00:01, restarts and matches both 5h and 7d.
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(100), "5h", admittedA).
		WillReturnRows(emptyWin())
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<\$3 AND ends_at>\$4`).
		WithArgs(int64(100), "5h", admittedA.Add(Period5h), admittedA).
		WillReturnRows(winRow(801, Window5h, 30))
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(100), "5h", admittedB).
		WillReturnRows(winRow(801, Window5h, 30))
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(100), "7d", admittedB).
		WillReturnRows(winRow(802, Window7d, 200))

	// Writes assigned with aligned usage_at = 10:00:01 (B's window start).
	mock.ExpectQuery(`SELECT transaction_timestamp\(\)`).
		WillReturnRows(sqlmock.NewRows([]string{"transaction_timestamp"}).AddRow(assignedAt))
	mock.ExpectExec(`(?s)INSERT INTO hosting\.usage_attribution\s+\(usage_log_id, card_id, status, pending_reason, evidence_ref, assigned_at, usage_at\)`).
		WithArgs(int64(6001), int64(100), "settled_usage:6001:card:100", assignedAt, admittedB).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`SELECT card_id, status FROM hosting\.usage_attribution WHERE usage_log_id=\$1`).
		WithArgs(int64(6001)).
		WillReturnRows(sqlmock.NewRows([]string{"card_id", "status"}).AddRow(int64(100), "assigned"))
	mock.ExpectQuery(`SELECT status, card_id, pending_reason, assigned_at FROM hosting\.usage_attribution`).
		WithArgs(int64(6001)).
		WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "assigned_at"}).
			AddRow("assigned", int64(100), nil, assignedAt))
	mock.ExpectQuery(`(?s)SELECT t\.usage_at, a\.evidence_ref FROM public\.usage_logs u`).
		WithArgs(int64(6001), int64(100)).
		WillReturnRows(sqlmock.NewRows([]string{"usage_at", "evidence_ref"}).
			AddRow(admittedB, "settled_usage:6001:card:100"))
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(100), "5h", admittedB).
		WillReturnRows(winRow(801, Window5h, 30))
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(100), "7d", admittedB).
		WillReturnRows(winRow(802, Window7d, 200))
	mock.ExpectCommit()

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	res, err := RecordSettledUsage(context.Background(), tx, scope, 6001, frozenA)
	if err != nil {
		t.Fatalf("RecordSettledUsage: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if res.Status != AttrAssigned || res.CardID != 100 || res.FiveHour.WindowID != 801 || res.SevenDay.WindowID != 802 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}

func TestRecordSettledUsage_UnresolvableOverlapWritesPendingNotAssigned(t *testing.T) {
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	admittedA := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	admittedB := time.Date(2026, 12, 10, 10, 0, 1, 0, time.UTC)
	assignedAt := time.Date(2026, 12, 10, 10, 0, 2, 0, time.UTC)

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	scope := RequestWindowScope{UserID: 10, GroupID: 20, SubscriptionID: nil}
	frozenA := RequestAdmission{userID: 10, cardID: 100, admittedAt: admittedA}

	mock.ExpectBegin()
	mock.ExpectQuery(`(?s)SELECT created_at FROM public\.usage_logs.*subscription_id IS NULL AND billing_type=\$4`).
		WithArgs(int64(6011), int64(10), int64(20), int64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"created_at"}).AddRow(assignedAt))
	mock.ExpectQuery(`SELECT .* FROM hosting\.card\s+WHERE user_id=\$1 AND card_id=\$2 FOR NO KEY UPDATE`).
		WithArgs(int64(10), int64(100)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(100), int64(10), 1, "default", eff, exp, "ev:card:100", true, int64(500)))
	mock.ExpectQuery(`SELECT status, card_id, pending_reason, assigned_at FROM hosting\.usage_attribution`).
		WithArgs(int64(6011)).
		WillReturnError(sql.ErrNoRows)

	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(100), "5h", admittedA).
		WillReturnRows(sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}))
	// Overlapping window is unverified -> cannot align, must fail closed as pending.
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<\$3 AND ends_at>\$4`).
		WithArgs(int64(100), "5h", admittedA.Add(Period5h), admittedA).
		WillReturnRows(sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(int64(811), int64(100), "5h", admittedB, admittedB.Add(Period5h), 30.0, "unverified", "ev:u"))

	mock.ExpectExec(`(?s)INSERT INTO hosting\.usage_attribution\s+\(usage_log_id, card_id, status, pending_reason, evidence_ref, assigned_at\)\s+VALUES \(\$1,NULL,'pending',\$2,\$3,NULL\)`).
		WithArgs(int64(6011), "window_overlap", "settled_usage:6011:card:100").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`SELECT status, card_id, pending_reason, assigned_at FROM hosting\.usage_attribution`).
		WithArgs(int64(6011)).
		WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "assigned_at"}).
			AddRow("pending", nil, "window_overlap", nil))
	mock.ExpectCommit()

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	res, err := RecordSettledUsage(context.Background(), tx, scope, 6011, frozenA)
	if err != nil {
		t.Fatalf("RecordSettledUsage: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if res.Status != AttrPending || res.CardID != 0 || res.PendingReason != "window_overlap" {
		t.Fatalf("expected pending window_overlap without assignment, got %+v", res)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}

func TestCheckCardAdmission_DetectsUncoveredAssignedRowEvenAfterWindowClosed(t *testing.T) {
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)
	prevStart := time.Date(2026, 12, 10, 10, 0, 1, 0, time.UTC)
	prevEnd := prevStart.Add(Period5h)

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE card_id=\$1`).
		WithArgs(int64(100)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(100), int64(10), 1, "default", eff, exp, "ev:card:100", true, int64(500)))

	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}
	prev5h := sqlmock.NewRows([]string{
		"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
	}).AddRow(int64(11), int64(100), "5h", prevStart, prevEnd, 30.0, "verified", "ev:w:11")
	prev7d := sqlmock.NewRows([]string{
		"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
	}).AddRow(int64(12), int64(100), "7d", prevStart.Add(-Period7d), prevStart, 200.0, "verified", "ev:w:12")

	for _, tc := range []struct {
		kind WindowKind
		prev *sqlmock.Rows
	}{
		{Window5h, prev5h},
		{Window7d, prev7d},
	} {
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(100), string(tc.kind), now).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
			WithArgs(int64(100), string(tc.kind), now.Truncate(time.Microsecond)).
			WillReturnRows(tc.prev)
		mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
			WithArgs(int64(100), int64(10), eff, exp).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
			WithArgs(int64(100), int64(10), eff, exp, string(tc.kind)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	}

	adm, err := NewRuntime(db).CheckAdmission(context.Background(), 100, now)
	if err != nil {
		t.Fatalf("CheckAdmission: %v", err)
	}
	if adm.Allowed || strings.Join(adm.PendingReasons, ",") != "5h:window_missing,7d:window_missing" {
		t.Fatalf("expected uncovered assigned row to block admission, got %+v", adm)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}

func TestRecoverSettledUsage_PureHostingCrossExpirySetsUsageAt(t *testing.T) {
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	admittedAt := exp.Add(-time.Minute)
	nativeAt := exp.Add(time.Minute)
	assignedAt := nativeAt.Add(time.Second)

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	scope := RequestWindowScope{UserID: 10, GroupID: 20, SubscriptionID: nil}
	frozen := RequestAdmission{userID: 10, cardID: 100, admittedAt: admittedAt}
	evidence := recordIntentEvidence(7001, frozen)

	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL statement_timeout = '400ms'; SET LOCAL lock_timeout = '100ms'`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`(?s)SELECT created_at FROM public\.usage_logs.*subscription_id IS NULL AND billing_type=\$4`).
		WithArgs(int64(7001), int64(10), int64(20), int64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"created_at"}).AddRow(nativeAt))
	mock.ExpectQuery(`SELECT status, pending_reason, evidence_ref, card_id`).
		WithArgs(int64(7001)).
		WillReturnRows(sqlmock.NewRows([]string{"status", "pending_reason", "evidence_ref", "card_id"}).
			AddRow("pending", recordIntentReason, evidence, nil))
	mock.ExpectQuery(`SELECT .* FROM hosting\.card\s+WHERE user_id=\$1 AND card_id=\$2 FOR NO KEY UPDATE`).
		WithArgs(int64(10), int64(100)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(100), int64(10), 1, "default", eff, exp, "ev:card:100", true, int64(500)))
	// Must write usage_at = frozen.AdmittedAt() on promotion for pure hosting!
	mock.ExpectQuery(`(?s)UPDATE hosting\.usage_attribution\s+SET status='assigned', card_id=\$4, pending_reason=NULL, assigned_at=transaction_timestamp\(\), usage_at=\$5`).
		WithArgs(int64(7001), recordIntentReason, evidence, int64(100), admittedAt).
		WillReturnRows(sqlmock.NewRows([]string{"usage_log_id"}).AddRow(int64(7001)))

	// Followed by RecordSettledUsage replay on the same tx.
	mock.ExpectQuery(`(?s)SELECT created_at FROM public\.usage_logs.*subscription_id IS NULL AND billing_type=\$4`).
		WithArgs(int64(7001), int64(10), int64(20), int64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"created_at"}).AddRow(nativeAt))
	mock.ExpectQuery(`SELECT .* FROM hosting\.card\s+WHERE user_id=\$1 AND card_id=\$2 FOR NO KEY UPDATE`).
		WithArgs(int64(10), int64(100)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(100), int64(10), 1, "default", eff, exp, "ev:card:100", true, int64(500)))
	mock.ExpectQuery(`SELECT status, card_id, pending_reason, assigned_at FROM hosting\.usage_attribution`).
		WithArgs(int64(7001)).
		WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "assigned_at"}).
			AddRow("assigned", int64(100), nil, assignedAt))
	mock.ExpectQuery(`(?s)SELECT t\.usage_at, a\.evidence_ref FROM public\.usage_logs u`).
		WithArgs(int64(7001), int64(100)).
		WillReturnRows(sqlmock.NewRows([]string{"usage_at", "evidence_ref"}).
			AddRow(admittedAt, evidence))

	for _, tc := range []struct {
		kind WindowKind
		id   int64
		cap  float64
	}{
		{Window5h, 901, 30},
		{Window7d, 902, 200},
	} {
		p, _ := Period(tc.kind)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(100), string(tc.kind), admittedAt).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(tc.id, int64(100), string(tc.kind), admittedAt, admittedAt.Add(p), tc.cap, "verified", evidence))
	}
	mock.ExpectCommit()

	res, err := RecoverSettledUsage(context.Background(), db, scope, 7001)
	if err != nil {
		t.Fatalf("RecoverSettledUsage: %v", err)
	}
	if res.Status != AttrAssigned || res.CardID != 100 || res.FiveHour.WindowID != 901 || res.SevenDay.WindowID != 902 {
		t.Fatalf("unexpected recovery result: %+v", res)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}

func TestRecordSettledUsage_OutOfOrderConcurrentIdlePG(t *testing.T) {
	db, ctx, rt, _, card := seedVerifiedOpenCard(t)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	scope := RequestWindowScope{UserID: card.UserID, GroupID: 1, SubscriptionID: nil}

	admittedA := card.EffectiveAt.Add(time.Hour).Truncate(time.Microsecond)
	admittedB := admittedA.Add(time.Second)
	settledAt := admittedB.Add(time.Second)

	insertHostingLog := func(at time.Time, cost float64) int64 {
		var id int64
		if err := db.QueryRowContext(ctx, `INSERT INTO public.usage_logs
			(user_id, group_id, api_key_id, account_id, request_id, billing_type, total_cost, actual_cost, created_at)
			VALUES ($1, $2, 1, 1, $3, $4, $5, $5, $6) RETURNING id`,
			card.UserID, scope.GroupID, fmt.Sprintf("ooo-%d-%d", at.UnixNano(), time.Now().UnixNano()),
			billingTypeHosting, cost, at).Scan(&id); err != nil {
			t.Fatalf("insert hosting log: %v", err)
		}
		return id
	}

	// B settles completely first, creating [admittedB, +5h) and [admittedB, +168h).
	logB := insertHostingLog(settledAt, 6)
	frozenA := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: admittedA}
	frozenB := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: admittedB}

	resB := commitSettledUsage(t, db, ctx, scope, logB, frozenB)
	if resB.Status != AttrAssigned || resB.FiveHour.WindowID <= 0 || resB.SevenDay.WindowID <= 0 {
		t.Fatalf("resB: %+v", resB)
	}
	// Slow A (admitted 1s earlier) commits and settles second; must align to admittedB and land inside B's windows.
	logA := insertHostingLog(settledAt, 4)
	resA := commitSettledUsage(t, db, ctx, scope, logA, frozenA)
	if resA.Status != AttrAssigned || resA.FiveHour.WindowID != resB.FiveHour.WindowID || resA.SevenDay.WindowID != resB.SevenDay.WindowID {
		t.Fatalf("resA did not align to B's windows: resA=%+v resB=%+v", resA, resB)
	}

	var storedUsageAtA time.Time
	if err := db.QueryRowContext(ctx, `SELECT usage_at FROM hosting.usage_attribution WHERE usage_log_id=$1`, logA).Scan(&storedUsageAtA); err != nil {
		t.Fatal(err)
	}
	if !storedUsageAtA.Equal(admittedB) {
		t.Fatalf("logA usage_at = %v, want %v", storedUsageAtA, admittedB)
	}
	for _, kind := range []WindowKind{Window5h, Window7d} {
		st, err := rt.WindowState(ctx, card.CardID, kind, admittedB.Add(time.Minute))
		if err != nil || st == nil || st.Pending || st.UsedUSD != 10 {
			t.Fatalf("%s window state after out-of-order settle: %+v, err=%v (want UsedUSD=10)", kind, st, err)
		}
	}
	// After 5h closes, no orphaned assigned row blocks the next idle 5h cycle.
	adm, err := rt.CheckAdmission(ctx, card.CardID, admittedB.Add(Period5h+time.Minute))
	if err != nil || !adm.Allowed || adm.FiveHour == nil || adm.FiveHour.RemainingUSD != 30 {
		t.Fatalf("expected clean virtual 5h cycle after B's window closed, got %+v, err=%v", adm, err)
	}
}

func TestRecoverSettledUsage_PureHostingCrossExpiryPG(t *testing.T) {
	db, ctx, rt, _, card := seedVerifiedOpenCardWithExpiry(t, -time.Hour)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	scope := RequestWindowScope{UserID: card.UserID, GroupID: 1, SubscriptionID: nil}
	admittedAt := card.ExpiresAt.Add(-time.Minute).Truncate(time.Microsecond)
	nativeAt := card.ExpiresAt.Add(time.Minute).Truncate(time.Microsecond)
	frozen := RequestAdmission{userID: card.UserID, cardID: card.CardID, admittedAt: admittedAt}

	var id int64
	if err := db.QueryRowContext(ctx, `INSERT INTO public.usage_logs
		(user_id, group_id, api_key_id, account_id, request_id, billing_type, total_cost, actual_cost, created_at)
		VALUES ($1, $2, 1, 1, $3, $4, 7, 7, $5) RETURNING id`,
		card.UserID, scope.GroupID, fmt.Sprintf("rec-ph-%d", time.Now().UnixNano()), billingTypeHosting, nativeAt).Scan(&id); err != nil {
		t.Fatalf("insert hosting log: %v", err)
	}
	if err := CheckpointCommittedUsage(ctx, db, scope, id, frozen); err != nil {
		t.Fatalf("CheckpointCommittedUsage: %v", err)
	}
	res, err := RecoverSettledUsage(ctx, db, scope, id)
	if err != nil || res.Status != AttrAssigned || res.CardID != card.CardID ||
		res.FiveHour.WindowID <= 0 || res.SevenDay.WindowID <= 0 {
		t.Fatalf("RecoverSettledUsage: %+v, err=%v", res, err)
	}
	var gotUsageAt sql.NullTime
	if err := db.QueryRowContext(ctx, `SELECT usage_at FROM hosting.usage_attribution WHERE usage_log_id=$1`, id).Scan(&gotUsageAt); err != nil {
		t.Fatal(err)
	}
	if !gotUsageAt.Valid || !gotUsageAt.Time.Equal(admittedAt) {
		t.Fatalf("usage_at = %v, want %v", gotUsageAt, admittedAt)
	}
	for _, kind := range []WindowKind{Window5h, Window7d} {
		st, err := rt.WindowState(ctx, card.CardID, kind, admittedAt)
		if err != nil || st == nil || st.Pending || st.UsedUSD != 7 {
			t.Fatalf("%s window state: %+v, err=%v", kind, st, err)
		}
	}
}

func TestMultiGroupUser_NonHostingLogsDoNotSelfLockPG(t *testing.T) {
	db, ctx, rt, _, card := seedVerifiedOpenCard(t)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	now := card.EffectiveAt.Add(time.Hour).Truncate(time.Microsecond)

	// Insert unattributed standard (billing_type=0) and subscription (billing_type=1) logs in card term.
	for _, bt := range []int{0, 1} {
		if _, err := db.ExecContext(ctx, `INSERT INTO public.usage_logs
			(user_id, group_id, api_key_id, account_id, request_id, billing_type, total_cost, actual_cost, created_at)
			VALUES ($1, 99, 1, 1, $2, $3, 50, 50, $4)`,
			card.UserID, fmt.Sprintf("mg-%d-%d", bt, time.Now().UnixNano()), bt, now.Add(-time.Minute)); err != nil {
			t.Fatalf("insert non-hosting log bt=%d: %v", bt, err)
		}
	}

	adm, err := rt.CheckAdmission(ctx, card.CardID, now)
	if err != nil || !adm.Allowed || adm.FiveHour == nil || adm.FiveHour.RemainingUSD != 30 ||
		adm.SevenDay == nil || adm.SevenDay.RemainingUSD != 200 {
		t.Fatalf("non-hosting logs self-locked admission: %+v, err=%v", adm, err)
	}
	sel, selAdm, err := rt.SelectRequestAdmission(ctx, card.UserID, now)
	if err != nil || !sel.Valid() || sel.CardID() != card.CardID || !selAdm.Allowed {
		t.Fatalf("SelectRequestAdmission failed with non-hosting logs: sel=%+v adm=%+v err=%v", sel, selAdm, err)
	}
}

func TestHasVirtualWindowGap_DetectsOrphanedAssignedRowPG(t *testing.T) {
	db, ctx, rt, _, card := seedVerifiedOpenCard(t)
	publishPreviewPolicy(t, db, ctx, rt, *card.PlanCode, card.EffectiveAt, 30)
	orphanAt := card.EffectiveAt.Add(time.Hour).Truncate(time.Microsecond)
	winStart := orphanAt.Add(time.Second)

	insertPreviewWindow(t, ctx, rt, card, Window5h, winStart, winStart.Add(Period5h), CoverageVerified, 30)
	insertPreviewWindow(t, ctx, rt, card, Window7d, winStart, winStart.Add(Period7d), CoverageVerified, 200)
	logID := seedUsage(t, db, ctx, card.UserID, orphanAt, 5)
	if err := rt.assignAttributionWithUsageAt(ctx, logID, card, orphanAt, "ev:orphan", orphanAt); err != nil {
		t.Fatal(err)
	}

	// After the 5h window closes, virtualWindowState for 5h must catch the orphaned assigned row at orphanAt.
	adm, err := rt.CheckAdmission(ctx, card.CardID, winStart.Add(Period5h+time.Minute))
	if err != nil {
		t.Fatalf("CheckAdmission: %v", err)
	}
	if adm.Allowed || !strings.Contains(strings.Join(adm.PendingReasons, ","), "5h:window_missing") {
		t.Fatalf("expected orphaned assigned row to block 5h virtual window, got %+v", adm)
	}
}
