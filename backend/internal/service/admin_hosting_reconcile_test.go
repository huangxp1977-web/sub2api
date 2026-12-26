package service

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/stretchr/testify/require"
)

func TestAdminService_ListHostingOverview_ReturnsTenantsWithGroupAllowedCardsPendingAndSupplyCounts(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	svc := &adminServiceImpl{}
	svc.SetPrimaryDB(db)
	svc.SetHostingRuntime(hosting.NewRuntime(db))

	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FROM .*hosting_tenants`).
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
			int64(19), "alice@example.com", int64(44), "g-alice", "active",
			true, true, 2, int64(105),
			2, exp, 1,
			1, 3,
		))

	page, err := svc.ListHostingOverview(context.Background(), 1, 20, "")
	require.NoError(t, err)
	require.Equal(t, int64(1), page.Total)
	require.Equal(t, 1, page.Page)
	require.Equal(t, 20, page.PageSize)
	require.Len(t, page.Items, 1)

	it := page.Items[0]
	require.Equal(t, int64(19), it.UserID)
	require.Equal(t, "alice@example.com", it.UserEmail)
	require.NotNil(t, it.GroupID)
	require.Equal(t, int64(44), *it.GroupID)
	require.True(t, it.PortalKeyHidden)
	require.True(t, it.UserAllowed)
	require.Equal(t, 2, it.CardCount)
	require.NotNil(t, it.CurrentCardID)
	require.Equal(t, int64(105), *it.CurrentCardID)
	require.Equal(t, 1, it.PendingCount)
	require.Equal(t, 1, it.PrimaryClaudeSchedulableCount)
	require.Equal(t, 3, it.BackupSupplySchedulableCount)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAdminService_GetHostingUserDetail_ReturnsGroupSupplyAccountsCardsAndPending(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	svc := &adminServiceImpl{}
	svc.SetPrimaryDB(db)
	svc.SetHostingRuntime(hosting.NewRuntime(db))

	now := time.Now().UTC().Truncate(time.Microsecond)
	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	pendingAt := now.Add(-10 * time.Minute)

	// 1. Load user email
	mock.ExpectQuery(`SELECT email FROM public\.users WHERE id = \$1 AND deleted_at IS NULL`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{"email"}).AddRow("alice@example.com"))

	// 2. Load active hosting group via user_allowed_groups
	mock.ExpectQuery(`(?s)SELECT g\.id, g\.name, g\.status, g\.portal_key_hidden.*FROM public\.groups g`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "status", "portal_key_hidden"}).
			AddRow(int64(44), "g-alice", "active", true))

	// 3. Load bound supply accounts (safe operator fields only — NO credentials)
	mock.ExpectQuery(`(?s)SELECT a\.id, a\.name, a\.platform, a\.type, a\.priority, a\.status, a\.schedulable.*FROM public\.account_groups ag`).
		WithArgs(int64(44)).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "name", "platform", "type", "priority", "status", "schedulable",
		}).
			AddRow(int64(501), "claude-main", "anthropic", "oauth", 1, "active", true).
			AddRow(int64(502), "gpt-backup-1", "openai", "oauth", 10, "active", true))

	// 4. ListUserCards
	mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current",
		}).AddRow(int64(105), int64(19), 1, "pro", eff, exp, "ev:c105", true))
	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(105), string(hosting.Window5h), sqlmock.AnyArg()).
		WillReturnRows(emptyWin())
	mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
		WithArgs(int64(105), string(hosting.Window7d), sqlmock.AnyArg()).
		WillReturnRows(emptyWin())

	// 5. PendingSummary
	mock.ExpectQuery(`(?s)SELECT a\.usage_log_id, u\.created_at, a\.pending_reason, a\.evidence_ref.*FROM hosting\.usage_attribution`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{"usage_log_id", "created_at", "pending_reason", "evidence_ref"}).
			AddRow(int64(9001), pendingAt, "card_ambiguous", "ev:p9001"))

	detail, err := svc.GetHostingUserDetail(context.Background(), 19)
	require.NoError(t, err)
	require.Equal(t, int64(19), detail.UserID)
	require.Equal(t, "alice@example.com", detail.UserEmail)
	require.NotNil(t, detail.Group)
	require.Equal(t, int64(44), detail.Group.ID)
	require.True(t, detail.Group.UserAllowed)
	require.True(t, detail.Group.PortalKeyHidden)
	require.Len(t, detail.SupplyAccounts, 2)
	require.True(t, detail.SupplyAccounts[0].IsPrimaryClaude)
	require.False(t, detail.SupplyAccounts[1].IsPrimaryClaude)
	require.Len(t, detail.Cards, 1)
	require.Len(t, detail.Pending, 1)
	require.Equal(t, int64(9001), detail.Pending[0].UsageLogID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAdminService_ListHostingOverview_EscapesILikeAndGuardsHugePageOverflow(t *testing.T) {
	t.Run("escapes_like_wildcards", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		svc := &adminServiceImpl{}
		svc.SetPrimaryDB(db)

		mock.ExpectQuery(`(?s)ILIKE \$2 ESCAPE '\\'.*SELECT COUNT\(\*\) FROM hosting_tenants`).
			WithArgs(`a_b%c\d`, `%a\_b\%c\\d%`).
			WillReturnRows(sqlmock.NewRows([]string{"total"}).AddRow(int64(0)))

		page, err := svc.ListHostingOverview(context.Background(), 1, 20, `a_b%c\d`)
		require.NoError(t, err)
		require.Equal(t, int64(0), page.Total)
		require.Empty(t, page.Items)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("huge_page_does_not_overflow_offset", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		svc := &adminServiceImpl{}
		svc.SetPrimaryDB(db)

		mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FROM hosting_tenants`).
			WithArgs("", "%%").
			WillReturnRows(sqlmock.NewRows([]string{"total"}).AddRow(int64(5)))

		// Must short-circuit without executing a negative-OFFSET query.
		page, err := svc.ListHostingOverview(context.Background(), math.MaxInt, 20, "")
		require.NoError(t, err)
		require.Equal(t, int64(5), page.Total)
		require.Empty(t, page.Items)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
