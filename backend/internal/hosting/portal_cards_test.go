package hosting

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestMaskClaudeIdentifier(t *testing.T) {
	cases := []struct {
		in   string
		want string
		nil  bool
	}{
		{in: "alice@example.com", want: "al***@example.com"},
		{in: "  Alice@Example.COM  ", want: "Al***@example.com"},
		{in: "ab@x.io", want: "a***@x.io"},
		{in: "a@x.io", want: "a***@x.io"},
		{in: "not-an-email", nil: true},
		{in: "@example.com", nil: true},
		{in: "alice@", nil: true},
		{in: "", nil: true},
	}
	for _, tc := range cases {
		got := MaskClaudeIdentifier(tc.in)
		if tc.nil {
			if got != nil {
				t.Fatalf("MaskClaudeIdentifier(%q) = %q, want nil", tc.in, *got)
			}
			continue
		}
		if got == nil || *got != tc.want {
			t.Fatalf("MaskClaudeIdentifier(%q) = %v, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReadUserPortalCards_MaskedClaudeIDHonesty(t *testing.T) {
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	policyRaw, err := json.Marshal([]PolicyVersion{{
		PolicyID: 1, PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedAt: eff.Add(-time.Hour),
		PublishedBy: "admin", EvidenceRef: "policy:p4:v1",
	}})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}
	expectIdleCardQueries := func(mock sqlmock.Sqlmock, cardID, userID int64) {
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

	t.Run("single_active_card_and_single_exclusive_claude_account", func(t *testing.T) {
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
			}).AddRow(int64(100), int64(10), 1, "pro", eff, exp, "ev:c100", true, int64(501)))

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(10)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(501), "alice@example.com"))

		expectIdleCardQueries(mock, 100, 10)
		mock.ExpectCommit()

		cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 10, now)
		if err != nil {
			t.Fatalf("ReadUserPortalCards error: %v", err)
		}
		if len(cards) != 1 || cards[0].MaskedClaudeID == nil || *cards[0].MaskedClaudeID != "al***@example.com" {
			t.Fatalf("unexpected cards: %+v", cards)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})

	t.Run("two_active_cards_each_show_own_bound_masked_email", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(11)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).
				AddRow(int64(101), int64(11), 1, "pro", eff, exp, "ev:c101", true, int64(601)).
				AddRow(int64(102), int64(11), 2, "pro", eff, exp, "ev:c102", false, int64(602)))

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(11)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).
				AddRow(int64(601), "alpha@example.com").
				AddRow(int64(602), "beta@example.com"))

		expectIdleCardQueries(mock, 101, 11)
		expectIdleCardQueries(mock, 102, 11)
		mock.ExpectCommit()

		cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 11, now)
		if err != nil {
			t.Fatalf("ReadUserPortalCards error: %v", err)
		}
		if len(cards) != 2 ||
			cards[0].MaskedClaudeID == nil || *cards[0].MaskedClaudeID != "al***@example.com" ||
			cards[1].MaskedClaudeID == nil || *cards[1].MaskedClaudeID != "be***@example.com" {
			t.Fatalf("multi-card user must map each card to its bound account, got %+v", cards)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})

	t.Run("non_email_bound_account_name_yields_nil_masked_id", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(12)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).AddRow(int64(103), int64(12), 1, "pro", eff, exp, "ev:c103", true, int64(701)))

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(12)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(701), "claude-seat-1"))

		expectIdleCardQueries(mock, 103, 12)
		mock.ExpectCommit()

		cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 12, now)
		if err != nil {
			t.Fatalf("ReadUserPortalCards error: %v", err)
		}
		if len(cards) != 1 || cards[0].MaskedClaudeID != nil {
			t.Fatalf("non-email account name must yield nil MaskedClaudeID, got %+v", cards)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})

	t.Run("zero_active_claude_accounts_hides_card", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(13)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).AddRow(int64(104), int64(13), 1, "pro", eff, exp, "ev:c104", true, int64(801)))

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(13)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}))

		mock.ExpectCommit()

		cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 13, now)
		if err != nil {
			t.Fatalf("ReadUserPortalCards error: %v", err)
		}
		if len(cards) != 0 {
			t.Fatalf("zero active Claude accounts must hide card, got %+v", cards)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})
}

func TestReadUserPortalCards_IncompleteCoverageNullsCumulativeAndWindow(t *testing.T) {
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
		}).AddRow(int64(200), int64(20), 1, "max", eff, exp, "ev:c200", true, int64(2001)))

	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(int64(20)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(2001), "max@example.com"))

	// Cumulative coverage incomplete -> must null CumulativeRequests and CumulativeActualCostUSD
	mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FILTER \(WHERE w\.card_id=\$1::bigint AND w\.assigned\)`).
		WithArgs(int64(200), int64(20), eff, exp).
		WillReturnRows(sqlmock.NewRows([]string{"reqs", "used", "complete"}).AddRow(int64(12), 45.5, false))

	// 5h verified
	w5s, w5e := now.Add(-time.Hour), now.Add(4*time.Hour)
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(200), string(Window5h), now).
		WillReturnRows(sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(int64(301), int64(200), string(Window5h), w5s, w5e, 30.0, string(CoverageVerified), "ev:w5"))
	mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
		WithArgs(int64(200), int64(20), w5s, w5e).
		WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(15.0, true))

	// 7d pending/unverified -> must return unknown with all nil fields
	w7s, w7e := now.Add(-24*time.Hour), now.Add(6*24*time.Hour)
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(200), string(Window7d), now).
		WillReturnRows(sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		}).AddRow(int64(302), int64(200), string(Window7d), w7s, w7e, 200.0, string(CoverageVerified), "ev:w7"))
	mock.ExpectQuery(`(?s)SELECT COALESCE\(SUM\(w\.amount\) FILTER`).
		WithArgs(int64(200), int64(20), w7s, w7e).
		WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(45.5, false))
	mock.ExpectCommit()

	cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 20, now)
	if err != nil {
		t.Fatalf("ReadUserPortalCards error: %v", err)
	}
	if len(cards) != 1 {
		t.Fatalf("len(cards) = %d, want 1", len(cards))
	}
	c := cards[0]
	if c.CumulativeRequests != nil || c.CumulativeActualCostUSD != nil || !c.HasPending {
		t.Fatalf("incomplete coverage must null cumulative and set HasPending=true: %+v", c)
	}
	if c.FiveHour.Status != PortalWindowVerified || c.FiveHour.UsedPercent == nil || *c.FiveHour.UsedPercent != 50 {
		t.Fatalf("unexpected 5h window: %+v", c.FiveHour)
	}
	if c.SevenDay.Status != PortalWindowUnknown || c.SevenDay.UsedUSD != nil || c.SevenDay.CapacityUSD != nil ||
		c.SevenDay.UsedPercent != nil || c.SevenDay.StartsAt != nil || c.SevenDay.ResetsAt != nil {
		t.Fatalf("pending 7d window must be unknown with all nil fields: %+v", c.SevenDay)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
}

func TestReadUserPortalCards_IdleReadyAndCompleteCumulative(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	policyRaw, _ := json.Marshal([]PolicyVersion{{
		PolicyID: 1, PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedAt: eff.Add(-time.Hour),
		PublishedBy: "admin", EvidenceRef: "policy:p4:v1",
	}})

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
		WithArgs(int64(30)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(300), int64(30), 1, "pro", eff, exp, "ev:c300", true, int64(3001)))

	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(int64(30)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(3001), "idle@example.com"))

	mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FILTER \(WHERE w\.card_id=\$1::bigint AND w\.assigned\)`).
		WithArgs(int64(300), int64(30), eff, exp).
		WillReturnRows(sqlmock.NewRows([]string{"reqs", "used", "complete"}).AddRow(int64(7), 18.25, true))

	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}
	for _, kind := range []WindowKind{Window5h, Window7d} {
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(300), string(kind), now).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
			WithArgs(int64(300), string(kind), now).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
			WithArgs(int64(300), int64(30), eff, exp).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
			WithArgs(int64(300), int64(30), eff, exp, string(kind)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs(settingsKey).
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))
	}
	mock.ExpectCommit()

	cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 30, now)
	if err != nil {
		t.Fatalf("ReadUserPortalCards error: %v", err)
	}
	if len(cards) != 1 {
		t.Fatalf("len(cards) = %d, want 1", len(cards))
	}
	c := cards[0]
	if c.ID != T3OpaqueCardID(300) || c.Label != "Claude 卡 1" || !c.Active || c.Expired || !c.IsCurrent || c.HasPending {
		t.Fatalf("unexpected card metadata: %+v", c)
	}
	if c.CumulativeRequests == nil || *c.CumulativeRequests != 7 || c.CumulativeActualCostUSD == nil || *c.CumulativeActualCostUSD != 18.25 {
		t.Fatalf("unexpected cumulative: reqs=%v cost=%v", c.CumulativeRequests, c.CumulativeActualCostUSD)
	}
	if c.FiveHour.Status != PortalWindowIdleReady || c.FiveHour.UsedUSD == nil || *c.FiveHour.UsedUSD != 0 ||
		c.FiveHour.CapacityUSD == nil || *c.FiveHour.CapacityUSD != 30 || c.FiveHour.UsedPercent == nil || *c.FiveHour.UsedPercent != 0 || c.FiveHour.ResetsAt != nil {
		t.Fatalf("unexpected 5h idle_ready: %+v", c.FiveHour)
	}
	if c.SevenDay.Status != PortalWindowIdleReady || c.SevenDay.CapacityUSD == nil || *c.SevenDay.CapacityUSD != 200 || c.SevenDay.ResetsAt != nil {
		t.Fatalf("unexpected 7d idle_ready: %+v", c.SevenDay)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
}

func TestReadUserPortalCards_UsesReadOnlySnapshotAndChecksGroupExclusivity(t *testing.T) {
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
		WithArgs(int64(40)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(400), int64(40), 1, "pro", eff, exp, "ev:c400", true, int64(4001)))

	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(int64(40)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(4001), "solo@example.com"))

	mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FILTER \(WHERE w\.card_id=\$1::bigint AND w\.assigned\)`).
		WithArgs(int64(400), int64(40), eff, exp).
		WillReturnRows(sqlmock.NewRows([]string{"reqs", "used", "complete"}).AddRow(int64(0), 0.0, false))

	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}
	for _, kind := range []WindowKind{Window5h, Window7d} {
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(400), string(kind), now).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
			WithArgs(int64(400), string(kind), now).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
			WithArgs(int64(400), int64(40), eff, exp).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	}
	mock.ExpectCommit()

	cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 40, now)
	if err != nil {
		t.Fatalf("ReadUserPortalCards error: %v", err)
	}
	if len(cards) != 1 || cards[0].MaskedClaudeID == nil || *cards[0].MaskedClaudeID != "so***@example.com" {
		t.Fatalf("unexpected cards: %+v", cards)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
}

func TestReadUserPortalCards_ExcludesExpiredCards(t *testing.T) {
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	eff := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	expPast := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	expExactNow := now
	expFuture := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	policyRaw, err := json.Marshal([]PolicyVersion{{
		PolicyID: 1, PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedAt: eff.Add(-time.Hour),
		PublishedBy: "admin", EvidenceRef: "policy:p4:v1",
	}})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}

	t.Run("two_expired_and_one_active_returns_only_active_card", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(50)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).
				AddRow(int64(501), int64(50), 1, "pro", eff, expPast, "ev:c501", false, int64(5001)).
				AddRow(int64(502), int64(50), 2, "pro", eff, expExactNow, "ev:c502", false, int64(5002)).
				AddRow(int64(503), int64(50), 3, "pro", eff, expFuture, "ev:c503", true, int64(5003)))

		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(50)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(5003), "active@example.com"))

		// Only the active card (card_id=503) should have cumulative & window queries executed.
		mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FILTER \(WHERE w\.card_id=\$1::bigint AND w\.assigned\)`).
			WithArgs(int64(503), int64(50), eff, expFuture).
			WillReturnRows(sqlmock.NewRows([]string{"reqs", "used", "complete"}).AddRow(int64(0), 0.0, true))
		for _, kind := range []WindowKind{Window5h, Window7d} {
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
				WithArgs(int64(503), string(kind), now).
				WillReturnRows(emptyWin())
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
				WithArgs(int64(503), string(kind), now).
				WillReturnRows(emptyWin())
			mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
				WithArgs(int64(503), int64(50), eff, expFuture).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
				WithArgs(int64(503), int64(50), eff, expFuture, string(kind)).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
				WithArgs(settingsKey).
				WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))
		}
		mock.ExpectCommit()

		cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 50, now)
		if err != nil {
			t.Fatalf("ReadUserPortalCards error: %v", err)
		}
		if len(cards) != 1 {
			t.Fatalf("len(cards) = %d, want 1", len(cards))
		}
		c := cards[0]
		if c.Ordinal != 3 || c.Expired || !c.Active {
			t.Fatalf("unexpected card: %+v", c)
		}
		if c.MaskedClaudeID == nil || *c.MaskedClaudeID != "ac***@example.com" {
			t.Fatalf("expected MaskedClaudeID to be populated when activeCount==1, got %v", c.MaskedClaudeID)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})

	t.Run("only_expired_cards_returns_non_nil_empty_slice", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(51)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).
				AddRow(int64(511), int64(51), 1, "pro", eff, expPast, "ev:c511", false, int64(5101)).
				AddRow(int64(512), int64(51), 2, "pro", eff, expExactNow, "ev:c512", true, int64(5102)))
		mock.ExpectCommit()

		cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 51, now)
		if err != nil {
			t.Fatalf("ReadUserPortalCards error: %v", err)
		}
		if cards == nil {
			t.Fatalf("cards = nil, want non-nil empty slice")
		}
		if len(cards) != 0 {
			t.Fatalf("len(cards) = %d, want 0", len(cards))
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})

	t.Run("nil_expires_at_card_is_not_excluded_as_expired", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(52)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}).
				AddRow(int64(521), int64(52), 1, "pro", eff, expPast, "ev:c521", false, int64(5201)).
				AddRow(int64(522), int64(52), 2, "pro", eff, nil, "ev:c522", true, int64(5202)))
		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(52)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(5202), "pending@example.com"))
		mock.ExpectCommit()

		cards, err := NewRuntime(db).ReadUserPortalCards(context.Background(), 52, now)
		if err != nil {
			t.Fatalf("ReadUserPortalCards error: %v", err)
		}
		if len(cards) != 1 {
			t.Fatalf("len(cards) = %d, want 1", len(cards))
		}
		c := cards[0]
		if c.Ordinal != 2 || c.Expired || c.Active || !c.HasPending {
			t.Fatalf("expected nil-expires_at card with Expired=false, Active=false, HasPending=true; got %+v", c)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})
}
