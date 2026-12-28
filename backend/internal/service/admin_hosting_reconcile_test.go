package service

import (
	"context"
	"encoding/json"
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

	mock.ExpectQuery(`(?s)\$1 = '' AND EXISTS \(.*c\.expires_at IS NOT NULL AND c\.expires_at > NOW\(\).*SELECT COUNT\(\*\) FROM hosting_tenants`).
		WithArgs("", "%%").
		WillReturnRows(sqlmock.NewRows([]string{"total"}).AddRow(int64(1)))

	mock.ExpectQuery(`(?s)WITH hosting_tenants AS.*c\.expires_at IS NOT NULL AND c\.expires_at > NOW\(\).*COUNT\(\*\)::int AS card_count.*c\.expires_at IS NOT NULL AND c\.expires_at > NOW\(\).*c\.is_current = true.*c\.expires_at IS NOT NULL AND c\.expires_at > NOW\(\)`).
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

	// ReadAdminPortalCards for user 19 (2 active bound cards).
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
		}).
			AddRow(int64(104), int64(19), 1, "pro", eff, exp, "ev:c104", false, int64(501)).
			AddRow(int64(105), int64(19), 2, "pro", eff, exp, "ev:c105", true, int64(502)))
	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).
			AddRow(int64(501), "c104@example.com").
			AddRow(int64(502), "c105@example.com"))
	for _, cid := range []int64{104, 105} {
		mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FILTER \(WHERE w\.card_id=\$1::bigint AND w\.assigned\)`).
			WithArgs(cid, int64(19), eff, exp).
			WillReturnRows(sqlmock.NewRows([]string{"reqs", "used", "complete"}).AddRow(int64(3), 1.25, true))
		for _, kind := range []hosting.WindowKind{hosting.Window5h, hosting.Window7d} {
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
				WithArgs(cid, string(kind), sqlmock.AnyArg()).
				WillReturnRows(emptyWin())
			mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3`).
				WithArgs(cid, string(kind), sqlmock.AnyArg()).
				WillReturnRows(emptyWin())
			mock.ExpectQuery(`(?s)SELECT \$1::bigint IS NOT NULL AND EXISTS \(.*NOT w\.assigned`).
				WithArgs(cid, int64(19), eff, exp).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`(?s)SELECT EXISTS \(.*cw\.window_kind=\$5`).
				WithArgs(cid, int64(19), eff, exp, string(kind)).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
				WithArgs("hosting_quota_policy_v1").
				WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))
		}
	}
	mock.ExpectCommit()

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
	require.NotNil(t, it.Cards)
	require.Len(t, it.Cards, 2)
	require.Equal(t, 1, it.Cards[0].Ordinal)
	require.False(t, it.Cards[0].IsCurrent)
	require.Equal(t, 2, it.Cards[1].Ordinal)
	require.True(t, it.Cards[1].IsCurrent)
	require.Equal(t, hosting.PortalWindowIdleReady, it.Cards[0].FiveHour.Status)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAdminService_ListHostingOverview_SearchIncludesExpiredTenantWithZeroActiveCards(t *testing.T) {
	t.Run("search_returns_expired_only_tenant_with_empty_cards", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{}
		svc.SetPrimaryDB(db)
		svc.SetHostingRuntime(hosting.NewRuntime(db))

		mock.ExpectQuery(`(?s)\$1 <> '' AND.*EXISTS \(SELECT 1 FROM hosting\.card c WHERE c\.user_id = u\.id\).*ILIKE \$2 ESCAPE '\\'.*SELECT COUNT\(\*\) FROM hosting_tenants`).
			WithArgs("expired@example.com", "%expired@example.com%").
			WillReturnRows(sqlmock.NewRows([]string{"total"}).AddRow(int64(1)))

		mock.ExpectQuery(`(?s)WITH hosting_tenants AS`).
			WithArgs("expired@example.com", "%expired@example.com%", 20, int64(0)).
			WillReturnRows(sqlmock.NewRows([]string{
				"user_id", "user_email", "group_id", "group_name", "group_status",
				"portal_key_hidden", "user_allowed", "card_count", "current_card_id",
				"current_card_ordinal", "current_card_expires_at", "pending_count",
				"primary_claude_schedulable_count", "backup_supply_schedulable_count",
			}).AddRow(
				int64(25), "expired@example.com", int64(55), "g-expired", "active",
				true, true, 0, nil,
				nil, nil, 0,
				1, 0,
			))

		// CardCount == 0 so ReadUserPortalCards must NOT be called.
		page, err := svc.ListHostingOverview(context.Background(), 1, 20, "expired@example.com")
		require.NoError(t, err)
		require.Equal(t, int64(1), page.Total)
		require.Len(t, page.Items, 1)

		it := page.Items[0]
		require.Equal(t, int64(25), it.UserID)
		require.Equal(t, 0, it.CardCount)
		require.Nil(t, it.CurrentCardID)
		require.NotNil(t, it.Cards)
		require.Empty(t, it.Cards)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("nil_hosting_runtime_does_not_panic_and_returns_empty_cards", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{}
		svc.SetPrimaryDB(db)
		// hostingRuntime intentionally nil

		exp := time.Now().UTC().Add(10 * 24 * time.Hour)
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
				int64(19), "alice@example.com", int64(44), "g-alice", "active",
				true, true, 1, int64(105),
				1, exp, 0,
				1, 0,
			))

		page, err := svc.ListHostingOverview(context.Background(), 1, 20, "")
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.NotNil(t, page.Items[0].Cards)
		require.Empty(t, page.Items[0].Cards)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestAdminService_GetHostingUserDetail_ExcludesExpiredCards(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	svc := &adminServiceImpl{}
	svc.SetPrimaryDB(db)
	svc.SetHostingRuntime(hosting.NewRuntime(db))

	now := time.Now().UTC().Truncate(time.Microsecond)
	effOld := now.Add(-60 * 24 * time.Hour)
	expOld := now.Add(-1 * time.Hour)
	effActive := now.Add(-24 * time.Hour)
	expActive := now.Add(29 * 24 * time.Hour)

	mock.ExpectQuery(`SELECT email FROM public\.users WHERE id = \$1 AND deleted_at IS NULL`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{"email"}).AddRow("alice@example.com"))

	mock.ExpectQuery(`(?s)SELECT g\.id, g\.name, g\.status, g\.portal_key_hidden.*FROM public\.groups g`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "status", "portal_key_hidden"}).
			AddRow(int64(44), "g-alice", "active", true))

	mock.ExpectQuery(`(?s)SELECT a\.id, a\.name, a\.platform, a\.type, a\.priority, a\.status, a\.schedulable.*FROM public\.account_groups ag`).
		WithArgs(int64(44)).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "name", "platform", "type", "priority", "status", "schedulable",
		}))

	// ListUserCards returns 1 expired card + 1 active card.
	mock.ExpectQuery(`SELECT .* FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).
			AddRow(int64(104), int64(19), 1, "pro", effOld, expOld, "ev:c104", false, int64(501)).
			AddRow(int64(105), int64(19), 2, "pro", effActive, expActive, "ev:c105", true, int64(502)))
	emptyWin := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref",
		})
	}
	// ListUserCards queries current windows for each card row before returning CardState.
	for _, cid := range []int64{104, 105} {
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(cid, string(hosting.Window5h), sqlmock.AnyArg()).
			WillReturnRows(emptyWin())
		mock.ExpectQuery(`FROM hosting\.card_window\s+WHERE card_id=\$1 AND window_kind=\$2 AND starts_at<=\$3 AND ends_at>\$3`).
			WithArgs(cid, string(hosting.Window7d), sqlmock.AnyArg()).
			WillReturnRows(emptyWin())
	}

	mock.ExpectQuery(`(?s)SELECT a\.usage_log_id, u\.created_at, a\.pending_reason, a\.evidence_ref.*FROM hosting\.usage_attribution`).
		WithArgs(int64(19)).
		WillReturnRows(sqlmock.NewRows([]string{"usage_log_id", "created_at", "pending_reason", "evidence_ref"}))

	detail, err := svc.GetHostingUserDetail(context.Background(), 19)
	require.NoError(t, err)
	require.Len(t, detail.Cards, 1)
	require.Equal(t, int64(105), detail.Cards[0].Card.CardID)
	require.False(t, detail.Cards[0].Expired)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAdminService_GetHostingUserDetail_ReturnsGroupSupplyAccountsCardsAndPending(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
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
			"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id",
		}).AddRow(int64(105), int64(19), 1, "pro", eff, exp, "ev:c105", true, int64(501)))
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
		defer func() { _ = db.Close() }()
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
		defer func() { _ = db.Close() }()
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
