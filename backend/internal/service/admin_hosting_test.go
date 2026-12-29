package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

type hostingCacheInvalidatorSpy struct {
	groupIDs []int64
	userIDs  []int64
	keys     []string
}

func (s *hostingCacheInvalidatorSpy) InvalidateAuthCacheByKey(_ context.Context, key string) {
	s.keys = append(s.keys, key)
}

func (s *hostingCacheInvalidatorSpy) InvalidateAuthCacheByUserID(_ context.Context, userID int64) {
	s.userIDs = append(s.userIDs, userID)
}

func (s *hostingCacheInvalidatorSpy) InvalidateAuthCacheByGroupID(_ context.Context, groupID int64) {
	s.groupIDs = append(s.groupIDs, groupID)
}

func TestAdminHosting_IssueCard_CalculatesBeijingCalendarMonthAndOrdinal(t *testing.T) {
	t.Run("jan 31 clamps to feb 28 in Beijing time, increments ordinal, and defaults plan_code", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		userRepo := &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive}}
		svc := &adminServiceImpl{
			userRepo:       userRepo,
			hostingRuntime: hosting.NewRuntime(db),
			primaryDB:      db,
		}

		eff := time.Date(2026, 1, 31, 2, 0, 0, 0, hosting.BeijingLocation)
		wantEffUTC := eff.UTC()
		wantExpUTC := time.Date(2026, 2, 28, 2, 0, 0, 0, hosting.BeijingLocation).UTC()

		prevEff := time.Date(2025, 12, 31, 2, 0, 0, 0, hosting.BeijingLocation).UTC()
		prevExp := wantEffUTC

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}).
				AddRow(int64(11), int64(7), 1, "default", prevEff, prevExp, "order:1", true, int64(501)))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 AND ordinal=\$2`).
			WithArgs(int64(7), 2).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`INSERT INTO hosting\.card`).
			WithArgs(int64(7), 2, "default", wantEffUTC, &wantExpUTC, "order:2", int64(501)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id"}).AddRow(int64(12)))
		mock.ExpectCommit()

		card, err := svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:       7,
			EffectiveAt:  eff,
			EvidenceRef:  "  order:2  ",
			PlanCode:     "",
			SetCurrent:   false,
			ActorAdminID: 99,
		})
		require.NoError(t, err)
		require.Equal(t, int64(12), card.CardID)
		require.Equal(t, int64(7), card.UserID)
		require.Equal(t, 2, card.Ordinal)
		require.NotNil(t, card.PlanCode)
		require.Equal(t, "default", *card.PlanCode)
		require.True(t, card.EffectiveAt.Equal(wantEffUTC))
		require.NotNil(t, card.ExpiresAt)
		require.True(t, card.ExpiresAt.Equal(wantExpUTC))
		require.Equal(t, "order:2", card.EvidenceRef)
		require.False(t, card.IsCurrent)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("active card with set_current marks card current inside tx", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		userRepo := &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive}}
		svc := &adminServiceImpl{
			userRepo:       userRepo,
			hostingRuntime: hosting.NewRuntime(db),
			primaryDB:      db,
		}

		eff := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
		wantExpUTC := hosting.BeijingCalendarMonthExpiry(eff)

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}))
		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(502), "active@example.com"))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 AND ordinal=\$2`).
			WithArgs(int64(7), 1).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`INSERT INTO hosting\.card`).
			WithArgs(int64(7), 1, "default", eff, &wantExpUTC, "order:active", int64(502)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id"}).AddRow(int64(13)))
		mock.ExpectQuery(`SELECT user_id FROM hosting\.card WHERE card_id=\$1`).
			WithArgs(int64(13)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id"}).AddRow(int64(7)))
		mock.ExpectExec(`UPDATE hosting\.card SET is_current=false WHERE user_id=\$1`).
			WithArgs(int64(7)).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`UPDATE hosting\.card SET is_current=true WHERE card_id=\$1`).
			WithArgs(int64(13)).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		card, err := svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:      7,
			EffectiveAt: eff,
			EvidenceRef: "order:active",
			SetCurrent:  true,
		})
		require.NoError(t, err)
		require.True(t, card.IsCurrent)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects set_current on future or expired card before touching DB", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}
		now := time.Now().UTC()

		_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:      7,
			EffectiveAt: now.Add(24 * time.Hour),
			EvidenceRef: "order:future",
			SetCurrent:  true,
		})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "HOSTING_CARD_NOT_CURRENT_ELIGIBLE", infraerrors.Reason(err))

		_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:      7,
			EffectiveAt: now.Add(-60 * 24 * time.Hour),
			EvidenceRef: "order:expired",
			SetCurrent:  true,
		})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "HOSTING_CARD_NOT_CURRENT_ELIGIBLE", infraerrors.Reason(err))

		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("auto-generates evidence_ref when omitted or blank", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		userRepo := &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive}}
		svc := &adminServiceImpl{
			userRepo:       userRepo,
			hostingRuntime: hosting.NewRuntime(db),
			primaryDB:      db,
		}

		eff := time.Date(2026, 1, 31, 2, 0, 0, 0, hosting.BeijingLocation)
		wantEffUTC := eff.UTC()
		wantExpUTC := time.Date(2026, 2, 28, 2, 0, 0, 0, hosting.BeijingLocation).UTC()

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}))
		mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(503), "auto@example.com"))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 AND ordinal=\$2`).
			WithArgs(int64(7), 1).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`INSERT INTO hosting\.card`).
			WithArgs(int64(7), 1, "pro", wantEffUTC, &wantExpUTC, sqlmock.AnyArg(), int64(503)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id"}).AddRow(int64(14)))
		mock.ExpectCommit()

		card, err := svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:       7,
			EffectiveAt:  eff,
			EvidenceRef:  "   ",
			PlanCode:     "pro",
			SetCurrent:   false,
			ActorAdminID: 42,
		})
		require.NoError(t, err)
		require.Equal(t, int64(14), card.CardID)
		require.Regexp(t, `^manual:admin:42:\d{8}T\d{6}\.\d{6}Z$`, card.EvidenceRef)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("validation rejects invalid inputs before touching DB", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}
		now := time.Now().UTC()

		_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{UserID: 0, EffectiveAt: now, EvidenceRef: "ev"})
		require.Equal(t, 400, infraerrors.Code(err))

		_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{UserID: 7, EvidenceRef: "ev"})
		require.Equal(t, 400, infraerrors.Code(err))

		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestAdminHosting_PublishAndListPolicies(t *testing.T) {
	t.Run("publishes default plan policy and reads it back", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}
		eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		pub := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
		var stored string

		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs("hosting_quota_policy_v1").
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT transaction_timestamp\(\)`).
			WillReturnRows(sqlmock.NewRows([]string{"transaction_timestamp"}).AddRow(pub))
		mock.ExpectExec(`INSERT INTO public\.settings`).
			WithArgs("hosting_quota_policy_v1", sqlmock.AnyArg(), pub).
			WillReturnResult(sqlmock.NewResult(1, 1))

		published, err := svc.PublishHostingPolicy(context.Background(), PublishHostingPolicyInput{
			PlanCode:      "default",
			Capacity5hUSD: 30,
			Capacity7dUSD: 200,
			EffectiveAt:   eff,
			PublishedBy:   "admin@example.com",
			EvidenceRef:   "policy:default:v1",
			ActorAdminID:  1,
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), published.PolicyID)
		require.Equal(t, "default", published.PlanCode)
		require.Equal(t, 30.0, published.Capacity5hUSD)
		require.Equal(t, 200.0, published.Capacity7dUSD)
		require.Equal(t, "admin@example.com", published.PublishedBy)
		require.Equal(t, "policy:default:v1", published.EvidenceRef)

		blob, err := json.Marshal([]hosting.PolicyVersion{*published})
		require.NoError(t, err)
		stored = string(blob)

		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs("hosting_quota_policy_v1").
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(stored))

		list, err := svc.ListHostingPolicies(context.Background())
		require.NoError(t, err)
		require.Len(t, list, 1)
		require.Equal(t, "default", list[0].PlanCode)
		require.Equal(t, 30.0, list[0].Capacity5hUSD)
		require.Equal(t, 200.0, list[0].Capacity7dUSD)
		require.Equal(t, "policy:default:v1", list[0].EvidenceRef)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects non-positive capacities, non-finite values, or empty evidence_ref with 400", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}
		cases := []PublishHostingPolicyInput{
			{PlanCode: "default", Capacity5hUSD: 0, Capacity7dUSD: 200, EvidenceRef: "ev"},
			{PlanCode: "default", Capacity5hUSD: -1, Capacity7dUSD: 200, EvidenceRef: "ev"},
			{PlanCode: "default", Capacity5hUSD: 0.00000000004, Capacity7dUSD: 200, EvidenceRef: "ev"},
			{PlanCode: "default", Capacity5hUSD: 1e10, Capacity7dUSD: 200, EvidenceRef: "ev"},
			{PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 0, EvidenceRef: "ev"},
			{PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 0.00000000004, EvidenceRef: "ev"},
			{PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 1e10, EvidenceRef: "ev"},
			{PlanCode: "default", Capacity5hUSD: math.NaN(), Capacity7dUSD: 200, EvidenceRef: "ev"},
			{PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: math.Inf(1), EvidenceRef: "ev"},
			{PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200, EvidenceRef: "   "},
		}
		for _, tc := range cases {
			_, err := svc.PublishHostingPolicy(context.Background(), tc)
			require.Error(t, err)
			require.Equal(t, 400, infraerrors.Code(err))
		}
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestAdminHosting_ResolvePendingAttribution(t *testing.T) {
	eff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	nativeAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	assignedAt := time.Date(2026, 12, 10, 12, 5, 0, 0, time.UTC)

	policyBlob, err := json.Marshal([]hosting.PolicyVersion{{
		PolicyID:      1,
		PlanCode:      "default",
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff,
		PublishedAt:   eff,
		PublishedBy:   "admin",
		EvidenceRef:   "policy:default:v1",
	}})
	require.NoError(t, err)
	policyJSON := string(policyBlob)

	expectOpenWindow := func(mock sqlmock.Sqlmock, kind hosting.WindowKind, start time.Time, period time.Duration, capUSD float64, evidence string, windowID int64) {
		end := start.Add(period)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), string(kind), start).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM hosting\.card_window`).
			WithArgs(int64(12), string(kind), end, start).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs("hosting_quota_policy_v1").
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(policyJSON))
		mock.ExpectQuery(`SELECT NOT EXISTS`).
			WithArgs(int64(12), int64(7), start, sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"complete"}).AddRow(true))
		mock.ExpectQuery(`INSERT INTO hosting\.card_window`).
			WithArgs(int64(12), string(kind), start, end, capUSD, evidence).
			WillReturnRows(sqlmock.NewRows([]string{"window_id"}).AddRow(windowID))
	}

	t.Run("promotes pending attribution to assigned and opens covering 5h/7d windows", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT user_id, created_at FROM public\.usage_logs WHERE id = \$1 FOR NO KEY UPDATE`).
			WithArgs(int64(500)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).AddRow(int64(7), nativeAt))
		mock.ExpectQuery(`SELECT status, card_id, pending_reason, evidence_ref, assigned_at, usage_at FROM hosting\.usage_attribution WHERE usage_log_id = \$1 FOR UPDATE`).
			WithArgs(int64(500)).
			WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "evidence_ref", "assigned_at", "usage_at"}).
				AddRow("pending", nil, "missing_frozen_admission", "settled_usage:500", nil, nil))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current FROM hosting\.card WHERE card_id = \$1 FOR NO KEY UPDATE`).
			WithArgs(int64(12)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current"}).
				AddRow(int64(12), int64(7), 1, "default", eff, exp, "order:1", true))
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", nativeAt.Add(hosting.Period5h), nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "7d", nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "7d", nativeAt.Add(hosting.Period7d), nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`UPDATE hosting\.usage_attribution`).
			WithArgs(int64(500), int64(12), "audit:resolve:500", nativeAt).
			WillReturnRows(sqlmock.NewRows([]string{"assigned_at"}).AddRow(assignedAt))
		expectOpenWindow(mock, hosting.Window5h, nativeAt, hosting.Period5h, 30, "audit:resolve:500", 701)
		expectOpenWindow(mock, hosting.Window7d, nativeAt, hosting.Period7d, 200, "audit:resolve:500", 702)
		mock.ExpectCommit()

		res, err := svc.ResolveHostingPendingAttribution(context.Background(), ResolveHostingAttributionInput{
			UsageLogID:   500,
			CardID:       12,
			EvidenceRef:  "audit:resolve:500",
			ActorAdminID: 1,
		})
		require.NoError(t, err)
		require.Equal(t, int64(500), res.UsageLogID)
		require.Equal(t, int64(12), res.CardID)
		require.Equal(t, string(hosting.AttrAssigned), res.Status)
		require.True(t, res.UsageAt.Equal(nativeAt))
		require.True(t, res.AssignedAt.Equal(assignedAt))
		require.Equal(t, "audit:resolve:500", res.EvidenceRef)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("uses admitted_at from matching hosting_record_v1 intent across expiry and opens covering windows", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}
		admittedAt := exp.Add(-30 * time.Second).UTC()
		lateCreatedAt := exp.Add(15 * time.Second).UTC()
		intentEvidence := "hosting_record_v1/501/12/" + admittedAt.Format(time.RFC3339Nano)

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT user_id, created_at FROM public\.usage_logs WHERE id = \$1 FOR NO KEY UPDATE`).
			WithArgs(int64(501)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).AddRow(int64(7), lateCreatedAt))
		mock.ExpectQuery(`SELECT status, card_id, pending_reason, evidence_ref, assigned_at, usage_at FROM hosting\.usage_attribution WHERE usage_log_id = \$1 FOR UPDATE`).
			WithArgs(int64(501)).
			WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "evidence_ref", "assigned_at", "usage_at"}).
				AddRow("pending", nil, "recording_intent_v1", intentEvidence, nil, nil))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current FROM hosting\.card WHERE card_id = \$1 FOR NO KEY UPDATE`).
			WithArgs(int64(12)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current"}).
				AddRow(int64(12), int64(7), 1, "default", eff, exp, "order:1", false))
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", admittedAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", admittedAt.Add(hosting.Period5h), admittedAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "7d", admittedAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "7d", admittedAt.Add(hosting.Period7d), admittedAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`UPDATE hosting\.usage_attribution`).
			WithArgs(int64(501), int64(12), "audit:resolve:501", admittedAt).
			WillReturnRows(sqlmock.NewRows([]string{"assigned_at"}).AddRow(assignedAt))
		expectOpenWindow(mock, hosting.Window5h, admittedAt, hosting.Period5h, 30, "audit:resolve:501", 703)
		expectOpenWindow(mock, hosting.Window7d, admittedAt, hosting.Period7d, 200, "audit:resolve:501", 704)
		mock.ExpectCommit()

		res, err := svc.ResolveHostingPendingAttribution(context.Background(), ResolveHostingAttributionInput{
			UsageLogID:  501,
			CardID:      12,
			EvidenceRef: "audit:resolve:501",
		})
		require.NoError(t, err)
		require.True(t, res.UsageAt.Equal(admittedAt))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rolls back and returns 409 when policy missing prevents covering windows", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT user_id, created_at FROM public\.usage_logs WHERE id = \$1 FOR NO KEY UPDATE`).
			WithArgs(int64(503)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).AddRow(int64(7), nativeAt))
		mock.ExpectQuery(`SELECT status, card_id, pending_reason, evidence_ref, assigned_at, usage_at FROM hosting\.usage_attribution WHERE usage_log_id = \$1 FOR UPDATE`).
			WithArgs(int64(503)).
			WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "evidence_ref", "assigned_at", "usage_at"}).
				AddRow("pending", nil, "missing_frozen_admission", "settled_usage:503", nil, nil))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current FROM hosting\.card WHERE card_id = \$1 FOR NO KEY UPDATE`).
			WithArgs(int64(12)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current"}).
				AddRow(int64(12), int64(7), 1, "default", eff, exp, "order:1", true))
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", nativeAt.Add(hosting.Period5h), nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "7d", nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "7d", nativeAt.Add(hosting.Period7d), nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`UPDATE hosting\.usage_attribution`).
			WithArgs(int64(503), int64(12), "audit:resolve:503", nativeAt).
			WillReturnRows(sqlmock.NewRows([]string{"assigned_at"}).AddRow(assignedAt))
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", nativeAt.Add(hosting.Period5h), nativeAt).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs("hosting_quota_policy_v1").
			WillReturnError(sql.ErrNoRows)
		mock.ExpectRollback()

		_, err = svc.ResolveHostingPendingAttribution(context.Background(), ResolveHostingAttributionInput{
			UsageLogID:  503,
			CardID:      12,
			EvidenceRef: "audit:resolve:503",
		})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "HOSTING_WINDOW_COVERAGE_FAILED", infraerrors.Reason(err))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rolls back and returns 409 when unresolvable window overlap prevents alignment", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT user_id, created_at FROM public\.usage_logs WHERE id = \$1 FOR NO KEY UPDATE`).
			WithArgs(int64(504)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).AddRow(int64(7), nativeAt))
		mock.ExpectQuery(`SELECT status, card_id, pending_reason, evidence_ref, assigned_at, usage_at FROM hosting\.usage_attribution WHERE usage_log_id = \$1 FOR UPDATE`).
			WithArgs(int64(504)).
			WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "evidence_ref", "assigned_at", "usage_at"}).
				AddRow("pending", nil, "missing_frozen_admission", "settled_usage:504", nil, nil))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current FROM hosting\.card WHERE card_id = \$1 FOR NO KEY UPDATE`).
			WithArgs(int64(12)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current"}).
				AddRow(int64(12), int64(7), 1, "default", eff, exp, "order:1", true))
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", nativeAt).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`SELECT window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref FROM hosting\.card_window`).
			WithArgs(int64(12), "5h", nativeAt.Add(hosting.Period5h), nativeAt).
			WillReturnRows(sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
				AddRow(int64(900), int64(12), "5h", nativeAt.Add(time.Hour), nativeAt.Add(6*time.Hour), 30.0, "unverified", "bad"))
		mock.ExpectRollback()

		_, err = svc.ResolveHostingPendingAttribution(context.Background(), ResolveHostingAttributionInput{
			UsageLogID:  504,
			CardID:      12,
			EvidenceRef: "audit:resolve:504",
		})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "HOSTING_WINDOW_COVERAGE_FAILED", infraerrors.Reason(err))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects mismatched user, out-of-term usage, non-pending row, and conflicting intent", func(t *testing.T) {
		cases := []struct {
			name     string
			setup    func(sqlmock.Sqlmock)
			wantCode int
		}{
			{
				name: "not pending returns 409",
				setup: func(mock sqlmock.Sqlmock) {
					mock.ExpectBegin()
					mock.ExpectQuery(`SELECT user_id, created_at FROM public\.usage_logs`).
						WithArgs(int64(502)).
						WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).AddRow(int64(7), nativeAt))
					mock.ExpectQuery(`SELECT status, card_id, pending_reason, evidence_ref, assigned_at, usage_at FROM hosting\.usage_attribution`).
						WithArgs(int64(502)).
						WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "evidence_ref", "assigned_at", "usage_at"}).
							AddRow("assigned", int64(12), nil, "ev", assignedAt, nativeAt))
					mock.ExpectRollback()
				},
				wantCode: 409,
			},
			{
				name: "user mismatch returns 400",
				setup: func(mock sqlmock.Sqlmock) {
					mock.ExpectBegin()
					mock.ExpectQuery(`SELECT user_id, created_at FROM public\.usage_logs`).
						WithArgs(int64(502)).
						WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).AddRow(int64(8), nativeAt))
					mock.ExpectQuery(`SELECT status, card_id, pending_reason, evidence_ref, assigned_at, usage_at FROM hosting\.usage_attribution`).
						WithArgs(int64(502)).
						WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "evidence_ref", "assigned_at", "usage_at"}).
							AddRow("pending", nil, "missing_frozen_admission", "settled_usage:502", nil, nil))
					mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current FROM hosting\.card`).
						WithArgs(int64(12)).
						WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current"}).
							AddRow(int64(12), int64(7), 1, "default", eff, exp, "order:1", true))
					mock.ExpectRollback()
				},
				wantCode: 400,
			},
			{
				name: "outside card term returns 400",
				setup: func(mock sqlmock.Sqlmock) {
					mock.ExpectBegin()
					mock.ExpectQuery(`SELECT user_id, created_at FROM public\.usage_logs`).
						WithArgs(int64(502)).
						WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).AddRow(int64(7), exp))
					mock.ExpectQuery(`SELECT status, card_id, pending_reason, evidence_ref, assigned_at, usage_at FROM hosting\.usage_attribution`).
						WithArgs(int64(502)).
						WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "evidence_ref", "assigned_at", "usage_at"}).
							AddRow("pending", nil, "missing_frozen_admission", "settled_usage:502", nil, nil))
					mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current FROM hosting\.card`).
						WithArgs(int64(12)).
						WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current"}).
							AddRow(int64(12), int64(7), 1, "default", eff, exp, "order:1", true))
					mock.ExpectRollback()
				},
				wantCode: 400,
			},
			{
				name: "conflicting hosting_record_v1 card intent returns 409",
				setup: func(mock sqlmock.Sqlmock) {
					mock.ExpectBegin()
					mock.ExpectQuery(`SELECT user_id, created_at FROM public\.usage_logs`).
						WithArgs(int64(502)).
						WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).AddRow(int64(7), nativeAt))
					mock.ExpectQuery(`SELECT status, card_id, pending_reason, evidence_ref, assigned_at, usage_at FROM hosting\.usage_attribution`).
						WithArgs(int64(502)).
						WillReturnRows(sqlmock.NewRows([]string{"status", "card_id", "pending_reason", "evidence_ref", "assigned_at", "usage_at"}).
							AddRow("pending", nil, "recording_intent_v1", "hosting_record_v1/502/99/2026-12-10T12:00:00Z", nil, nil))
					mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current FROM hosting\.card`).
						WithArgs(int64(12)).
						WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current"}).
							AddRow(int64(12), int64(7), 1, "default", eff, exp, "order:1", true))
					mock.ExpectRollback()
				},
				wantCode: 409,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				db, mock, err := sqlmock.New()
				require.NoError(t, err)
				defer func() { _ = db.Close() }()
				svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}
				tc.setup(mock)

				_, err = svc.ResolveHostingPendingAttribution(context.Background(), ResolveHostingAttributionInput{
					UsageLogID:  502,
					CardID:      12,
					EvidenceRef: "audit:resolve:502",
				})
				require.Error(t, err)
				require.Equal(t, tc.wantCode, infraerrors.Code(err))
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})
}

func TestAdminHosting_ConvertGroupToHosting_InPlaceSuccessAndGuards(t *testing.T) {
	now := time.Now().UTC()
	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)

	t.Run("converts subscription anthropic group in place preserving portal_key_hidden and user_subscriptions", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		groupRepo := newHostingIsolationGroupRepo(&Group{
			ID:               200,
			Name:             "sub-group-1",
			Platform:         PlatformAnthropic,
			Status:           StatusActive,
			IsExclusive:      true,
			PortalKeyHidden:  true,
			SubscriptionType: SubscriptionTypeHosting,
		})
		cacheSpy := &hostingCacheInvalidatorSpy{}
		svc := &adminServiceImpl{
			groupRepo:            groupRepo,
			authCacheInvalidator: cacheSpy,
			hostingRuntime:       hosting.NewRuntime(db),
			primaryDB:            db,
		}

		// Lock order MUST be: groups (FOR UPDATE) -> users (ORDER BY id FOR UPDATE).
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id, platform, status, subscription_type FROM groups WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(200)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "platform", "status", "subscription_type"}).
				AddRow(int64(200), PlatformAnthropic, StatusActive, SubscriptionTypeSubscription))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM groups\s+WHERE deleted_at IS NULL\s+AND id <> \$1\s+AND \(fallback_group_id = \$1 OR fallback_group_id_on_invalid_request = \$1\)\s*\)`).
			WithArgs(int64(200)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT id FROM users.*WHERE.*ORDER BY id\s+FOR UPDATE`).
			WithArgs(int64(7), int64(200)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)).AddRow(int64(15)))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}).
				AddRow(int64(12), int64(7), 1, "default", eff, exp, "order:1", true, nil))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM user_allowed_groups uag\s+JOIN groups g ON g\.id = uag\.group_id\s+WHERE uag\.user_id = ANY\(\$1\)\s+AND uag\.group_id <> \$2\s+AND g\.deleted_at IS NULL\s+AND g\.status = \$3\s+AND g\.subscription_type = \$4\s*\)`).
			WithArgs(pq.Array([]int64{7, 15}), int64(200), StatusActive, SubscriptionTypeHosting).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec(`(?s)UPDATE groups\s+SET subscription_type = \$2,\s+is_exclusive = true,\s+daily_limit_usd = NULL,\s+weekly_limit_usd = NULL,\s+monthly_limit_usd = NULL,\s+fallback_group_id = NULL,\s+fallback_group_id_on_invalid_request = NULL,\s+peak_rate_enabled = false,\s+peak_start = '',\s+peak_end = '',\s+peak_rate_multiplier = 1\.0,\s+updated_at = transaction_timestamp\(\)\s+WHERE id = \$1 AND deleted_at IS NULL`).
			WithArgs(int64(200), SubscriptionTypeHosting).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`(?s)INSERT INTO user_allowed_groups \(user_id, group_id\)\s+VALUES \(\$1, \$2\)\s+ON CONFLICT \(user_id, group_id\) DO NOTHING`).
			WithArgs(int64(7), int64(200)).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		res, err := svc.ConvertGroupToHosting(context.Background(), 200, ConvertGroupToHostingInput{
			UserID:       7,
			ActorAdminID: 1,
		})
		require.NoError(t, err)
		require.True(t, res.SubscriptionPreserved)
		require.Equal(t, int64(7), res.UserID)
		require.NotNil(t, res.Group)
		require.Equal(t, SubscriptionTypeHosting, res.Group.SubscriptionType)
		require.True(t, res.Group.IsExclusive)
		require.True(t, res.Group.PortalKeyHidden)
		require.Nil(t, res.Group.DailyLimitUSD)
		require.Nil(t, res.Group.WeeklyLimitUSD)
		require.Nil(t, res.Group.MonthlyLimitUSD)
		require.Equal(t, []int64{200}, cacheSpy.groupIDs)
		require.Equal(t, []int64{7}, cacheSpy.userIDs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects non-anthropic group without mutating DB", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		cacheSpy := &hostingCacheInvalidatorSpy{}
		svc := &adminServiceImpl{authCacheInvalidator: cacheSpy, hostingRuntime: hosting.NewRuntime(db), primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id, platform, status, subscription_type FROM groups WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(201)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "platform", "status", "subscription_type"}).
				AddRow(int64(201), PlatformOpenAI, StatusActive, SubscriptionTypeSubscription))
		mock.ExpectRollback()

		_, err = svc.ConvertGroupToHosting(context.Background(), 201, ConvertGroupToHostingInput{UserID: 7})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "HOSTING_GROUP_PLATFORM_INVALID", infraerrors.Reason(err))
		require.Empty(t, cacheSpy.groupIDs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects group referenced as fallback target without mutating DB", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		cacheSpy := &hostingCacheInvalidatorSpy{}
		svc := &adminServiceImpl{authCacheInvalidator: cacheSpy, hostingRuntime: hosting.NewRuntime(db), primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id, platform, status, subscription_type FROM groups WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(205)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "platform", "status", "subscription_type"}).
				AddRow(int64(205), PlatformAnthropic, StatusActive, SubscriptionTypeSubscription))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM groups\s+WHERE deleted_at IS NULL\s+AND id <> \$1\s+AND \(fallback_group_id = \$1 OR fallback_group_id_on_invalid_request = \$1\)\s*\)`).
			WithArgs(int64(205)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectRollback()

		_, err = svc.ConvertGroupToHosting(context.Background(), 205, ConvertGroupToHostingInput{UserID: 7})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "GROUP_REFERENCED_AS_FALLBACK", infraerrors.Reason(err))
		require.Empty(t, cacheSpy.groupIDs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects user without valid hosting card without mutating DB", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		cacheSpy := &hostingCacheInvalidatorSpy{}
		svc := &adminServiceImpl{authCacheInvalidator: cacheSpy, hostingRuntime: hosting.NewRuntime(db), primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id, platform, status, subscription_type FROM groups WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(202)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "platform", "status", "subscription_type"}).
				AddRow(int64(202), PlatformAnthropic, StatusActive, SubscriptionTypeSubscription))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM groups\s+WHERE deleted_at IS NULL\s+AND id <> \$1\s+AND \(fallback_group_id = \$1 OR fallback_group_id_on_invalid_request = \$1\)\s*\)`).
			WithArgs(int64(202)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT id FROM users.*ORDER BY id\s+FOR UPDATE`).
			WithArgs(int64(7), int64(202)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}).
				AddRow(int64(12), int64(7), 1, "default", now.Add(-60*24*time.Hour), now.Add(-30*24*time.Hour), "expired:1", false, nil))
		mock.ExpectRollback()

		_, err = svc.ConvertGroupToHosting(context.Background(), 202, ConvertGroupToHostingInput{UserID: 7})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "HOSTING_VALID_CARD_REQUIRED", infraerrors.Reason(err))
		require.Empty(t, cacheSpy.groupIDs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects when target or existing allowed user already has another active hosting group", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		cacheSpy := &hostingCacheInvalidatorSpy{}
		svc := &adminServiceImpl{authCacheInvalidator: cacheSpy, hostingRuntime: hosting.NewRuntime(db), primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id, platform, status, subscription_type FROM groups WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(203)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "platform", "status", "subscription_type"}).
				AddRow(int64(203), PlatformAnthropic, StatusActive, SubscriptionTypeSubscription))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM groups\s+WHERE deleted_at IS NULL\s+AND id <> \$1\s+AND \(fallback_group_id = \$1 OR fallback_group_id_on_invalid_request = \$1\)\s*\)`).
			WithArgs(int64(203)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT id FROM users.*ORDER BY id\s+FOR UPDATE`).
			WithArgs(int64(7), int64(203)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}).
				AddRow(int64(12), int64(7), 1, "default", eff, exp, "order:1", true, nil))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM user_allowed_groups uag`).
			WithArgs(pq.Array([]int64{7}), int64(203), StatusActive, SubscriptionTypeHosting).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectRollback()

		_, err = svc.ConvertGroupToHosting(context.Background(), 203, ConvertGroupToHostingInput{UserID: 7})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "USER_HOSTING_GROUP_LIMIT_EXCEEDED", infraerrors.Reason(err))
		require.Empty(t, cacheSpy.groupIDs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects standard or already-hosting group without mutating DB", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			subType  string
			wantCode int
			wantErr  string
		}{
			{name: "standard", subType: SubscriptionTypeStandard, wantCode: 400, wantErr: "GROUP_NOT_SUBSCRIPTION"},
			{name: "already hosting", subType: SubscriptionTypeHosting, wantCode: 409, wantErr: "GROUP_ALREADY_HOSTING"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db, mock, err := sqlmock.New()
				require.NoError(t, err)
				defer func() { _ = db.Close() }()
				svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}
				mock.ExpectBegin()
				mock.ExpectQuery(`SELECT id, platform, status, subscription_type FROM groups WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
					WithArgs(int64(204)).
					WillReturnRows(sqlmock.NewRows([]string{"id", "platform", "status", "subscription_type"}).
						AddRow(int64(204), PlatformAnthropic, StatusActive, tc.subType))
				mock.ExpectRollback()

				_, err = svc.ConvertGroupToHosting(context.Background(), 204, ConvertGroupToHostingInput{UserID: 7})
				require.Error(t, err)
				require.Equal(t, tc.wantCode, infraerrors.Code(err))
				require.Equal(t, tc.wantErr, infraerrors.Reason(err))
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})
}

func TestAdminUser_RejectsMultipleActiveHostingGroups(t *testing.T) {
	hosting1 := &Group{ID: 101, Name: "h1", Platform: PlatformAnthropic, Status: StatusActive, IsExclusive: true, SubscriptionType: SubscriptionTypeHosting}
	hosting2 := &Group{ID: 102, Name: "h2", Platform: PlatformAnthropic, Status: StatusActive, IsExclusive: true, SubscriptionType: SubscriptionTypeHosting}
	disabledHosting := &Group{ID: 103, Name: "h3", Platform: PlatformAnthropic, Status: StatusDisabled, IsExclusive: true, SubscriptionType: SubscriptionTypeHosting}

	groupRepo := newHostingIsolationGroupRepo(hosting1, hosting2, disabledHosting)
	userRepo := &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive, AllowedGroups: []int64{101}}}
	svc := &adminServiceImpl{groupRepo: groupRepo, userRepo: userRepo}

	t.Run("CreateUser rejects two active hosting groups", func(t *testing.T) {
		_, err := svc.CreateUser(context.Background(), &CreateUserInput{
			Email:         "u@example.com",
			Password:      "secret123",
			AllowedGroups: []int64{101, 102},
		})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "USER_HOSTING_GROUP_LIMIT_EXCEEDED", infraerrors.Reason(err))
	})

	t.Run("UpdateUser rejects two active hosting groups", func(t *testing.T) {
		groups := []int64{101, 102}
		_, err := svc.UpdateUser(context.Background(), 7, &UpdateUserInput{
			AllowedGroups: &groups,
		})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "USER_HOSTING_GROUP_LIMIT_EXCEEDED", infraerrors.Reason(err))
	})

	t.Run("ensureAtMostOneActiveHostingGroup allows duplicates and disabled hosting group", func(t *testing.T) {
		err := svc.ensureAtMostOneActiveHostingGroup(context.Background(), []int64{101, 101, 103})
		require.NoError(t, err)
	})
}

func TestAdminGroup_UpdateGroup_HostingTransitionGuards(t *testing.T) {
	t.Run("rejects subscription to hosting directly with 400", func(t *testing.T) {
		subGroup := &Group{
			ID:               301,
			Name:             "sub-group",
			Platform:         PlatformAnthropic,
			Status:           StatusActive,
			RateMultiplier:   1,
			SubscriptionType: SubscriptionTypeSubscription,
		}
		repo := newHostingIsolationGroupRepo(subGroup)
		svc := &adminServiceImpl{groupRepo: repo}

		_, err := svc.UpdateGroup(context.Background(), subGroup.ID, &UpdateGroupInput{
			SubscriptionType: SubscriptionTypeHosting,
		})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "HOSTING_CONVERSION_REQUIRED", infraerrors.Reason(err))
		require.Nil(t, repo.updated)
	})

	t.Run("rejects standard to hosting when referenced as fallback with 409", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		stdGroup := &Group{
			ID:               302,
			Name:             "std-group",
			Platform:         PlatformAnthropic,
			Status:           StatusActive,
			RateMultiplier:   1,
			SubscriptionType: SubscriptionTypeStandard,
		}
		repo := newHostingIsolationGroupRepo(stdGroup)
		svc := &adminServiceImpl{groupRepo: repo, primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id, status, subscription_type FROM groups WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(302)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subscription_type"}).
				AddRow(int64(302), StatusActive, SubscriptionTypeStandard))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM groups\s+WHERE deleted_at IS NULL\s+AND id <> \$1\s+AND \(fallback_group_id = \$1 OR fallback_group_id_on_invalid_request = \$1\)\s*\)`).
			WithArgs(int64(302)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectRollback()

		_, err = svc.UpdateGroup(context.Background(), stdGroup.ID, &UpdateGroupInput{
			SubscriptionType: SubscriptionTypeHosting,
		})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "GROUP_REFERENCED_AS_FALLBACK", infraerrors.Reason(err))
		require.Nil(t, repo.updated)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects inactive to active hosting group when a holder already has another active hosting group", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		inactiveHosting := &Group{
			ID:               303,
			Name:             "hosting-inactive",
			Platform:         PlatformAnthropic,
			Status:           StatusDisabled,
			RateMultiplier:   1,
			IsExclusive:      true,
			SubscriptionType: SubscriptionTypeHosting,
		}
		repo := newHostingIsolationGroupRepo(inactiveHosting)
		svc := &adminServiceImpl{groupRepo: repo, primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id, status, subscription_type FROM groups WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(303)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subscription_type"}).
				AddRow(int64(303), StatusDisabled, SubscriptionTypeHosting))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM groups\s+WHERE deleted_at IS NULL\s+AND id <> \$1\s+AND \(fallback_group_id = \$1 OR fallback_group_id_on_invalid_request = \$1\)\s*\)`).
			WithArgs(int64(303)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT id FROM users\s+WHERE id IN \(SELECT user_id FROM user_allowed_groups WHERE group_id = \$1\)\s+AND deleted_at IS NULL\s+ORDER BY id\s+FOR UPDATE`).
			WithArgs(int64(303)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)).AddRow(int64(15)))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM user_allowed_groups uag\s+JOIN groups g ON g\.id = uag\.group_id\s+WHERE uag\.user_id = ANY\(\$1\)\s+AND uag\.group_id <> \$2\s+AND g\.deleted_at IS NULL\s+AND g\.status = \$3\s+AND g\.subscription_type = \$4\s*\)`).
			WithArgs(pq.Array([]int64{7, 15}), int64(303), StatusActive, SubscriptionTypeHosting).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectRollback()

		_, err = svc.UpdateGroup(context.Background(), inactiveHosting.ID, &UpdateGroupInput{
			Status: StatusActive,
		})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "USER_HOSTING_GROUP_LIMIT_EXCEEDED", infraerrors.Reason(err))
		require.Nil(t, repo.updated)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("allows standard to hosting activation when guards pass and clears peak rate fields", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		stdGroup := &Group{
			ID:                 304,
			Name:               "std-to-hosting",
			Platform:           PlatformAnthropic,
			Status:             StatusActive,
			RateMultiplier:     1,
			SubscriptionType:   SubscriptionTypeStandard,
			PeakRateEnabled:    true,
			PeakStart:          "09:00",
			PeakEnd:            "18:00",
			PeakRateMultiplier: 2.0,
		}
		repo := newHostingIsolationGroupRepo(stdGroup)
		svc := &adminServiceImpl{groupRepo: repo, primaryDB: db}

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT id, status, subscription_type FROM groups WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(304)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subscription_type"}).
				AddRow(int64(304), StatusActive, SubscriptionTypeStandard))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM groups\s+WHERE deleted_at IS NULL\s+AND id <> \$1\s+AND \(fallback_group_id = \$1 OR fallback_group_id_on_invalid_request = \$1\)\s*\)`).
			WithArgs(int64(304)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)SELECT id FROM users\s+WHERE id IN \(SELECT user_id FROM user_allowed_groups WHERE group_id = \$1\)\s+AND deleted_at IS NULL\s+ORDER BY id\s+FOR UPDATE`).
			WithArgs(int64(304)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM user_allowed_groups uag\s+JOIN groups g ON g\.id = uag\.group_id\s+WHERE uag\.user_id = ANY\(\$1\)\s+AND uag\.group_id <> \$2\s+AND g\.deleted_at IS NULL\s+AND g\.status = \$3\s+AND g\.subscription_type = \$4\s*\)`).
			WithArgs(pq.Array([]int64{7}), int64(304), StatusActive, SubscriptionTypeHosting).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectCommit()

		updated, err := svc.UpdateGroup(context.Background(), stdGroup.ID, &UpdateGroupInput{
			SubscriptionType: SubscriptionTypeHosting,
		})
		require.NoError(t, err)
		require.True(t, updated.IsHostingType())
		require.True(t, updated.IsExclusive)
		require.False(t, updated.PeakRateEnabled)
		require.Empty(t, updated.PeakStart)
		require.Empty(t, updated.PeakEnd)
		require.Equal(t, 1.0, updated.PeakRateMultiplier)
		require.NotNil(t, repo.updated)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestAdminService_IssueHostingCard_InvalidModesAndCrossFields(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	svc := &adminServiceImpl{hostingRuntime: hosting.NewRuntime(db), primaryDB: db}
	now := time.Now().UTC()
	boundID := int64(501)
	zeroID := int64(0)

	// Unknown mode
	_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
		UserID:      7,
		EffectiveAt: now,
		Mode:        "unknown",
	})
	require.Equal(t, 400, infraerrors.Code(err))
	require.Equal(t, "INVALID_ISSUE_MODE", infraerrors.Reason(err))

	// add_seat must not pass bound_account_id
	_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
		UserID:         7,
		EffectiveAt:    now,
		Mode:           IssueHostingCardModeAddSeat,
		BoundAccountID: &boundID,
	})
	require.Equal(t, 400, infraerrors.Code(err))

	// add_seat placeholder_name > 100 chars
	_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
		UserID:          7,
		EffectiveAt:     now,
		Mode:            IssueHostingCardModeAddSeat,
		PlaceholderName: strings.Repeat("a", 101),
	})
	require.Equal(t, 400, infraerrors.Code(err))

	// add_seat placeholder_name with control char
	_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
		UserID:          7,
		EffectiveAt:     now,
		Mode:            IssueHostingCardModeAddSeat,
		PlaceholderName: "bad\nname@gmail.com",
	})
	require.Equal(t, 400, infraerrors.Code(err))

	// renew missing bound_account_id
	_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
		UserID:      7,
		EffectiveAt: now,
		Mode:        IssueHostingCardModeRenew,
	})
	require.Equal(t, 400, infraerrors.Code(err))
	require.Equal(t, "BOUND_ACCOUNT_REQUIRED", infraerrors.Reason(err))

	// renew non-positive bound_account_id
	_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
		UserID:         7,
		EffectiveAt:    now,
		Mode:           IssueHostingCardModeRenew,
		BoundAccountID: &zeroID,
	})
	require.Equal(t, 400, infraerrors.Code(err))
	require.Equal(t, "BOUND_ACCOUNT_REQUIRED", infraerrors.Reason(err))

	// renew with placeholder_name
	_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
		UserID:          7,
		EffectiveAt:     now,
		Mode:            IssueHostingCardModeRenew,
		BoundAccountID:  &boundID,
		PlaceholderName: "alex@gmail.com",
	})
	require.Equal(t, 400, infraerrors.Code(err))

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAdminService_IssueHostingCard_AddSeat_ManualAndAutoPlaceholder(t *testing.T) {
	t.Run("manual placeholder creates disabled Pro account, binds to active hosting group, and issues 1 card", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{
			userRepo:       &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive}},
			hostingRuntime: hosting.NewRuntime(db),
			primaryDB:      db,
		}
		eff := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
		wantExp := hosting.BeijingCalendarMonthExpiry(eff)

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`(?s)SELECT g\.id\s+FROM public\.groups g\s+JOIN public\.user_allowed_groups uag`).
			WithArgs(int64(7), SubscriptionTypeHosting, StatusActive).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(88)))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM public\.accounts WHERE lower\(name\) = lower\(\$1\) AND deleted_at IS NULL\s*\)`).
			WithArgs("Custom.Seat01@gmail.com").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)INSERT INTO public\.accounts.*VALUES.*RETURNING id`).
			WithArgs("Custom.Seat01@gmail.com", PlatformAnthropic, AccountTypeOAuth, `{"placeholder":true,"plan_type":"pro"}`, `{}`, 10, 1, StatusActive, false).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(901)))
		mock.ExpectExec(`(?s)INSERT INTO public\.account_groups \(account_id, group_id, priority\)\s+VALUES \(\$1, \$2, 1\)`).
			WithArgs(int64(901), int64(88)).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 AND ordinal=\$2`).
			WithArgs(int64(7), 1).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`INSERT INTO hosting\.card`).
			WithArgs(int64(7), 1, "pro", eff, &wantExp, sqlmock.AnyArg(), int64(901)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id"}).AddRow(int64(55)))
		mock.ExpectCommit()

		card, err := svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:          7,
			EffectiveAt:     eff,
			PlanCode:        "pro",
			Mode:            IssueHostingCardModeAddSeat,
			PlaceholderName: "  Custom.Seat01@gmail.com  ",
			ActorAdminID:    42,
		})
		require.NoError(t, err)
		require.Equal(t, int64(55), card.CardID)
		require.NotNil(t, card.BoundAccountID)
		require.Equal(t, int64(901), *card.BoundAccountID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("duplicate manual placeholder name (case-insensitive) returns 409", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{
			userRepo:       &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive}},
			hostingRuntime: hosting.NewRuntime(db),
			primaryDB:      db,
		}
		eff := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`(?s)SELECT g\.id\s+FROM public\.groups g\s+JOIN public\.user_allowed_groups uag`).
			WithArgs(int64(7), SubscriptionTypeHosting, StatusActive).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(88)))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM public\.accounts WHERE lower\(name\) = lower\(\$1\) AND deleted_at IS NULL\s*\)`).
			WithArgs("Alex.Smith123@gmail.com").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectRollback()

		_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:          7,
			EffectiveAt:     eff,
			Mode:            IssueHostingCardModeAddSeat,
			PlaceholderName: "Alex.Smith123@gmail.com",
		})
		require.Error(t, err)
		require.Equal(t, 409, infraerrors.Code(err))
		require.Equal(t, "PLACEHOLDER_ACCOUNT_EXISTS", infraerrors.Reason(err))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("blank placeholder name auto-generates natural gmail and rejects missing hosting group", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{
			userRepo:       &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive}},
			hostingRuntime: hosting.NewRuntime(db),
			primaryDB:      db,
		}
		eff := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`(?s)SELECT g\.id\s+FROM public\.groups g\s+JOIN public\.user_allowed_groups uag`).
			WithArgs(int64(7), SubscriptionTypeHosting, StatusActive).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectRollback()

		_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:      7,
			EffectiveAt: eff,
			Mode:        IssueHostingCardModeAddSeat,
		})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "HOSTING_GROUP_REQUIRED", infraerrors.Reason(err))
		require.NoError(t, mock.ExpectationsWereMet())

		// Also verify generated email pattern directly.
		gen, genErr := generateNaturalPlaceholderEmail()
		require.NoError(t, genErr)
		require.Regexp(t, `^[a-z]+\.?[a-z]+[0-9]{2,4}@gmail\.com$`, gen)
	})

	t.Run("blank placeholder name retries on collision and commits generated seat and 1 card", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{
			userRepo:       &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive}},
			hostingRuntime: hosting.NewRuntime(db),
			primaryDB:      db,
		}
		eff := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
		wantExp := hosting.BeijingCalendarMonthExpiry(eff)

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`(?s)SELECT g\.id\s+FROM public\.groups g\s+JOIN public\.user_allowed_groups uag`).
			WithArgs(int64(7), SubscriptionTypeHosting, StatusActive).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(88)))
		// First generated candidate collides, second succeeds.
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM public\.accounts WHERE lower\(name\) = lower\(\$1\) AND deleted_at IS NULL\s*\)`).
			WithArgs(sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1 FROM public\.accounts WHERE lower\(name\) = lower\(\$1\) AND deleted_at IS NULL\s*\)`).
			WithArgs(sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery(`(?s)INSERT INTO public\.accounts.*VALUES.*RETURNING id`).
			WithArgs(sqlmock.AnyArg(), PlatformAnthropic, AccountTypeOAuth, `{"placeholder":true,"plan_type":"pro"}`, `{}`, 10, 1, StatusActive, false).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(902)))
		mock.ExpectExec(`(?s)INSERT INTO public\.account_groups \(account_id, group_id, priority\)\s+VALUES \(\$1, \$2, 1\)`).
			WithArgs(int64(902), int64(88)).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 AND ordinal=\$2`).
			WithArgs(int64(7), 1).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`INSERT INTO hosting\.card`).
			WithArgs(int64(7), 1, "pro", eff, &wantExp, sqlmock.AnyArg(), int64(902)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id"}).AddRow(int64(56)))
		mock.ExpectCommit()

		card, err := svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:       7,
			EffectiveAt:  eff,
			PlanCode:     "pro",
			Mode:         IssueHostingCardModeAddSeat,
			ActorAdminID: 42,
		})
		require.NoError(t, err)
		require.Equal(t, int64(56), card.CardID)
		require.NotNil(t, card.BoundAccountID)
		require.Equal(t, int64(902), *card.BoundAccountID)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestAdminService_IssueHostingCard_Renew_ValidatesActiveHostingGroupMembership(t *testing.T) {
	t.Run("renews existing native Claude account in user's active hosting group", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{
			userRepo:       &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive}},
			hostingRuntime: hosting.NewRuntime(db),
			primaryDB:      db,
		}
		eff := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		wantExp := hosting.BeijingCalendarMonthExpiry(eff)
		boundID := int64(502)

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1\s+FROM public\.accounts a\s+JOIN public\.account_groups ag`).
			WithArgs(int64(502), int64(7), SubscriptionTypeHosting, StatusActive, PlatformAnthropic, AccountTypeOAuth, AccountTypeSetupToken).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal, card_id`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}))
		mock.ExpectQuery(`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id FROM hosting\.card WHERE user_id=\$1 AND ordinal=\$2`).
			WithArgs(int64(7), 1).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(`INSERT INTO hosting\.card`).
			WithArgs(int64(7), 1, "pro", eff, &wantExp, sqlmock.AnyArg(), int64(502)).
			WillReturnRows(sqlmock.NewRows([]string{"card_id"}).AddRow(int64(66)))
		mock.ExpectCommit()

		card, err := svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:         7,
			EffectiveAt:    eff,
			PlanCode:       "pro",
			Mode:           IssueHostingCardModeRenew,
			BoundAccountID: &boundID,
			ActorAdminID:   42,
		})
		require.NoError(t, err)
		require.Equal(t, int64(66), card.CardID)
		require.NotNil(t, card.BoundAccountID)
		require.Equal(t, int64(502), *card.BoundAccountID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects account not in user's active hosting group", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		svc := &adminServiceImpl{
			userRepo:       &hostingIsolationUserRepo{user: &User{ID: 7, Status: StatusActive}},
			hostingRuntime: hosting.NewRuntime(db),
			primaryDB:      db,
		}
		eff := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		boundID := int64(999)

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`(?s)SELECT EXISTS \(\s*SELECT 1\s+FROM public\.accounts a\s+JOIN public\.account_groups ag`).
			WithArgs(int64(999), int64(7), SubscriptionTypeHosting, StatusActive, PlatformAnthropic, AccountTypeOAuth, AccountTypeSetupToken).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectRollback()

		_, err = svc.IssueHostingCard(context.Background(), IssueHostingCardInput{
			UserID:         7,
			EffectiveAt:    eff,
			Mode:           IssueHostingCardModeRenew,
			BoundAccountID: &boundID,
		})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "BOUND_ACCOUNT_NOT_IN_HOSTING_GROUP", infraerrors.Reason(err))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
