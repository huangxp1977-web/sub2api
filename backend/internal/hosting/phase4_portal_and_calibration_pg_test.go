package hosting_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

const phase4PublicSchemaExtrasSQL = `
ALTER TABLE public.groups
	ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'active',
	ADD COLUMN IF NOT EXISTS portal_key_hidden BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE public.accounts
	ADD COLUMN IF NOT EXISTS type TEXT NOT NULL DEFAULT 'oauth',
	ADD COLUMN IF NOT EXISTS priority INT NOT NULL DEFAULT 1,
	ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'active',
	ADD COLUMN IF NOT EXISTS schedulable BOOLEAN NOT NULL DEFAULT TRUE,
	ADD COLUMN IF NOT EXISTS credentials JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE IF NOT EXISTS public.user_allowed_groups (
	user_id BIGINT NOT NULL REFERENCES public.users(id),
	group_id BIGINT NOT NULL REFERENCES public.groups(id),
	PRIMARY KEY (user_id, group_id)
);

CREATE TABLE IF NOT EXISTS public.account_groups (
	account_id BIGINT NOT NULL REFERENCES public.accounts(id),
	group_id BIGINT NOT NULL REFERENCES public.groups(id),
	PRIMARY KEY (account_id, group_id)
);
`

func readMigration257SQL(t *testing.T) string {
	t.Helper()
	raw, err := migrations.FS.ReadFile("257_hosting_official_usage_samples.sql")
	require.NoError(t, err)
	return string(raw)
}

func bootstrapPhase4TempDB(t *testing.T, suffix string) (*sql.DB, *hosting.Runtime, time.Time) {
	t.Helper()
	db, rt, now := bootstrapPhase2TempDB(t, suffix)
	_, err := db.Exec(phase4PublicSchemaExtrasSQL)
	require.NoError(t, err)
	_, err = db.Exec(readMigration257SQL(t))
	require.NoError(t, err)
	return db, rt, now
}

func TestPhase4PG_Migration257FreshDBAndIdempotent(t *testing.T) {
	db, _ := createTempPhase2DB(t, "p4_m257_fresh")
	migSQL := readMigration257SQL(t)

	// Fresh DB with zero prior hosting schema: must succeed twice (idempotent).
	_, err := db.Exec(migSQL)
	require.NoError(t, err)
	_, err = db.Exec(migSQL)
	require.NoError(t, err)

	var exists bool
	require.NoError(t, db.QueryRow(`SELECT to_regclass('hosting.official_usage_sample') IS NOT NULL`).Scan(&exists))
	require.True(t, exists)
}

func TestPhase4PG_PortalCardsReadOnlyTxMaskingAndCumulativeHonesty(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase4TempDB(t, "p4_portal")

	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	plan := "pro"
	_, err := rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedBy: "admin", EvidenceRef: "policy:p4:portal",
	})
	require.NoError(t, err)

	// Case A: Single active card + 1 exclusive native Claude OAuth account + 1 backup GPT account
	userSingle := seedPhase2User(t, ctx, db, "single-portal@example.com", 0)
	groupSingle := seedPhase2Group(t, ctx, db, "internal-hosting-single", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keySingle := seedPhase2APIKey(t, ctx, db, userSingle, groupSingle)
	_, err = db.ExecContext(ctx, `INSERT INTO public.user_allowed_groups (user_id, group_id) VALUES ($1, $2)`, userSingle, groupSingle)
	require.NoError(t, err)

	var claudeAcctID, gptAcctID int64
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO public.accounts (name, platform, type, priority, status, schedulable, credentials)
		 VALUES ('claude-primary', 'anthropic', 'oauth', 1, 'active', true, '{"email_address":"alice.claude@example.com"}'::jsonb)
		 RETURNING id`).Scan(&claudeAcctID))
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO public.accounts (name, platform, type, priority, status, schedulable, credentials)
		 VALUES ('gpt-backup-secret', 'openai', 'oauth', 10, 'active', true, '{"email_address":"gpt.backup@example.com"}'::jsonb)
		 RETURNING id`).Scan(&gptAcctID))
	_, err = db.ExecContext(ctx,
		`INSERT INTO public.account_groups (account_id, group_id) VALUES ($1, $3), ($2, $3)`,
		claudeAcctID, gptAcctID, groupSingle)
	require.NoError(t, err)

	cardSingle, err := rt.CreateCard(ctx, hosting.Card{
		UserID: userSingle, Ordinal: 1, PlanCode: &plan,
		EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p4:single:c1",
	})
	require.NoError(t, err)

	admitted := now.Add(-15 * time.Minute)
	frozen, adm, err := rt.SelectRequestAdmission(ctx, userSingle, admitted)
	require.NoError(t, err)
	require.True(t, adm.Allowed)
	logID := seedPhase2UsageLog(t, ctx, db, userSingle, keySingle, gptAcctID, &groupSingle, nil, service.BillingTypeHosting, "req-p4-single-1", 6.0, admitted.Add(time.Second))
	settlePhase2HostingLog(t, ctx, db, hosting.RequestWindowScope{UserID: userSingle, GroupID: groupSingle}, logID, frozen)

	// Case B: Two active cards -> MaskedClaudeID MUST be nil on both cards
	userMulti := seedPhase2User(t, ctx, db, "multi-portal@example.com", 0)
	groupMulti := seedPhase2Group(t, ctx, db, "internal-hosting-multi", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	_, err = db.ExecContext(ctx, `INSERT INTO public.user_allowed_groups (user_id, group_id) VALUES ($1, $2)`, userMulti, groupMulti)
	require.NoError(t, err)
	var multiClaudeID int64
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO public.accounts (name, platform, type, priority, status, schedulable, credentials)
		 VALUES ('claude-multi', 'anthropic', 'oauth', 1, 'active', true, '{"email_address":"multi@example.com"}'::jsonb)
		 RETURNING id`).Scan(&multiClaudeID))
	_, err = db.ExecContext(ctx, `INSERT INTO public.account_groups (account_id, group_id) VALUES ($1, $2)`, multiClaudeID, groupMulti)
	require.NoError(t, err)
	_, err = rt.CreateCard(ctx, hosting.Card{UserID: userMulti, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p4:m1"})
	require.NoError(t, err)
	_, err = rt.CreateCard(ctx, hosting.Card{UserID: userMulti, Ordinal: 2, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p4:m2"})
	require.NoError(t, err)

	// Case C: Pending attribution -> cumulative nil, has_pending true, window unknown
	userPending := seedPhase2User(t, ctx, db, "pending-portal@example.com", 0)
	groupPending := seedPhase2Group(t, ctx, db, "internal-hosting-pending", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keyPending := seedPhase2APIKey(t, ctx, db, userPending, groupPending)
	_, err = rt.CreateCard(ctx, hosting.Card{UserID: userPending, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p4:p1"})
	require.NoError(t, err)
	pLog := seedPhase2UsageLog(t, ctx, db, userPending, keyPending, claudeAcctID, &groupPending, nil, service.BillingTypeHosting, "req-p4-pending", 4.0, now.Add(-30*time.Minute))
	_, err = db.ExecContext(ctx,
		`INSERT INTO hosting.usage_attribution (usage_log_id, status, pending_reason, evidence_ref) VALUES ($1, 'pending', 'card_ambiguous', 'ev:p4:pend')`,
		pLog)
	require.NoError(t, err)

	// Run all portal reads inside a strict PostgreSQL READ ONLY transaction.
	roTx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = roTx.Rollback() }()
	roRT := hosting.NewRuntime(roTx)

	cardsSingle, err := roRT.ReadUserPortalCards(ctx, userSingle, now)
	require.NoError(t, err)
	require.Len(t, cardsSingle, 1)
	require.Equal(t, hosting.T3OpaqueCardID(cardSingle.CardID), cardsSingle[0].ID)
	require.NotNil(t, cardsSingle[0].MaskedClaudeID)
	require.Equal(t, "al***@example.com", *cardsSingle[0].MaskedClaudeID)
	require.NotNil(t, cardsSingle[0].CumulativeRequests)
	require.Equal(t, int64(1), *cardsSingle[0].CumulativeRequests)
	require.NotNil(t, cardsSingle[0].CumulativeActualCostUSD)
	require.InDelta(t, 6.0, *cardsSingle[0].CumulativeActualCostUSD, 1e-6)
	require.Equal(t, hosting.PortalWindowVerified, cardsSingle[0].FiveHour.Status)
	require.Equal(t, hosting.PortalWindowVerified, cardsSingle[0].SevenDay.Status)
	require.False(t, cardsSingle[0].HasPending)

	rawSingle, err := json.Marshal(cardsSingle)
	require.NoError(t, err)
	lowerSingle := strings.ToLower(string(rawSingle))
	for _, forbidden := range []string{"alice.claude", "gpt", "backup", "internal-hosting-single"} {
		require.NotContains(t, lowerSingle, forbidden)
	}

	cardsMulti, err := roRT.ReadUserPortalCards(ctx, userMulti, now)
	require.NoError(t, err)
	require.Len(t, cardsMulti, 2)
	require.Nil(t, cardsMulti[0].MaskedClaudeID)
	require.Nil(t, cardsMulti[1].MaskedClaudeID)
	require.Equal(t, hosting.PortalWindowIdleReady, cardsMulti[0].FiveHour.Status)

	cardsPending, err := roRT.ReadUserPortalCards(ctx, userPending, now)
	require.NoError(t, err)
	require.Len(t, cardsPending, 1)
	require.Nil(t, cardsPending[0].CumulativeRequests)
	require.Nil(t, cardsPending[0].CumulativeActualCostUSD)
	require.True(t, cardsPending[0].HasPending)
	require.Equal(t, hosting.PortalWindowUnknown, cardsPending[0].FiveHour.Status)
	require.Equal(t, hosting.PortalWindowUnknown, cardsPending[0].SevenDay.Status)

	require.NoError(t, roTx.Commit())

	// Case D: Shared hosting group across 2 users -> masked_claude_id MUST be nil
	// Also calls ReadUserPortalCards directly on *sql.DB (self-managed RepeatableRead READ ONLY snapshot).
	userSharedA := seedPhase2User(t, ctx, db, "shared-a@example.com", 0)
	userSharedB := seedPhase2User(t, ctx, db, "shared-b@example.com", 0)
	groupShared := seedPhase2Group(t, ctx, db, "internal-hosting-shared", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	_, err = db.ExecContext(ctx, `INSERT INTO public.user_allowed_groups (user_id, group_id) VALUES ($1, $3), ($2, $3)`, userSharedA, userSharedB, groupShared)
	require.NoError(t, err)
	var sharedClaudeID int64
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO public.accounts (name, platform, type, credentials, extra, priority, status, schedulable)
		 VALUES ('shared-claude', 'anthropic', 'oauth', '{"email_address":"shared.claude@example.com"}'::jsonb, '{}'::jsonb, 1, 'active', true)
		 RETURNING id`).Scan(&sharedClaudeID))
	_, err = db.ExecContext(ctx, `INSERT INTO public.account_groups (account_id, group_id) VALUES ($1, $2)`, sharedClaudeID, groupShared)
	require.NoError(t, err)
	_, err = rt.CreateCard(ctx, hosting.Card{UserID: userSharedA, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p4:shA"})
	require.NoError(t, err)
	_, err = rt.CreateCard(ctx, hosting.Card{UserID: userSharedB, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p4:shB"})
	require.NoError(t, err)

	cardsSharedA, err := rt.ReadUserPortalCards(ctx, userSharedA, now)
	require.NoError(t, err)
	require.Len(t, cardsSharedA, 1)
	require.Nil(t, cardsSharedA[0].MaskedClaudeID, "shared hosting group must not leak masked Claude email")
}

func TestPhase4PG_AdminOverviewAndUserDetailReconciliation(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase4TempDB(t, "p4_admin")

	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	plan := "pro"

	uid := seedPhase2User(t, ctx, db, "admin-view@example.com", 0)
	gid := seedPhase2Group(t, ctx, db, "hosting-admin-g", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keyID := seedPhase2APIKey(t, ctx, db, uid, gid)
	_, err := db.ExecContext(ctx, `UPDATE public.groups SET portal_key_hidden = true WHERE id = $1`, gid)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO public.user_allowed_groups (user_id, group_id) VALUES ($1, $2)`, uid, gid)
	require.NoError(t, err)

	var primaryID, backupID int64
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO public.accounts (name, platform, type, priority, status, schedulable, credentials)
		 VALUES ('claude-p1', 'anthropic', 'oauth', 1, 'active', true, '{"access_token":"secret-tok"}'::jsonb)
		 RETURNING id`).Scan(&primaryID))
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO public.accounts (name, platform, type, priority, status, schedulable, credentials)
		 VALUES ('gpt-b1', 'openai', 'oauth', 10, 'active', true, '{"access_token":"secret-gpt"}'::jsonb)
		 RETURNING id`).Scan(&backupID))
	_, err = db.ExecContext(ctx,
		`INSERT INTO public.account_groups (account_id, group_id) VALUES ($1, $3), ($2, $3)`,
		primaryID, backupID, gid)
	require.NoError(t, err)

	card, err := rt.CreateCard(ctx, hosting.Card{
		UserID: uid, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p4:adm:c1",
	})
	require.NoError(t, err)
	require.NoError(t, rt.SetCurrent(ctx, card.CardID, now, "ev:p4:adm:cur"))

	pLog := seedPhase2UsageLog(t, ctx, db, uid, keyID, primaryID, &gid, nil, service.BillingTypeHosting, "req-p4-adm-pend", 2.0, now.Add(-5*time.Minute))
	_, err = db.ExecContext(ctx,
		`INSERT INTO hosting.usage_attribution (usage_log_id, status, pending_reason, evidence_ref) VALUES ($1, 'pending', 'manual_check', 'ev:p4:adm:pend')`,
		pLog)
	require.NoError(t, err)

	adminSvc := service.ProvideAdminService(
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, rt, db,
	)

	overview, err := adminSvc.ListHostingOverview(ctx, 1, 20, "admin-view", false)
	require.NoError(t, err)
	require.Equal(t, int64(1), overview.Total)
	require.Len(t, overview.Items, 1)
	it := overview.Items[0]
	require.Equal(t, uid, it.UserID)
	require.True(t, it.UserAllowed)
	require.True(t, it.PortalKeyHidden)
	require.Equal(t, 1, it.CardCount)
	require.NotNil(t, it.CurrentCardID)
	require.Equal(t, card.CardID, *it.CurrentCardID)
	require.Equal(t, 1, it.PendingCount)
	require.Equal(t, 1, it.PrimaryClaudeSchedulableCount)
	require.Equal(t, 1, it.BackupSupplySchedulableCount)

	detail, err := adminSvc.GetHostingUserDetail(ctx, uid)
	require.NoError(t, err)
	require.Equal(t, uid, detail.UserID)
	require.NotNil(t, detail.Group)
	require.Equal(t, gid, detail.Group.ID)
	require.Len(t, detail.SupplyAccounts, 2)
	require.True(t, detail.SupplyAccounts[0].IsPrimaryClaude)
	require.False(t, detail.SupplyAccounts[1].IsPrimaryClaude)
	require.Len(t, detail.Cards, 1)
	require.Len(t, detail.Pending, 1)
	require.Equal(t, pLog, detail.Pending[0].UsageLogID)

	rawDetail, err := json.Marshal(detail)
	require.NoError(t, err)
	require.NotContains(t, string(rawDetail), "secret-tok")
	require.NotContains(t, string(rawDetail), "secret-gpt")
}

func TestPhase4PG_DynamicCalibrationMedianFilterClampAndPolicyNonRetroactivity(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase4TempDB(t, "p4_calib")

	eff := now.Add(-10 * 24 * time.Hour)
	exp := now.Add(20 * 24 * time.Hour)
	plan := "pro"

	// Publish initial baseline policy: 5h=$30, 7d=$200
	_, err := rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode: "pro", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedBy: "admin", EvidenceRef: "policy:pro:v1",
	})
	require.NoError(t, err)

	u1 := seedPhase2User(t, ctx, db, "cal-u1@example.com", 0)
	u2 := seedPhase2User(t, ctx, db, "cal-u2@example.com", 0)
	g1 := seedPhase2Group(t, ctx, db, "cal-g1", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	k1 := seedPhase2APIKey(t, ctx, db, u1, g1)
	k2 := seedPhase2APIKey(t, ctx, db, u2, g1)

	seedWindowSample := func(acctName string, resetAt time.Time, t0, t1 time.Time, u0, u1Val, cost float64, multiUser bool) {
		acctID := seedPhase2Account(t, ctx, db, acctName)
		require.NoError(t, rt.RecordOfficialUsageSample(ctx, hosting.OfficialUsageSample{
			AccountID: acctID, PlanCode: "pro", WindowKind: hosting.Window5h,
			WindowResetAt: resetAt, Utilization: u0, SampledAt: t0, Source: "passive_header",
		}))
		require.NoError(t, rt.RecordOfficialUsageSample(ctx, hosting.OfficialUsageSample{
			AccountID: acctID, PlanCode: "pro", WindowKind: hosting.Window5h,
			WindowResetAt: resetAt, Utilization: u1Val, SampledAt: t1, Source: "passive_header",
		}))
		if multiUser {
			seedPhase2UsageLog(t, ctx, db, u1, k1, acctID, &g1, nil, service.BillingTypeHosting, acctName+"-r1", cost/2, t0.Add(time.Minute))
			seedPhase2UsageLog(t, ctx, db, u2, k2, acctID, &g1, nil, service.BillingTypeHosting, acctName+"-r2", cost/2, t0.Add(2*time.Minute))
		} else {
			seedPhase2UsageLog(t, ctx, db, u1, k1, acctID, &g1, nil, service.BillingTypeHosting, acctName+"-r1", cost, t0.Add(time.Minute))
		}
	}

	resetAt := now.Add(2 * time.Hour)
	t0 := now.Add(-2 * time.Hour)
	t1 := now.Add(-30 * time.Minute)
	// 3 clean samples -> implied 36, 40, 44 -> median = 40
	seedWindowSample("c-clean-1", resetAt, t0, t1, 0.10, 0.50, 14.4, false) // 14.4 / 0.40 = 36
	seedWindowSample("c-clean-2", resetAt, t0, t1, 0.10, 0.60, 20.0, false) // 20.0 / 0.50 = 40
	seedWindowSample("c-clean-3", resetAt, t0, t1, 0.20, 0.70, 22.0, false) // 22.0 / 0.50 = 44
	// 3 excluded samples
	seedWindowSample("c-small", resetAt, t0, t1, 0.10, 0.14, 10.0, false)  // delta=0.04 -> small_delta
	seedWindowSample("c-capped", resetAt, t0, t1, 0.20, 1.00, 60.0, false) // u1=1.0 -> capped_utilization
	seedWindowSample("c-multi", resetAt, t0, t1, 0.10, 0.60, 80.0, true)   // 2 users -> multi_user_account

	recs, err := rt.EstimateDynamicPolicy(ctx, hosting.CalibrationInput{Now: now})
	require.NoError(t, err)
	require.Len(t, recs, 1)
	require.Equal(t, "pro", recs[0].PlanCode)
	require.Equal(t, hosting.Window5h, recs[0].WindowKind)
	require.Equal(t, 3, recs[0].SampleCount)
	require.True(t, recs[0].SufficientSamples)
	require.NotNil(t, recs[0].RecommendedUSD)
	require.Equal(t, 40.0, *recs[0].RecommendedUSD)
	require.NotNil(t, recs[0].CurrentPolicyUSD)
	require.Equal(t, 30.0, *recs[0].CurrentPolicyUSD)
	require.Equal(t, 1, recs[0].ExcludedCounts["small_delta"])
	require.Equal(t, 1, recs[0].ExcludedCounts["capped_utilization"])
	require.Equal(t, 1, recs[0].ExcludedCounts["multi_user_account"])

	// Non-retroactivity proof: open a window BEFORE publishing the new policy,
	// then publish recommended $40 effective at `now`, then open a new card window
	// AFTER `now` — active window keeps $30, new window gets $40.
	// Use dedicated users uOld/uNew so calibration sample logs on u1/u2 do not create
	// unassigned billing_type=2 gaps in cOld/cNew's card terms.
	uOld := seedPhase2User(t, ctx, db, "cal-old@example.com", 0)
	uNew := seedPhase2User(t, ctx, db, "cal-new@example.com", 0)
	kOld := seedPhase2APIKey(t, ctx, db, uOld, g1)
	kNew := seedPhase2APIKey(t, ctx, db, uNew, g1)

	cOld, err := rt.CreateCard(ctx, hosting.Card{UserID: uOld, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:cal:c1"})
	require.NoError(t, err)
	oldAdmit := now.Add(-10 * time.Minute)
	fOld, admOld, err := rt.SelectRequestAdmission(ctx, uOld, oldAdmit)
	require.NoError(t, err)
	require.True(t, admOld.Allowed)
	acctForOld := seedPhase2Account(t, ctx, db, "c-old-acct")
	logOld := seedPhase2UsageLog(t, ctx, db, uOld, kOld, acctForOld, &g1, nil, service.BillingTypeHosting, "req-cal-old", 3.0, oldAdmit.Add(time.Second))
	settlePhase2HostingLog(t, ctx, db, hosting.RequestWindowScope{UserID: uOld, GroupID: g1}, logOld, fOld)

	// Human-confirmed append-only publish of recommended $40
	_, err = rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode: "pro", Capacity5hUSD: *recs[0].RecommendedUSD, Capacity7dUSD: 200,
		EffectiveAt: now, PublishedBy: "admin", EvidenceRef: "policy:pro:v2:calibrated",
	})
	require.NoError(t, err)

	// Existing active window on cOld MUST still have capacity_usd = 30
	oldWin, err := rt.WindowAtTime(ctx, cOld.CardID, hosting.Window5h, now)
	require.NoError(t, err)
	require.NotNil(t, oldWin.CapacityUSD)
	require.Equal(t, 30.0, *oldWin.CapacityUSD)

	// New card opening a window at now + 1m MUST receive new capacity_usd = 40
	cNew, err := rt.CreateCard(ctx, hosting.Card{UserID: uNew, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:cal:c2"})
	require.NoError(t, err)
	newAdmit := now.Add(time.Minute)
	fNew, admNew, err := rt.SelectRequestAdmission(ctx, uNew, newAdmit)
	require.NoError(t, err)
	require.True(t, admNew.Allowed)
	logNew := seedPhase2UsageLog(t, ctx, db, uNew, kNew, acctForOld, &g1, nil, service.BillingTypeHosting, "req-cal-new", 4.0, newAdmit.Add(time.Second))
	settlePhase2HostingLog(t, ctx, db, hosting.RequestWindowScope{UserID: uNew, GroupID: g1}, logNew, fNew)

	newWin, err := rt.WindowAtTime(ctx, cNew.CardID, hosting.Window5h, newAdmit.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, newWin.CapacityUSD)
	require.Equal(t, 40.0, *newWin.CapacityUSD)
}
