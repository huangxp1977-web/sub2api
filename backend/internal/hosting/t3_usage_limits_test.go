package hosting

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestT3OpaqueCardID_DeterministicAndOpaque(t *testing.T) {
	got := T3OpaqueCardID(42)
	sum := sha256.Sum256([]byte("t3-usage-limits:card:42"))
	want := "card-" + hex.EncodeToString(sum[:])[:12]

	if got != want {
		t.Fatalf("T3OpaqueCardID(42) = %q, want %q", got, want)
	}
	if !strings.HasPrefix(got, "card-") || len(got) != 17 {
		t.Fatalf("unexpected opaque ID format: %q", got)
	}
	if strings.Contains(got, "42") {
		t.Fatalf("opaque ID %q must not expose raw card_id", got)
	}
	if T3OpaqueCardID(42) != got {
		t.Fatalf("T3OpaqueCardID must be deterministic")
	}
	if T3OpaqueCardID(43) == got {
		t.Fatalf("distinct card IDs must produce distinct opaque IDs")
	}
}

func TestReadUserT3UsageLimits_ActiveVerifiedAndIdle1AWindows(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	expPast := now.Add(-time.Minute)
	expFuture := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	effFuture := now.Add(time.Hour)
	expFarFuture := now.Add(30 * 24 * time.Hour)

	policyRaw, err := json.Marshal([]PolicyVersion{{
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

	cards := sqlmock.NewRows([]string{
		"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
	}).
		AddRow(int64(101), int64(77), 1, "pro", eff, expPast, "ev:c1", false, int64(7701)).
		AddRow(int64(102), int64(77), 2, "pro", eff, expFuture, "ev:c2", true, int64(7702)).
		AddRow(int64(103), int64(77), 3, nil, eff, expFuture, "ev:c3", false, int64(7703)).
		AddRow(int64(104), int64(77), 4, "pro", effFuture, expFarFuture, "ev:c4", false, int64(7704))

	mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
		WithArgs(int64(77)).
		WillReturnRows(cards)

	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(int64(77)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).
			AddRow(int64(7702), "maple.brook@gmail.com").
			AddRow(int64(7703), "non-email-placeholder"))

	// Card 102 (ordinal=2): active verified 5h and 7d windows.
	win5hStart := now.Add(-3 * time.Hour)
	win5hEnd := now.Add(2 * time.Hour)
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(102), string(Window5h), now).
		WillReturnRows(sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(int64(201), int64(102), string(Window5h), win5hStart, win5hEnd, 30.0, string(CoverageVerified), "ev:w5"))
	mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
		WithArgs(int64(102), int64(77), win5hStart, win5hEnd).
		WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(4.50, true))

	win7dStart := now.Add(-4 * 24 * time.Hour)
	win7dEnd := now.Add(3 * 24 * time.Hour)
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(102), string(Window7d), now).
		WillReturnRows(sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(int64(202), int64(102), string(Window7d), win7dStart, win7dEnd, 200.0, string(CoverageVerified), "ev:w7"))
	mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
		WithArgs(int64(102), int64(77), win7dStart, win7dEnd).
		WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(65.00, true))

	// Card 103 (ordinal=3): idle 1A card (no active windows, no predecessor, no gap, valid policy).
	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}
	for _, kind := range []WindowKind{Window5h, Window7d} {
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(103), string(kind), now).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
			WithArgs(int64(103), string(kind), now).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
			WithArgs(int64(103), int64(77), eff, expFuture).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
			WithArgs(int64(103), int64(77), eff, expFuture, string(kind)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs(settingsKey).
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))
	}

	got, err := NewRuntime(db).ReadUserT3UsageLimits(context.Background(), 77, now)
	if err != nil {
		t.Fatalf("ReadUserT3UsageLimits error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(accounts) = %d, want 2: %+v", len(got), got)
	}

	// Card 2 (visible #1, valid email -> masked email label)
	if got[0].ID != T3OpaqueCardID(102) || got[0].Label != "ma***@gmail.com" {
		t.Fatalf("account[0] = %+v", got[0])
	}
	if len(got[0].Windows) != 2 {
		t.Fatalf("account[0].Windows = %+v", got[0].Windows)
	}
	w5 := got[0].Windows[0]
	if w5.ID != "five_hour" || w5.Kind != "session" || w5.Label != "5 小时" || w5.UsedPercent != 15 || w5.ResetsAt == nil || *w5.ResetsAt != win5hEnd.UTC().Format(time.RFC3339) {
		t.Fatalf("unexpected 5h window: %+v", w5)
	}
	w7 := got[0].Windows[1]
	if w7.ID != "weekly" || w7.Kind != "weekly" || w7.Label != "7 天" || w7.UsedPercent != 32.5 || w7.ResetsAt == nil || *w7.ResetsAt != win7dEnd.UTC().Format(time.RFC3339) {
		t.Fatalf("unexpected 7d window: %+v", w7)
	}

	// Card 3 (idle 1A, visible #2, non-email -> fallback "Claude 卡 2")
	if got[1].ID != T3OpaqueCardID(103) || got[1].Label != "Claude 卡 2" {
		t.Fatalf("account[1] = %+v", got[1])
	}
	if len(got[1].Windows) != 2 {
		t.Fatalf("account[1].Windows = %+v", got[1].Windows)
	}
	for idx, want := range []struct {
		id, kind, label string
	}{
		{"five_hour", "session", "5 小时"},
		{"weekly", "weekly", "7 天"},
	} {
		w := got[1].Windows[idx]
		if w.ID != want.id || w.Kind != want.kind || w.Label != want.label || w.UsedPercent != 0 || w.ResetsAt != nil {
			t.Fatalf("idle window[%d] = %+v", idx, w)
		}
	}

	// Strict read-only: sqlmock fails automatically if any Exec was called.
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}

func TestReadUserT3UsageLimits_PartialWindowClampingAndEmptySlice(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("partial_pending_window", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(88)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).AddRow(int64(301), int64(88), 1, "pro", eff, exp, "ev:c301", true, int64(8801)))

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(88)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(8801), "p88@example.com"))

		// 5h verified over-capacity: 37.50 / 30.00 -> clamped to 100.
		w5s, w5e := now.Add(-time.Hour), now.Add(4*time.Hour)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(301), string(Window5h), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(int64(401), int64(301), string(Window5h), w5s, w5e, 30.0, string(CoverageVerified), "ev:w5"))
		mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
			WithArgs(int64(301), int64(88), w5s, w5e).
			WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(37.50, true))

		// 7d unverified / pending gap -> omitted (never 0%).
		w7s, w7e := now.Add(-24*time.Hour), now.Add(6*24*time.Hour)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(301), string(Window7d), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(int64(402), int64(301), string(Window7d), w7s, w7e, 200.0, string(CoverageVerified), "ev:w7"))
		mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
			WithArgs(int64(301), int64(88), w7s, w7e).
			WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(12.0, false))

		got, err := NewRuntime(db).ReadUserT3UsageLimits(context.Background(), 88, now)
		if err != nil {
			t.Fatalf("ReadUserT3UsageLimits error: %v", err)
		}
		if len(got) != 1 || len(got[0].Windows) != 1 {
			t.Fatalf("want 1 account with 1 verified window, got %+v", got)
		}
		if got[0].Label != "p8***@example.com" {
			t.Fatalf("account[0].Label = %q, want p8***@example.com", got[0].Label)
		}
		w := got[0].Windows[0]
		if w.ID != "five_hour" || w.UsedPercent != 100 || w.ResetsAt == nil || *w.ResetsAt != w5e.UTC().Format(time.RFC3339) {
			t.Fatalf("unexpected 5h window: %+v", w)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})

	t.Run("all_windows_pending_or_no_policy", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(89)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).AddRow(int64(302), int64(89), 1, "pro", eff, exp, "ev:c302", true, int64(8901)))

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(89)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(8901), "p89@example.com"))

		// 5h unverified
		w5s, w5e := now.Add(-time.Hour), now.Add(4*time.Hour)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(302), string(Window5h), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(int64(403), int64(302), string(Window5h), w5s, w5e, 30.0, string(CoverageUnverified), "ev:w5"))
		mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
			WithArgs(int64(302), int64(89), w5s, w5e).
			WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(0.0, true))

		// 7d missing window + no policy
		emptyWin := sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(302), string(Window7d), now).
			WillReturnRows(emptyWin)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
			WithArgs(int64(302), string(Window7d), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}))
		mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
			WithArgs(int64(302), int64(89), eff, exp).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
			WithArgs(int64(302), int64(89), eff, exp, string(Window7d)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs(settingsKey).
			WillReturnError(sql.ErrNoRows)

		got, err := NewRuntime(db).ReadUserT3UsageLimits(context.Background(), 89, now)
		if err != nil {
			t.Fatalf("ReadUserT3UsageLimits error: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("want non-nil empty slice, got %#v", got)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		if string(raw) != "[]" {
			t.Fatalf("marshaled empty accounts = %s, want []", string(raw))
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})

	t.Run("negative_zero_and_rounding", func(t *testing.T) {
		if got := t3UsedPercent(0.001, 30.0); got != 0 || math.Signbit(got) {
			t.Fatalf("t3UsedPercent(0.001, 30) = %v (signbit=%v), want +0", got, math.Signbit(got))
		}
		if got := t3UsedPercent(10.0, 30.0); got != 33.3 {
			t.Fatalf("t3UsedPercent(10, 30) = %v, want 33.3", got)
		}
		if got := t3UsedPercent(-0.5, 30.0); got != 0 || math.Signbit(got) {
			t.Fatalf("t3UsedPercent(-0.5, 30) = %v (signbit=%v), want +0", got, math.Signbit(got))
		}
		if got := t3UsedPercent(45.0, 30.0); got != 100 {
			t.Fatalf("t3UsedPercent(45, 30) = %v, want 100", got)
		}
	})
}

func TestReadUserT3UsageLimits_RejectsInvalidUserAndPropagatesDBError(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if _, err := (*Runtime)(nil).ReadUserT3UsageLimits(context.Background(), 1, now); err == nil {
		t.Fatalf("expected error on nil runtime")
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := NewRuntime(db).ReadUserT3UsageLimits(context.Background(), 0, now); err == nil {
		t.Fatalf("expected error on userID=0")
	}

	dbErr := errors.New("pq: connection refused")
	mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
		WithArgs(int64(90)).
		WillReturnError(dbErr)

	if _, err := NewRuntime(db).ReadUserT3UsageLimits(context.Background(), 90, now); !errors.Is(err, dbErr) {
		t.Fatalf("expected db error propagation, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}
