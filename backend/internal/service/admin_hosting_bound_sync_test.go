package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestStaggerEffectiveAt(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	expFuture := hosting.BeijingCalendarMonthExpiry(base)
	expPast := now.Add(-time.Hour)

	t.Run("first card keeps exact base", func(t *testing.T) {
		got := staggerEffectiveAt(nil, base, 101, now)
		require.True(t, got.Equal(base), "got %v, want %v", got, base)
	})

	t.Run("expired card at base does not stagger", func(t *testing.T) {
		existing := []hosting.Card{{CardID: 1, Ordinal: 1, EffectiveAt: base, ExpiresAt: &expPast}}
		got := staggerEffectiveAt(existing, base, 102, now)
		require.True(t, got.Equal(base), "got %v, want %v", got, base)
	})

	t.Run("second and third cards with same base stagger 10-30 min progressively", func(t *testing.T) {
		card1 := hosting.Card{CardID: 1, Ordinal: 1, EffectiveAt: base, ExpiresAt: &expFuture}
		eff2 := staggerEffectiveAt([]hosting.Card{card1}, base, 201, now)
		delta2 := eff2.Sub(base)
		require.GreaterOrEqual(t, delta2, 10*time.Minute)
		require.LessOrEqual(t, delta2, 30*time.Minute)

		exp2 := hosting.BeijingCalendarMonthExpiry(eff2)
		card2 := hosting.Card{CardID: 2, Ordinal: 2, EffectiveAt: eff2, ExpiresAt: &exp2}
		eff3 := staggerEffectiveAt([]hosting.Card{card1, card2}, base, 202, now)
		delta3 := eff3.Sub(eff2)
		require.GreaterOrEqual(t, delta3, 10*time.Minute)
		require.LessOrEqual(t, delta3, 30*time.Minute)
	})
}

func TestSyncHostingCardsForAccount(t *testing.T) {
	createdAt := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	exp := hosting.BeijingCalendarMonthExpiry(createdAt)

	t.Run("ignores non-native-claude account without DB calls", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{primaryDB: db, hostingRuntime: hosting.NewRuntime(db)}
		err = svc.syncHostingCardsForAccount(context.Background(), &Account{
			ID:        50,
			Platform:  PlatformOpenAI,
			Type:      AccountTypeOAuth,
			CreatedAt: createdAt,
		}, []int64{10})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("auto-creates 1:1 bound card for native claude account in active hosting group", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{primaryDB: db, hostingRuntime: hosting.NewRuntime(db)}
		mock.ExpectQuery(`(?s)SELECT g\.id, uag\.user_id FROM public\.groups g`).
			WithArgs(pq.Array([]int64{10})).
			WillReturnRows(sqlmock.NewRows([]string{"id", "user_id"}).AddRow(int64(10), int64(42)))

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id FROM public\.users WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(42)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(42)))
		mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM hosting\.card WHERE user_id=\$1 AND bound_account_id=\$2\)`).
			WithArgs(int64(42), int64(501)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(42)).
			WillReturnRows(sqlmock.NewRows([]string{
				"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
			}))
		mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 AND ordinal=\$2`).
			WithArgs(int64(42), 1).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`INSERT INTO hosting\.card`).
			WithArgs(int64(42), 1, "default", createdAt, &exp, "auto:account:501:group:10", int64(501)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id"}).AddRow(int64(900)))
		mock.ExpectCommit()

		err = svc.syncHostingCardsForAccount(context.Background(), &Account{
			ID:        501,
			Platform:  PlatformAnthropic,
			Type:      AccountTypeOAuth,
			CreatedAt: createdAt,
		}, []int64{10})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("idempotent when account already has any bound card including expired", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{primaryDB: db, hostingRuntime: hosting.NewRuntime(db)}
		mock.ExpectQuery(`(?s)SELECT g\.id, uag\.user_id FROM public\.groups g`).
			WithArgs(pq.Array([]int64{10})).
			WillReturnRows(sqlmock.NewRows([]string{"id", "user_id"}).AddRow(int64(10), int64(42)))

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id FROM public\.users WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(42)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(42)))
		mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM hosting\.card WHERE user_id=\$1 AND bound_account_id=\$2\)`).
			WithArgs(int64(42), int64(501)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectCommit()

		err = svc.syncHostingCardsForAccount(context.Background(), &Account{
			ID:        501,
			Platform:  PlatformAnthropic,
			Type:      AccountTypeOAuth,
			CreatedAt: createdAt.AddDate(0, -3, 0), // older than 1 month
		}, []int64{10})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestListHostingOverview_IncludesAdminBoundAccountName(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	svc := &adminServiceImpl{}
	svc.SetPrimaryDB(db)
	svc.SetHostingRuntime(hosting.NewRuntime(db))

	now := time.Now().UTC().Truncate(time.Microsecond)
	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	policyRaw, err := json.Marshal([]hosting.PolicyVersion{{
		PolicyID: 1, PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedAt: eff.Add(-time.Hour),
		PublishedBy: "admin", EvidenceRef: "policy:v1",
	}})
	require.NoError(t, err)

	mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FROM hosting_tenants`).
		WithArgs("", "%%").
		WillReturnRows(sqlmock.NewRows([]string{"total"}).AddRow(int64(1)))

	mock.ExpectQuery(`(?s)WITH hosting_tenants AS`).
		WithArgs("", "%%", 20, int64(0)).
		WillReturnRows(sqlmock.NewRows([]string{
			"user_id", "user_email", "group_id", "group_name", "group_status",
			"portal_key_hidden", "user_allowed", "card_count", "current_card_id",
			"current_card_ordinal", "current_card_expires_at", "pending_count",
			"primary_claude_schedulable_count", "backup_supply_schedulable_count",
		}).AddRow(
			int64(19), "alice@example.com", int64(44), "alice@example.com", "active",
			true, true, 1, int64(104), 1, exp, 0, 1, 2,
		))

	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(104), int64(19), 2, "pro", eff, exp, "ev:c104", true, int64(801)))
	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(801), "alice.claude@gmail.com"))
	mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FILTER \(WHERE w\.card_id=\$1::bigint AND w\.assigned\)`).
		WithArgs(int64(104), int64(19), eff, exp).
		WillReturnRows(sqlmock.NewRows([]string{"reqs", "used", "complete"}).AddRow(int64(3), 1.25, true))
	for _, kind := range []hosting.WindowKind{hosting.Window5h, hosting.Window7d} {
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(int64(104), string(kind), sqlmock.AnyArg()).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
			WithArgs(int64(104), string(kind), sqlmock.AnyArg()).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
			WithArgs(int64(104), int64(19), eff, exp).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
			WithArgs(int64(104), int64(19), eff, exp, string(kind)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs("hosting_quota_policy_v1").
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))
	}
	mock.ExpectCommit()

	page, err := svc.ListHostingOverview(context.Background(), 1, 20, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Len(t, page.Items[0].Cards, 1)
	require.Equal(t, "Claude 卡 1", page.Items[0].Cards[0].Label)
	require.NotNil(t, page.Items[0].Cards[0].BoundAccountName)
	require.Equal(t, "alice.claude@gmail.com", *page.Items[0].Cards[0].BoundAccountName)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestIssueHostingCard_RejectsSetCurrentWhenStaggerPushesIntoFuture(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	svc := &adminServiceImpl{primaryDB: db, hostingRuntime: hosting.NewRuntime(db)}
	now := time.Now().UTC().Truncate(time.Microsecond)
	eff := now.Add(-2 * time.Minute)
	exp := hosting.BeijingCalendarMonthExpiry(eff)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id FROM public\.users WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
	mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(11), int64(7), 1, "default", eff, exp, "order:1", true, int64(501)))
	mock.ExpectRollback()

	_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
		UserID:      7,
		EffectiveAt: eff,
		EvidenceRef: "order:2",
		SetCurrent:  true,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot set future or expired card as current after staggering")
	require.NoError(t, mock.ExpectationsWereMet())
}
