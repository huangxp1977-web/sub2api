package hosting

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestBoundAccount_PortalCardsVisibilitySequentialLabelsAndPrivacy(t *testing.T) {
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	policyRaw, err := json.Marshal([]PolicyVersion{{
		PolicyID: 1, PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedAt: eff.Add(-time.Hour),
		PublishedBy: "admin", EvidenceRef: "policy:default:v1",
	}})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}
	expectIdleCard := func(mock sqlmock.Sqlmock, cardID, userID int64) {
		mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FILTER \(WHERE w\.card_id=\$1::bigint AND w\.assigned\)`).
			WithArgs(cardID, userID, eff, exp).
			WillReturnRows(sqlmock.NewRows([]string{"reqs", "used", "complete"}).AddRow(int64(0), 0.0, true))
		for _, kind := range []WindowKind{Window5h, Window7d} {
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
				WithArgs(cardID, string(kind), now).
				WillReturnRows(emptyWin())
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
				WithArgs(cardID, string(kind), now).
				WillReturnRows(emptyWin())
			mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
				WithArgs(cardID, userID, eff, exp).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
				WithArgs(cardID, userID, eff, exp, string(kind)).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
				WithArgs(settingsKey).
				WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))
		}
	}

	t.Run("user_view_hides_unbound_and_deleted_renumbers_from_1_and_omits_raw_email", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(10)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).
				AddRow(int64(101), int64(10), 1, "pro", eff, exp, "ev:c101", false, nil).        // unbound -> hidden
				AddRow(int64(102), int64(10), 2, "pro", eff, exp, "ev:c102", true, int64(501)).  // active -> Claude 卡 1
				AddRow(int64(103), int64(10), 3, "pro", eff, exp, "ev:c103", false, int64(502)). // deleted account -> hidden
				AddRow(int64(104), int64(10), 4, "pro", eff, exp, "ev:c104", false, int64(503))) // active -> Claude 卡 2

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(10)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).
				AddRow(int64(501), "alice.smith@gmail.com").
				AddRow(int64(503), "bob.jones@gmail.com"))

		expectIdleCard(mock, 102, 10)
		expectIdleCard(mock, 104, 10)
		mock.ExpectCommit()

		cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 10, now)
		if err != nil {
			t.Fatalf("ReadUserPortalCards: %v", err)
		}
		if len(cards) != 2 {
			t.Fatalf("len(cards) = %d, want 2: %+v", len(cards), cards)
		}
		if cards[0].Label != "Claude 卡 1" || cards[0].MaskedClaudeID == nil || *cards[0].MaskedClaudeID != "al***@gmail.com" || cards[0].BoundAccountName != nil {
			t.Fatalf("unexpected card[0]: %+v", cards[0])
		}
		if cards[1].Label != "Claude 卡 2" || cards[1].MaskedClaudeID == nil || *cards[1].MaskedClaudeID != "bo***@gmail.com" || cards[1].BoundAccountName != nil {
			t.Fatalf("unexpected card[1]: %+v", cards[1])
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})

	t.Run("admin_view_includes_raw_bound_account_name", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(10)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).AddRow(int64(102), int64(10), 2, "pro", eff, exp, "ev:c102", true, int64(501)))

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(10)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).
				AddRow(int64(501), "alice.smith@gmail.com"))

		expectIdleCard(mock, 102, 10)
		mock.ExpectCommit()

		cards, err := NewRuntime(db).ReadAdminPortalCards(context.Background(), 10, now)
		if err != nil {
			t.Fatalf("ReadAdminPortalCards: %v", err)
		}
		if len(cards) != 1 {
			t.Fatalf("len(cards) = %d, want 1", len(cards))
		}
		if cards[0].Label != "Claude 卡 1" {
			t.Fatalf("label = %q, want Claude 卡 1", cards[0].Label)
		}
		if cards[0].MaskedClaudeID == nil || *cards[0].MaskedClaudeID != "al***@gmail.com" {
			t.Fatalf("MaskedClaudeID = %v, want al***@gmail.com", cards[0].MaskedClaudeID)
		}
		if cards[0].BoundAccountName == nil || *cards[0].BoundAccountName != "alice.smith@gmail.com" {
			t.Fatalf("BoundAccountName = %v, want alice.smith@gmail.com", cards[0].BoundAccountName)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})
}

func TestBoundAccount_PortalWindowClampsUsedUSDWhileCumulativeStaysRaw(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
		WithArgs(int64(20)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(200), int64(20), 1, "pro", eff, exp, "ev:c200", true, int64(601)))

	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(int64(20)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(601), "cap@example.com"))

	// Cumulative stays raw ($230.00)
	mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FILTER \(WHERE w\.card_id=\$1::bigint AND w\.assigned\)`).
		WithArgs(int64(200), int64(20), eff, exp).
		WillReturnRows(sqlmock.NewRows([]string{"reqs", "used", "complete"}).AddRow(int64(50), 230.0, true))

	w5s, w5e := now.Add(-time.Hour), now.Add(4*time.Hour)
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(200), string(Window5h), now).
		WillReturnRows(sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(int64(301), int64(200), string(Window5h), w5s, w5e, 30.0, string(CoverageVerified), "ev:w5"))
	mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
		WithArgs(int64(200), int64(20), w5s, w5e).
		WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(35.5, true))

	w7s, w7e := now.Add(-24*time.Hour), now.Add(6*24*time.Hour)
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(200), string(Window7d), now).
		WillReturnRows(sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(int64(302), int64(200), string(Window7d), w7s, w7e, 200.0, string(CoverageVerified), "ev:w7"))
	mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
		WithArgs(int64(200), int64(20), w7s, w7e).
		WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(230.0, true))
	mock.ExpectCommit()

	cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 20, now)
	if err != nil {
		t.Fatalf("ReadUserPortalCards: %v", err)
	}
	if len(cards) != 1 {
		t.Fatalf("len(cards) = %d, want 1", len(cards))
	}
	c := cards[0]
	if c.FiveHour.UsedUSD == nil || *c.FiveHour.UsedUSD != 30.0 || *c.FiveHour.UsedPercent != 100.0 {
		t.Fatalf("5h window should clamp UsedUSD to 30.0: %+v", c.FiveHour)
	}
	if c.SevenDay.UsedUSD == nil || *c.SevenDay.UsedUSD != 200.0 || *c.SevenDay.UsedPercent != 100.0 {
		t.Fatalf("7d window should clamp UsedUSD to 200.0: %+v", c.SevenDay)
	}
	if c.CumulativeActualCostUSD == nil || *c.CumulativeActualCostUSD != 230.0 {
		t.Fatalf("CumulativeActualCostUSD should stay raw 230.0, got %v", c.CumulativeActualCostUSD)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
}

func TestBoundAccount_HardCutoffAdmissionAndSelectRequestSkipsDeletedAccount(t *testing.T) {
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("hard_cutoff_at_30_5h_and_200_7d", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE card_id=\$1`).
			WithArgs(int64(400)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).AddRow(int64(400), int64(40), 1, "default", eff, exp, "ev:c400", true, int64(701)))

		w5s, w5e := now.Add(-time.Hour), now.Add(4*time.Hour)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(400), string(Window5h), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(int64(501), int64(400), string(Window5h), w5s, w5e, 30.0, string(CoverageVerified), "ev:w5"))
		mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
			WithArgs(int64(400), int64(40), w5s, w5e).
			WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(30.0, true))

		w7s, w7e := now.Add(-24*time.Hour), now.Add(6*24*time.Hour)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(400), string(Window7d), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(int64(502), int64(400), string(Window7d), w7s, w7e, 200.0, string(CoverageVerified), "ev:w7"))
		mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
			WithArgs(int64(400), int64(40), w7s, w7e).
			WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(200.0, true))

		adm, err := NewRuntime(db).CheckAdmission(context.Background(), 400, now)
		if err != nil {
			t.Fatalf("CheckAdmission: %v", err)
		}
		if adm.Allowed {
			t.Fatalf("expected Allowed=false at 30/200 cap, got %+v", adm)
		}
		if len(adm.Blocked) != 2 || adm.Blocked[0] != BlockFiveExhausted || adm.Blocked[1] != BlockSevenExhausted {
			t.Fatalf("expected [5h_exhausted, 7d_exhausted], got %+v", adm.Blocked)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})

	t.Run("select_request_admission_skips_deleted_bound_account", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id FROM public\.users WHERE id=\$1 FOR NO KEY UPDATE`).
			WithArgs(int64(41)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(41)))
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal FOR SHARE`).
			WithArgs(int64(41)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).
				AddRow(int64(411), int64(41), 1, "default", eff, exp, "ev:c411", true, int64(801)).  // deleted account -> must skip
				AddRow(int64(412), int64(41), 2, "default", eff, exp, "ev:c412", false, int64(802))) // active account -> must select

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(41)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(802), "alive@example.com"))

		// Card 412 has active verified windows with remaining budget
		w5s, w5e := now.Add(-time.Hour), now.Add(4*time.Hour)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(412), string(Window5h), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(int64(601), int64(412), string(Window5h), w5s, w5e, 30.0, string(CoverageVerified), "ev:w5"))
		mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
			WithArgs(int64(412), int64(41), w5s, w5e).
			WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(5.0, true))

		w7s, w7e := now.Add(-24*time.Hour), now.Add(6*24*time.Hour)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(412), string(Window7d), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(int64(602), int64(412), string(Window7d), w7s, w7e, 200.0, string(CoverageVerified), "ev:w7"))
		mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
			WithArgs(int64(412), int64(41), w7s, w7e).
			WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(10.0, true))

		mock.ExpectExec(`UPDATE hosting\.card SET is_current=false WHERE user_id=\$1 AND is_current`).
			WithArgs(int64(41)).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`UPDATE hosting\.card SET is_current=true WHERE user_id=\$1 AND card_id=\$2 RETURNING card_id`).
			WithArgs(int64(41), int64(412)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id"}).AddRow(int64(412)))
		mock.ExpectCommit()

		frozen, adm, err := NewRuntime(db).SelectRequestAdmission(context.Background(), 41, now)
		if err != nil {
			t.Fatalf("SelectRequestAdmission: %v", err)
		}
		if !adm.Allowed || frozen.CardID() != 412 {
			t.Fatalf("expected admission on card 412, got frozen=%+v adm=%+v", frozen, adm)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})

	t.Run("select_request_admission_falls_back_to_earlier_card_when_is_current_bound_account_deleted", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id FROM public\.users WHERE id=\$1 FOR NO KEY UPDATE`).
			WithArgs(int64(42)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(42)))
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal FOR SHARE`).
			WithArgs(int64(42)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).
				AddRow(int64(421), int64(42), 1, "default", eff, exp, "ev:c421", false, int64(901)). // active account -> fallback target
				AddRow(int64(422), int64(42), 2, "default", eff, exp, "ev:c422", true, int64(902)))  // is_current but account deleted!

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(42)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(901), "fallback@example.com"))

		w5s, w5e := now.Add(-time.Hour), now.Add(4*time.Hour)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(421), string(Window5h), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(int64(701), int64(421), string(Window5h), w5s, w5e, 30.0, string(CoverageVerified), "ev:w5"))
		mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
			WithArgs(int64(421), int64(42), w5s, w5e).
			WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(5.0, true))

		w7s, w7e := now.Add(-24*time.Hour), now.Add(6*24*time.Hour)
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(421), string(Window7d), now).
			WillReturnRows(sqlmock.NewRows([]string{
				"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
			}).AddRow(int64(702), int64(421), string(Window7d), w7s, w7e, 200.0, string(CoverageVerified), "ev:w7"))
		mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
			WithArgs(int64(421), int64(42), w7s, w7e).
			WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(10.0, true))

		mock.ExpectExec(`UPDATE hosting\.card SET is_current=false WHERE user_id=\$1 AND is_current`).
			WithArgs(int64(42)).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`UPDATE hosting\.card SET is_current=true WHERE user_id=\$1 AND card_id=\$2 RETURNING card_id`).
			WithArgs(int64(42), int64(421)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id"}).AddRow(int64(421)))
		mock.ExpectCommit()

		frozen, adm, err := NewRuntime(db).SelectRequestAdmission(context.Background(), 42, now)
		if err != nil {
			t.Fatalf("SelectRequestAdmission: %v", err)
		}
		if !adm.Allowed || frozen.CardID() != 421 {
			t.Fatalf("expected fallback admission on card 421, got frozen=%+v adm=%+v", frozen, adm)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})
}
