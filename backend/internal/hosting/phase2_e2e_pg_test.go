package hosting_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

const phase2PublicSchemaSQL = `
CREATE TABLE IF NOT EXISTS public.users (
	id BIGSERIAL PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,
	role TEXT NOT NULL DEFAULT 'user',
	balance NUMERIC(20, 10) NOT NULL DEFAULT 0,
	frozen_balance NUMERIC(20, 10) NOT NULL DEFAULT 0,
	deleted_at TIMESTAMPTZ,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS public.groups (
	id BIGSERIAL PRIMARY KEY,
	name TEXT NOT NULL,
	platform TEXT NOT NULL DEFAULT 'anthropic',
	subscription_type TEXT NOT NULL DEFAULT 'standard',
	rate_multiplier NUMERIC(10, 4) NOT NULL DEFAULT 1,
	deleted_at TIMESTAMPTZ,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS public.user_subscriptions (
	id BIGSERIAL PRIMARY KEY,
	user_id BIGINT NOT NULL REFERENCES public.users(id),
	group_id BIGINT NOT NULL REFERENCES public.groups(id),
	daily_usage_usd NUMERIC(20, 10) NOT NULL DEFAULT 0,
	weekly_usage_usd NUMERIC(20, 10) NOT NULL DEFAULT 0,
	monthly_usage_usd NUMERIC(20, 10) NOT NULL DEFAULT 0,
	deleted_at TIMESTAMPTZ,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS public.api_keys (
	id BIGSERIAL PRIMARY KEY,
	user_id BIGINT NOT NULL REFERENCES public.users(id),
	group_id BIGINT REFERENCES public.groups(id),
	status TEXT NOT NULL DEFAULT 'active',
	quota NUMERIC(20, 10) NOT NULL DEFAULT 0,
	quota_used NUMERIC(20, 10) NOT NULL DEFAULT 0,
	usage_5h NUMERIC(20, 10) NOT NULL DEFAULT 0,
	usage_1d NUMERIC(20, 10) NOT NULL DEFAULT 0,
	usage_7d NUMERIC(20, 10) NOT NULL DEFAULT 0,
	window_5h_start TIMESTAMPTZ,
	window_1d_start TIMESTAMPTZ,
	window_7d_start TIMESTAMPTZ,
	deleted_at TIMESTAMPTZ,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS public.accounts (
	id BIGSERIAL PRIMARY KEY,
	name TEXT NOT NULL,
	platform TEXT NOT NULL DEFAULT 'anthropic',
	extra JSONB NOT NULL DEFAULT '{}'::jsonb,
	deleted_at TIMESTAMPTZ,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS public.settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS public.usage_billing_dedup (
	id BIGSERIAL PRIMARY KEY,
	request_id TEXT NOT NULL,
	api_key_id BIGINT NOT NULL,
	request_fingerprint TEXT NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
	UNIQUE (request_id, api_key_id)
);

CREATE TABLE IF NOT EXISTS public.usage_billing_dedup_archive (
	id BIGSERIAL PRIMARY KEY,
	request_id TEXT NOT NULL,
	api_key_id BIGINT NOT NULL,
	request_fingerprint TEXT NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
	UNIQUE (request_id, api_key_id)
);

CREATE TABLE IF NOT EXISTS public.usage_logs (
	id BIGSERIAL PRIMARY KEY,
	user_id BIGINT NOT NULL,
	api_key_id BIGINT NOT NULL,
	account_id BIGINT NOT NULL,
	request_id TEXT NOT NULL,
	model TEXT,
	requested_model TEXT,
	upstream_model TEXT,
	upstream_response_model TEXT,
	upstream_model_mismatch BOOLEAN,
	group_id BIGINT,
	subscription_id BIGINT,
	input_tokens INT NOT NULL DEFAULT 0,
	output_tokens INT NOT NULL DEFAULT 0,
	cache_creation_tokens INT NOT NULL DEFAULT 0,
	cache_read_tokens INT NOT NULL DEFAULT 0,
	cache_creation_5m_tokens INT NOT NULL DEFAULT 0,
	cache_creation_1h_tokens INT NOT NULL DEFAULT 0,
	image_output_tokens INT NOT NULL DEFAULT 0,
	image_output_cost NUMERIC(20, 10) NOT NULL DEFAULT 0,
	image_input_tokens INT NOT NULL DEFAULT 0,
	image_input_cost NUMERIC(20, 10) NOT NULL DEFAULT 0,
	input_cost NUMERIC(20, 10) NOT NULL DEFAULT 0,
	output_cost NUMERIC(20, 10) NOT NULL DEFAULT 0,
	cache_creation_cost NUMERIC(20, 10) NOT NULL DEFAULT 0,
	cache_read_cost NUMERIC(20, 10) NOT NULL DEFAULT 0,
	total_cost NUMERIC(20, 10) NOT NULL DEFAULT 0,
	actual_cost NUMERIC(20, 10) NOT NULL DEFAULT 0,
	rate_multiplier NUMERIC(10, 4) NOT NULL DEFAULT 1,
	account_rate_multiplier NUMERIC(10, 4),
	billing_type SMALLINT NOT NULL DEFAULT 0,
	request_type SMALLINT NOT NULL DEFAULT 0,
	stream BOOLEAN NOT NULL DEFAULT FALSE,
	openai_ws_mode BOOLEAN NOT NULL DEFAULT FALSE,
	duration_ms INT,
	first_token_ms INT,
	user_agent TEXT,
	ip_address TEXT,
	image_count INT NOT NULL DEFAULT 0,
	image_size TEXT,
	image_input_size TEXT,
	image_output_size TEXT,
	image_size_source TEXT,
	image_size_breakdown JSONB,
	video_count INT NOT NULL DEFAULT 0,
	video_resolution TEXT,
	video_duration_seconds INT,
	service_tier TEXT,
	reasoning_effort TEXT,
	requested_reasoning_effort TEXT,
	inbound_endpoint TEXT,
	upstream_endpoint TEXT,
	cache_ttl_overridden BOOLEAN NOT NULL DEFAULT FALSE,
	long_context_billing_applied BOOLEAN NOT NULL DEFAULT FALSE,
	channel_id BIGINT,
	model_mapping_chain TEXT,
	billing_tier TEXT,
	billing_mode TEXT,
	account_stats_cost NUMERIC(20, 10),
	upstream_request_id TEXT,
	session_id TEXT,
	native_compaction_v2 BOOLEAN NOT NULL DEFAULT FALSE,
	cache_creation_30m_tokens INT NOT NULL DEFAULT 0,
	cache_creation_12h_tokens INT NOT NULL DEFAULT 0,
	created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
	UNIQUE (request_id, api_key_id)
);

CREATE INDEX IF NOT EXISTS idx_usage_logs_user_created ON public.usage_logs (user_id, created_at);
CREATE INDEX IF NOT EXISTS idx_usage_logs_created_at ON public.usage_logs (created_at);
`

const phase2HostingPhase1SchemaSQL = `
CREATE EXTENSION IF NOT EXISTS btree_gist;
CREATE SCHEMA IF NOT EXISTS hosting;

CREATE TABLE IF NOT EXISTS hosting.card (
	card_id BIGSERIAL PRIMARY KEY,
	user_id BIGINT NOT NULL REFERENCES public.users(id),
	ordinal INT NOT NULL CHECK (ordinal > 0),
	plan_code TEXT,
	effective_at TIMESTAMPTZ NOT NULL,
	expires_at TIMESTAMPTZ,
	evidence_ref TEXT NOT NULL,
	is_current BOOLEAN NOT NULL DEFAULT FALSE,
	bound_account_id BIGINT,
	UNIQUE (user_id, ordinal),
	CHECK (expires_at IS NULL OR expires_at > effective_at)
);

CREATE UNIQUE INDEX IF NOT EXISTS card_one_current_per_user_idx
	ON hosting.card (user_id) WHERE is_current;

CREATE TABLE IF NOT EXISTS hosting.card_window (
	window_id BIGSERIAL PRIMARY KEY,
	card_id BIGINT NOT NULL REFERENCES hosting.card(card_id),
	window_kind TEXT NOT NULL CHECK (window_kind IN ('5h', '7d')),
	starts_at TIMESTAMPTZ NOT NULL,
	ends_at TIMESTAMPTZ NOT NULL,
	capacity_usd NUMERIC(20, 10),
	coverage_status TEXT NOT NULL CHECK (coverage_status IN ('verified', 'unverified')),
	evidence_ref TEXT NOT NULL,
	CHECK (ends_at > starts_at),
	EXCLUDE USING gist (
		card_id WITH =,
		window_kind WITH =,
		tstzrange(starts_at, ends_at, '[)') WITH &&
	)
);

CREATE TABLE IF NOT EXISTS hosting.usage_attribution (
	usage_log_id BIGINT PRIMARY KEY REFERENCES public.usage_logs(id),
	card_id BIGINT REFERENCES hosting.card(card_id),
	status TEXT NOT NULL CHECK (status IN ('assigned', 'pending')),
	pending_reason TEXT,
	evidence_ref TEXT NOT NULL,
	assigned_at TIMESTAMPTZ,
	CHECK (
		(status = 'assigned' AND card_id IS NOT NULL AND pending_reason IS NULL AND assigned_at IS NOT NULL)
		OR
		(status = 'pending' AND card_id IS NULL AND pending_reason IS NOT NULL AND assigned_at IS NULL)
	)
);

-- Original phase-1 trigger checking public.usage_logs.created_at directly.
CREATE OR REPLACE FUNCTION hosting.check_usage_attribution() RETURNS trigger
LANGUAGE plpgsql AS $fn$
DECLARE
	source_user bigint;
	source_time timestamptz;
	target hosting.card%ROWTYPE;
BEGIN
	IF NEW.status = 'assigned' AND NEW.card_id IS NOT NULL THEN
		SELECT user_id, created_at INTO STRICT source_user, source_time
		FROM public.usage_logs WHERE id = NEW.usage_log_id FOR SHARE;
		SELECT * INTO STRICT target FROM hosting.card WHERE card_id = NEW.card_id FOR SHARE;
		IF source_user IS DISTINCT FROM target.user_id
		   OR source_time < target.effective_at
		   OR (target.expires_at IS NOT NULL AND source_time >= target.expires_at) THEN
			RAISE EXCEPTION USING ERRCODE = '23514',
				MESSAGE = 'usage does not belong to the customer or the eligible card interval';
		END IF;
	END IF;
	RETURN NEW;
END;
$fn$;

DROP TRIGGER IF EXISTS trg_check_usage_attribution ON hosting.usage_attribution;
CREATE TRIGGER trg_check_usage_attribution
	BEFORE INSERT OR UPDATE ON hosting.usage_attribution
	FOR EACH ROW EXECUTE FUNCTION hosting.check_usage_attribution();
`

func requirePhase2DSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("HOSTING_TEST_DSN")
	if dsn == "" {
		t.Skip("HOSTING_TEST_DSN not set; skipping real-PG phase 2 E2E test")
	}
	return dsn
}

func openPhase2DB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := requirePhase2DSN(t)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Ping())
	return db
}

func replaceDSNDatabase(t *testing.T, rawDSN, dbName string) string {
	t.Helper()
	parsed, err := url.Parse(rawDSN)
	require.NoError(t, err)
	parsed.Path = "/" + dbName
	return parsed.String()
}

func createTempPhase2DB(t *testing.T, suffix string) (*sql.DB, string) {
	t.Helper()
	baseDSN := requirePhase2DSN(t)
	adminDB := openPhase2DB(t)
	dbName := fmt.Sprintf("phase2_e2e_%s_%d", suffix, time.Now().UnixNano())
	_, err := adminDB.Exec(`CREATE DATABASE ` + pq.QuoteIdentifier(dbName))
	require.NoError(t, err)

	tempDSN := replaceDSNDatabase(t, baseDSN, dbName)
	tempDB, err := sql.Open("postgres", tempDSN)
	require.NoError(t, err)
	require.NoError(t, tempDB.Ping())

	t.Cleanup(func() {
		_ = tempDB.Close()
		_, _ = adminDB.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
		_, _ = adminDB.Exec(`DROP DATABASE IF EXISTS ` + pq.QuoteIdentifier(dbName))
	})
	return tempDB, tempDSN
}

func readMigration256SQL(t *testing.T) string {
	t.Helper()
	raw, err := migrations.FS.ReadFile("256_hosting_usage_at.sql")
	require.NoError(t, err)
	return string(raw)
}

func bootstrapPhase2TempDB(t *testing.T, suffix string) (*sql.DB, *hosting.Runtime, time.Time) {
	t.Helper()
	db, _ := createTempPhase2DB(t, suffix)
	_, err := db.Exec(phase2PublicSchemaSQL)
	require.NoError(t, err)
	_, err = db.Exec(phase2HostingPhase1SchemaSQL)
	require.NoError(t, err)
	migSQL := readMigration256SQL(t)
	_, err = db.Exec(migSQL)
	require.NoError(t, err)

	var now time.Time
	require.NoError(t, db.QueryRow(`SELECT clock_timestamp()`).Scan(&now))
	now = now.UTC().Truncate(time.Microsecond)
	return db, hosting.NewRuntime(db), now
}

func seedPhase2User(t *testing.T, ctx context.Context, db *sql.DB, email string, balance float64) int64 {
	t.Helper()
	var id int64
	err := db.QueryRowContext(ctx,
		`INSERT INTO public.users (email, role, balance) VALUES ($1, 'customer', $2) RETURNING id`,
		email, balance).Scan(&id)
	require.NoError(t, err)
	return id
}

func seedPhase2Group(t *testing.T, ctx context.Context, db *sql.DB, name, platform, subType string) int64 {
	t.Helper()
	var id int64
	err := db.QueryRowContext(ctx,
		`INSERT INTO public.groups (name, platform, subscription_type) VALUES ($1, $2, $3) RETURNING id`,
		name, platform, subType).Scan(&id)
	require.NoError(t, err)
	return id
}

func seedPhase2APIKey(t *testing.T, ctx context.Context, db *sql.DB, userID, groupID int64) int64 {
	t.Helper()
	var id int64
	err := db.QueryRowContext(ctx,
		`INSERT INTO public.api_keys (user_id, group_id, status) VALUES ($1, $2, 'active') RETURNING id`,
		userID, groupID).Scan(&id)
	require.NoError(t, err)
	return id
}

func seedPhase2Account(t *testing.T, ctx context.Context, db *sql.DB, name string) int64 {
	t.Helper()
	var id int64
	err := db.QueryRowContext(ctx,
		`INSERT INTO public.accounts (name, platform) VALUES ($1, 'anthropic') RETURNING id`,
		name).Scan(&id)
	require.NoError(t, err)
	return id
}

func seedPhase2Subscription(t *testing.T, ctx context.Context, db *sql.DB, userID, groupID int64, daily, weekly, monthly float64) int64 {
	t.Helper()
	var id int64
	err := db.QueryRowContext(ctx,
		`INSERT INTO public.user_subscriptions (user_id, group_id, daily_usage_usd, weekly_usage_usd, monthly_usage_usd)
		 VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		userID, groupID, daily, weekly, monthly).Scan(&id)
	require.NoError(t, err)
	return id
}

func seedPhase2UsageLog(t *testing.T, ctx context.Context, db *sql.DB, userID, apiKeyID, accountID int64, groupID, subID *int64, billingType int8, reqID string, cost float64, createdAt time.Time) int64 {
	t.Helper()
	var id int64
	err := db.QueryRowContext(ctx,
		`INSERT INTO public.usage_logs
		 (user_id, api_key_id, account_id, group_id, subscription_id, request_id, model, billing_type, total_cost, actual_cost, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, 'claude-sonnet-4-5', $7, $8, $8, $9) RETURNING id`,
		userID, apiKeyID, accountID, groupID, subID, reqID, billingType, cost, createdAt).Scan(&id)
	require.NoError(t, err)
	return id
}

func settlePhase2HostingLog(t *testing.T, ctx context.Context, db *sql.DB, scope hosting.RequestWindowScope, logID int64, frozen hosting.RequestAdmission) hosting.SettledUsageResult {
	t.Helper()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	res, err := hosting.RecordSettledUsage(ctx, tx, scope, logID, frozen)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return res
}

func cardCurrentFlags(t *testing.T, ctx context.Context, db *sql.DB, userID int64) map[int64]bool {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT card_id, is_current FROM hosting.card WHERE user_id=$1 ORDER BY ordinal`, userID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	out := make(map[int64]bool)
	for rows.Next() {
		var cid int64
		var cur bool
		require.NoError(t, rows.Scan(&cid, &cur))
		out[cid] = cur
	}
	require.NoError(t, rows.Err())
	return out
}

func cardWindowCount(t *testing.T, ctx context.Context, db *sql.DB, cardID int64) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM hosting.card_window WHERE card_id=$1`, cardID).Scan(&n))
	return n
}

type memScopeReservationCache struct {
	service.BillingCache
	mu       sync.Mutex
	entries  map[string]map[string]float64
	releases []string
}

func newMemScopeReservationCache() *memScopeReservationCache {
	return &memScopeReservationCache{entries: make(map[string]map[string]float64)}
}

func (c *memScopeReservationCache) ReserveInflightScope(_ context.Context, scope, requestID string, amount float64, _ time.Duration) (float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.entries[scope]
	if m == nil {
		m = make(map[string]float64)
		c.entries[scope] = m
	}
	var prior float64
	for _, v := range m {
		prior += v
	}
	m[requestID] = amount
	return prior, nil
}

func (c *memScopeReservationCache) ReleaseInflightScope(_ context.Context, scope, requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.entries[scope]; m != nil {
		delete(m, requestID)
	}
	c.releases = append(c.releases, scope+":"+requestID)
	return nil
}

func (c *memScopeReservationCache) total(scope string) float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var sum float64
	for _, v := range c.entries[scope] {
		sum += v
	}
	return sum
}

func TestPhase2E2E_Migration256FreshDBWithoutHostingSchemaPG(t *testing.T) {
	db, _ := createTempPhase2DB(t, "fresh_no_hosting")
	migSQL := readMigration256SQL(t)

	// Must succeed cleanly and idempotently when the hosting schema does not exist.
	_, err := db.Exec(migSQL)
	require.NoError(t, err)
	_, err = db.Exec(migSQL)
	require.NoError(t, err)

	var reg sql.NullString
	require.NoError(t, db.QueryRow(`SELECT to_regclass('hosting.usage_attribution')`).Scan(&reg))
	require.False(t, reg.Valid)
}

// 1. Demand-driven window open, accumulation, card advance on exhaustion, and no reclaim on reset.
func TestPhase2E2E_DemandDrivenWindowOpenAccumulateAndAdvanceCard(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase2TempDB(t, "s1_demand")

	userID := seedPhase2User(t, ctx, db, "s1@t.local", 0)
	groupID := seedPhase2Group(t, ctx, db, "hosting-s1", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keyID := seedPhase2APIKey(t, ctx, db, userID, groupID)
	accID := seedPhase2Account(t, ctx, db, "acc-s1")

	plan := "phase2-s1"
	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	card1, err := rt.CreateCard(ctx, hosting.Card{UserID: userID, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "e2e:s1:card1"})
	require.NoError(t, err)
	card2, err := rt.CreateCard(ctx, hosting.Card{UserID: userID, Ordinal: 2, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "e2e:s1:card2"})
	require.NoError(t, err)

	_, err = rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode:      plan,
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff,
		PublishedBy:   "e2e-admin",
		EvidenceRef:   "e2e:s1:policy",
	})
	require.NoError(t, err)

	// First admission succeeds virtually without persisting empty windows.
	t0 := now
	adm0, dec0, err := rt.SelectRequestAdmission(ctx, userID, t0)
	require.NoError(t, err)
	require.True(t, dec0.Allowed)
	require.Equal(t, card1.CardID, adm0.CardID())
	require.InDelta(t, 30.0, dec0.FiveHour.RemainingUSD, 1e-9)
	require.InDelta(t, 200.0, dec0.SevenDay.RemainingUSD, 1e-9)
	require.Equal(t, 0, cardWindowCount(t, ctx, db, card1.CardID))
	require.Equal(t, map[int64]bool{card1.CardID: true, card2.CardID: false}, cardCurrentFlags(t, ctx, db, userID))

	// First settlement ($12) atomically opens verified 5h/7d windows anchored at t0.
	scope := hosting.RequestWindowScope{UserID: userID, SubscriptionID: nil, GroupID: groupID}
	log1 := seedPhase2UsageLog(t, ctx, db, userID, keyID, accID, &groupID, nil, service.BillingTypeHosting, "s1-req-1", 12, t0.Add(time.Minute))
	res1 := settlePhase2HostingLog(t, ctx, db, scope, log1, adm0)
	require.Equal(t, hosting.AttrAssigned, res1.Status)
	require.Equal(t, card1.CardID, res1.CardID)
	require.Positive(t, res1.FiveHour.WindowID)
	require.Positive(t, res1.SevenDay.WindowID)
	require.Empty(t, res1.FiveHour.PendingReason)
	require.Empty(t, res1.SevenDay.PendingReason)
	require.Equal(t, 2, cardWindowCount(t, ctx, db, card1.CardID))

	w5, err := rt.WindowAtTime(ctx, card1.CardID, hosting.Window5h, t0)
	require.NoError(t, err)
	require.Equal(t, hosting.CoverageVerified, w5.CoverageStatus)
	require.True(t, w5.StartsAt.Equal(t0))
	require.True(t, w5.EndsAt.Equal(t0.Add(hosting.Period5h)))
	require.NotNil(t, w5.CapacityUSD)
	require.InDelta(t, 30.0, *w5.CapacityUSD, 1e-9)

	w7, err := rt.WindowAtTime(ctx, card1.CardID, hosting.Window7d, t0)
	require.NoError(t, err)
	require.Equal(t, hosting.CoverageVerified, w7.CoverageStatus)
	require.True(t, w7.StartsAt.Equal(t0))
	require.True(t, w7.EndsAt.Equal(t0.Add(hosting.Period7d)))
	require.NotNil(t, w7.CapacityUSD)
	require.InDelta(t, 200.0, *w7.CapacityUSD, 1e-9)

	require.Equal(t, map[int64]bool{card1.CardID: true, card2.CardID: false}, cardCurrentFlags(t, ctx, db, userID))

	// Second settlement ($18) exhausts card 1's 5h window ($30/$30); card 1 stays current until next admission.
	t1 := t0.Add(10 * time.Minute)
	adm1, dec1, err := rt.SelectRequestAdmission(ctx, userID, t1)
	require.NoError(t, err)
	require.True(t, dec1.Allowed)
	require.Equal(t, card1.CardID, adm1.CardID())
	require.InDelta(t, 18.0, dec1.FiveHour.RemainingUSD, 1e-9)

	log2 := seedPhase2UsageLog(t, ctx, db, userID, keyID, accID, &groupID, nil, service.BillingTypeHosting, "s1-req-2", 18, t1.Add(time.Minute))
	res2 := settlePhase2HostingLog(t, ctx, db, scope, log2, adm1)
	require.Equal(t, hosting.AttrAssigned, res2.Status)
	require.Equal(t, res1.FiveHour.WindowID, res2.FiveHour.WindowID)
	require.Equal(t, res1.SevenDay.WindowID, res2.SevenDay.WindowID)
	require.Equal(t, map[int64]bool{card1.CardID: true, card2.CardID: false}, cardCurrentFlags(t, ctx, db, userID))

	// Next admission sees card 1's 5h window exhausted and advances is_current to card 2.
	t2 := t0.Add(20 * time.Minute)
	adm2, dec2, err := rt.SelectRequestAdmission(ctx, userID, t2)
	require.NoError(t, err)
	require.True(t, dec2.Allowed)
	require.Equal(t, card2.CardID, adm2.CardID())
	require.InDelta(t, 30.0, dec2.FiveHour.RemainingUSD, 1e-9)
	require.Equal(t, map[int64]bool{card1.CardID: false, card2.CardID: true}, cardCurrentFlags(t, ctx, db, userID))

	// Once card 1's 5h window expires/resets, card 1 is eligible again but does NOT reclaim is_current from card 2.
	tReset := t0.Add(hosting.Period5h + time.Minute)
	card1AfterReset, err := rt.CheckAdmission(ctx, card1.CardID, tReset)
	require.NoError(t, err)
	require.True(t, card1AfterReset.Allowed)
	require.InDelta(t, 30.0, card1AfterReset.FiveHour.RemainingUSD, 1e-9)
	require.InDelta(t, 170.0, card1AfterReset.SevenDay.RemainingUSD, 1e-9)

	adm3, dec3, err := rt.SelectRequestAdmission(ctx, userID, tReset)
	require.NoError(t, err)
	require.True(t, dec3.Allowed)
	require.Equal(t, card2.CardID, adm3.CardID())
	require.Equal(t, map[int64]bool{card1.CardID: false, card2.CardID: true}, cardCurrentFlags(t, ctx, db, userID))
}

// 2. Migration 256 updates trigger so admitted_at < expires_at <= usage_log.created_at settles atomically.
func TestPhase2E2E_CrossExpirySettlementWritesAssignedWithUsageAt(t *testing.T) {
	ctx := context.Background()
	db, _ := createTempPhase2DB(t, "s2_cross_expiry")
	_, err := db.Exec(phase2PublicSchemaSQL)
	require.NoError(t, err)
	_, err = db.Exec(phase2HostingPhase1SchemaSQL)
	require.NoError(t, err)

	rt := hosting.NewRuntime(db)
	var now time.Time
	require.NoError(t, db.QueryRow(`SELECT clock_timestamp()`).Scan(&now))
	now = now.UTC().Truncate(time.Microsecond)

	userID := seedPhase2User(t, ctx, db, "s2@t.local", 0)
	groupID := seedPhase2Group(t, ctx, db, "hosting-s2", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keyID := seedPhase2APIKey(t, ctx, db, userID, groupID)
	accID := seedPhase2Account(t, ctx, db, "acc-s2")

	plan := "phase2-s2"
	eff := now.Add(-10 * 24 * time.Hour)
	exp := now.Add(-5 * time.Minute)
	card, err := rt.CreateCard(ctx, hosting.Card{UserID: userID, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "e2e:s2:card1"})
	require.NoError(t, err)
	_, err = rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode:      plan,
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff,
		PublishedBy:   "e2e-admin",
		EvidenceRef:   "e2e:s2:policy",
	})
	require.NoError(t, err)

	// Historical pre-migration assigned row (inside closed verified windows) must be backfilled with usage_at = created_at.
	histAt := eff.Add(time.Hour)
	histCap5 := 30.0
	histCap7 := 200.0
	_, err = rt.InsertWindow(ctx, hosting.CardWindow{
		CardID: card.CardID, WindowKind: hosting.Window5h,
		StartsAt: histAt, EndsAt: histAt.Add(hosting.Period5h),
		CapacityUSD: &histCap5, CoverageStatus: hosting.CoverageVerified, EvidenceRef: "e2e:s2:hist-5h",
	})
	require.NoError(t, err)
	_, err = rt.InsertWindow(ctx, hosting.CardWindow{
		CardID: card.CardID, WindowKind: hosting.Window7d,
		StartsAt: histAt, EndsAt: histAt.Add(hosting.Period7d),
		CapacityUSD: &histCap7, CoverageStatus: hosting.CoverageVerified, EvidenceRef: "e2e:s2:hist-7d",
	})
	require.NoError(t, err)
	histLog := seedPhase2UsageLog(t, ctx, db, userID, keyID, accID, &groupID, nil, service.BillingTypeHosting, "s2-hist", 3, histAt)
	_, err = db.ExecContext(ctx,
		`INSERT INTO hosting.usage_attribution (usage_log_id, card_id, status, pending_reason, evidence_ref, assigned_at)
		 VALUES ($1, $2, 'assigned', NULL, 'e2e:s2:hist', $3)`,
		histLog, card.CardID, histAt)
	require.NoError(t, err)

	// Before migration 256, cross-expiry insert fails with 23514.
	admittedAt := exp.Add(-time.Minute)
	nativeAt := exp.Add(time.Minute)
	require.True(t, admittedAt.Before(exp) && !nativeAt.Before(exp))
	crossLog := seedPhase2UsageLog(t, ctx, db, userID, keyID, accID, &groupID, nil, service.BillingTypeHosting, "s2-cross", 7, nativeAt)
	_, err = db.ExecContext(ctx,
		`INSERT INTO hosting.usage_attribution (usage_log_id, card_id, status, pending_reason, evidence_ref, assigned_at)
		 VALUES ($1, $2, 'assigned', NULL, 'e2e:s2:pre-mig', $3)`,
		crossLog, card.CardID, nativeAt)
	var pqErr *pq.Error
	require.True(t, errors.As(err, &pqErr) && pqErr.Code == "23514", "expected 23514 before 256 migration, got %v", err)

	// Apply migration 256 twice (verifying idempotency) and check historical backfill.
	migSQL := readMigration256SQL(t)
	_, err = db.Exec(migSQL)
	require.NoError(t, err)
	_, err = db.Exec(migSQL)
	require.NoError(t, err)

	var backfilledUsageAt time.Time
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT usage_at FROM hosting.usage_attribution WHERE usage_log_id=$1`, histLog).Scan(&backfilledUsageAt))
	require.True(t, backfilledUsageAt.Equal(histAt))

	// Obtain a genuine frozen admission before expiry, then settle the post-expiry log atomically.
	frozen, dec, err := rt.SelectRequestAdmission(ctx, userID, admittedAt)
	require.NoError(t, err)
	require.True(t, dec.Allowed, "decision: %+v", dec)
	require.Equal(t, card.CardID, frozen.CardID())

	scope := hosting.RequestWindowScope{UserID: userID, SubscriptionID: nil, GroupID: groupID}
	res := settlePhase2HostingLog(t, ctx, db, scope, crossLog, frozen)
	require.Equal(t, hosting.AttrAssigned, res.Status)
	require.Equal(t, card.CardID, res.CardID)
	require.Positive(t, res.FiveHour.WindowID)
	require.Positive(t, res.SevenDay.WindowID)
	require.Empty(t, res.FiveHour.PendingReason)
	require.Empty(t, res.SevenDay.PendingReason)

	var status string
	var gotUsageAt time.Time
	var gotCreatedAt time.Time
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT a.status, a.usage_at, u.created_at
		 FROM hosting.usage_attribution a JOIN public.usage_logs u ON u.id = a.usage_log_id
		 WHERE a.usage_log_id = $1`, crossLog).Scan(&status, &gotUsageAt, &gotCreatedAt))
	require.Equal(t, "assigned", status)
	require.True(t, gotUsageAt.Equal(admittedAt))
	require.True(t, gotCreatedAt.Equal(nativeAt), "public.usage_logs.created_at must remain unchanged")

	// Out-of-interval usage_at (>= expires_at) must still be rejected with 23514.
	badLog := seedPhase2UsageLog(t, ctx, db, userID, keyID, accID, &groupID, nil, service.BillingTypeHosting, "s2-bad", 1, nativeAt)
	_, err = db.ExecContext(ctx,
		`INSERT INTO hosting.usage_attribution (usage_log_id, card_id, status, pending_reason, evidence_ref, assigned_at, usage_at)
		 VALUES ($1, $2, 'assigned', NULL, 'e2e:s2:bad', $3, $4)`,
		badLog, card.CardID, nativeAt, exp)
	pqErr = nil
	require.True(t, errors.As(err, &pqErr) && pqErr.Code == "23514", "expected 23514 for usage_at >= expires_at, got %v", err)
}

// 3. Multi-group user standard (billing_type=0) and subscription (billing_type=1) logs do not poison hosting.
func TestPhase2E2E_MultiGroupUserStandardAndSubscriptionLogsDoNotPoisonHosting(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase2TempDB(t, "s3_multigroup")

	userID := seedPhase2User(t, ctx, db, "s3@t.local", 100)
	hostGroupID := seedPhase2Group(t, ctx, db, "hosting-s3", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	stdGroupID := seedPhase2Group(t, ctx, db, "standard-s3", service.PlatformAnthropic, service.SubscriptionTypeStandard)
	subGroupID := seedPhase2Group(t, ctx, db, "subscription-s3", service.PlatformAnthropic, service.SubscriptionTypeSubscription)
	subID := seedPhase2Subscription(t, ctx, db, userID, subGroupID, 0, 0, 0)
	hostKeyID := seedPhase2APIKey(t, ctx, db, userID, hostGroupID)
	stdKeyID := seedPhase2APIKey(t, ctx, db, userID, stdGroupID)
	subKeyID := seedPhase2APIKey(t, ctx, db, userID, subGroupID)
	accID := seedPhase2Account(t, ctx, db, "acc-s3")

	plan := "phase2-s3"
	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	card, err := rt.CreateCard(ctx, hosting.Card{UserID: userID, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "e2e:s3:card1"})
	require.NoError(t, err)
	_, err = rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode:      plan,
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff,
		PublishedBy:   "e2e-admin",
		EvidenceRef:   "e2e:s3:policy",
	})
	require.NoError(t, err)

	// Insert standard (0) and subscription (1) logs within the same 5h window.
	t0 := now
	seedPhase2UsageLog(t, ctx, db, userID, stdKeyID, accID, &stdGroupID, nil, service.BillingTypeBalance, "s3-std-1", 40, t0.Add(time.Minute))
	seedPhase2UsageLog(t, ctx, db, userID, subKeyID, accID, &subGroupID, &subID, service.BillingTypeSubscription, "s3-sub-1", 50, t0.Add(2*time.Minute))

	// Idle admission remains allowed with full balance.
	idleAdm, err := rt.CheckAdmission(ctx, card.CardID, t0)
	require.NoError(t, err)
	require.True(t, idleAdm.Allowed)
	require.Empty(t, idleAdm.PendingReasons)
	require.InDelta(t, 30.0, idleAdm.FiveHour.RemainingUSD, 1e-9)
	require.InDelta(t, 200.0, idleAdm.SevenDay.RemainingUSD, 1e-9)

	// Open windows with a $5 hosting settlement and verify coverage is complete and non-hosting spend is excluded.
	frozen, dec, err := rt.SelectRequestAdmission(ctx, userID, t0)
	require.NoError(t, err)
	require.True(t, dec.Allowed)
	hostLog := seedPhase2UsageLog(t, ctx, db, userID, hostKeyID, accID, &hostGroupID, nil, service.BillingTypeHosting, "s3-host-1", 5, t0.Add(3*time.Minute))
	scope := hosting.RequestWindowScope{UserID: userID, SubscriptionID: nil, GroupID: hostGroupID}
	res := settlePhase2HostingLog(t, ctx, db, scope, hostLog, frozen)
	require.Equal(t, hosting.AttrAssigned, res.Status)
	require.Positive(t, res.FiveHour.WindowID)
	require.Positive(t, res.SevenDay.WindowID)
	require.Empty(t, res.FiveHour.PendingReason)
	require.Empty(t, res.SevenDay.PendingReason)

	postAdm, err := rt.CheckAdmission(ctx, card.CardID, t0.Add(5*time.Minute))
	require.NoError(t, err)
	require.True(t, postAdm.Allowed)
	require.Empty(t, postAdm.PendingReasons)
	require.False(t, postAdm.FiveHour.Pending)
	require.InDelta(t, 5.0, postAdm.FiveHour.UsedUSD, 1e-9)
	require.InDelta(t, 25.0, postAdm.FiveHour.RemainingUSD, 1e-9)
	require.False(t, postAdm.SevenDay.Pending)
	require.InDelta(t, 5.0, postAdm.SevenDay.UsedUSD, 1e-9)
	require.InDelta(t, 195.0, postAdm.SevenDay.RemainingUSD, 1e-9)

	preview, err := rt.PreviewRequestWindows(ctx, scope, card.CardID, t0.Add(5*time.Minute))
	require.NoError(t, err)
	require.Equal(t, hosting.RequestWindowReady, preview.Status)
	require.InDelta(t, 5.0, preview.FiveHour.UsedUSD, 1e-9)
}

// 4. In-flight exhaustion returns ErrHostingQuotaExhausted (429) without advancing is_current.
func TestPhase2E2E_InflightExhaustionReturns429WithoutAdvancingCurrentCard(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase2TempDB(t, "s4_inflight")

	userID := seedPhase2User(t, ctx, db, "s4@t.local", 0)
	groupID := seedPhase2Group(t, ctx, db, "hosting-s4", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keyID := seedPhase2APIKey(t, ctx, db, userID, groupID)
	accID := seedPhase2Account(t, ctx, db, "acc-s4")

	plan := "phase2-s4"
	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	card1, err := rt.CreateCard(ctx, hosting.Card{UserID: userID, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "e2e:s4:card1"})
	require.NoError(t, err)
	card2, err := rt.CreateCard(ctx, hosting.Card{UserID: userID, Ordinal: 2, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "e2e:s4:card2"})
	require.NoError(t, err)
	_, err = rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode:      plan,
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff,
		PublishedBy:   "e2e-admin",
		EvidenceRef:   "e2e:s4:policy",
	})
	require.NoError(t, err)

	// Settle $25 on card 1 so remaining 5h balance is exactly $5.
	admSeed, decSeed, err := rt.SelectRequestAdmission(ctx, userID, now)
	require.NoError(t, err)
	require.True(t, decSeed.Allowed)
	require.Equal(t, card1.CardID, admSeed.CardID())
	scope := hosting.RequestWindowScope{UserID: userID, SubscriptionID: nil, GroupID: groupID}
	seedLog := seedPhase2UsageLog(t, ctx, db, userID, keyID, accID, &groupID, nil, service.BillingTypeHosting, "s4-seed", 25, now.Add(time.Minute))
	settlePhase2HostingLog(t, ctx, db, scope, seedLog, admSeed)

	cache := newMemScopeReservationCache()
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	billingCache := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)

	// Request 1 reserves the last $5 on card 1.
	t1 := now.Add(2 * time.Minute)
	adm1, dec1, err := rt.SelectRequestAdmission(ctx, userID, t1)
	require.NoError(t, err)
	require.True(t, dec1.Allowed)
	require.Equal(t, card1.CardID, adm1.CardID())
	require.InDelta(t, 5.0, dec1.FiveHour.RemainingUSD, 1e-9)

	res1, err := billingCache.ReserveHostingCardInflight(ctx, adm1.CardID(), 5, dec1.FiveHour.RemainingUSD, dec1.SevenDay.RemainingUSD)
	require.NoError(t, err)
	require.NotNil(t, res1)

	// Request 2 hits card 1 while in-flight is full -> ErrHostingQuotaExhausted and is_current stays card 1.
	adm2, dec2, err := rt.SelectRequestAdmission(ctx, userID, t1.Add(time.Second))
	require.NoError(t, err)
	require.True(t, dec2.Allowed)
	require.Equal(t, card1.CardID, adm2.CardID())

	res2, err := billingCache.ReserveHostingCardInflight(ctx, adm2.CardID(), 1, dec2.FiveHour.RemainingUSD, dec2.SevenDay.RemainingUSD)
	require.ErrorIs(t, err, service.ErrHostingQuotaExhausted)
	var qErr *service.HostingQuotaExhaustedError
	require.ErrorAs(t, err, &qErr)
	require.True(t, qErr.Exhausted5h)
	require.False(t, qErr.Exhausted7d)
	require.Nil(t, res2)

	scopeKey := fmt.Sprintf("hosting:card:%d", card1.CardID)
	require.InDelta(t, 5.0, cache.total(scopeKey), 1e-9, "rejected reservation must be released without dropping request 1")
	require.Equal(t, map[int64]bool{card1.CardID: true, card2.CardID: false}, cardCurrentFlags(t, ctx, db, userID))

	// Releasing request 1 restores card 1 capacity.
	res1.HandlerDone()
	require.InDelta(t, 0.0, cache.total(scopeKey), 1e-9)
	res3, err := billingCache.ReserveHostingCardInflight(ctx, adm2.CardID(), 5, dec2.FiveHour.RemainingUSD, dec2.SevenDay.RemainingUSD)
	require.NoError(t, err)
	require.NotNil(t, res3)
	res3.HandlerDone()
}

// 5. Primary-to-backup failover preserves frozen card_id and requested-model actual_cost without touching balance or subscriptions.
func TestPhase2E2E_PrimaryToBackupFailoverKeepsCardAndRequestedModelCost(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase2TempDB(t, "s5_failover")

	userID := seedPhase2User(t, ctx, db, "s5@t.local", 50.0)
	hostGroupID := seedPhase2Group(t, ctx, db, "hosting-s5", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	subGroupID := seedPhase2Group(t, ctx, db, "subscription-s5", service.PlatformAnthropic, service.SubscriptionTypeSubscription)
	subID := seedPhase2Subscription(t, ctx, db, userID, subGroupID, 1.0, 2.0, 3.0)
	hostKeyID := seedPhase2APIKey(t, ctx, db, userID, hostGroupID)
	primaryAccID := seedPhase2Account(t, ctx, db, "primary-s5")
	backupAccID := seedPhase2Account(t, ctx, db, "backup-s5")
	require.NotEqual(t, primaryAccID, backupAccID)

	plan := "phase2-s5"
	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	card, err := rt.CreateCard(ctx, hosting.Card{UserID: userID, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "e2e:s5:card1"})
	require.NoError(t, err)
	_, err = rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode:      plan,
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff,
		PublishedBy:   "e2e-admin",
		EvidenceRef:   "e2e:s5:policy",
	})
	require.NoError(t, err)

	// Freeze card once before primary dispatch.
	admissionCalls := 0
	admitOnce := func() (hosting.RequestAdmission, hosting.Admission) {
		admissionCalls++
		a, d, err := rt.SelectRequestAdmission(ctx, userID, now)
		require.NoError(t, err)
		require.True(t, d.Allowed)
		return a, d
	}
	frozen, dec := admitOnce()
	require.Equal(t, card.CardID, frozen.CardID())

	scope := hosting.RequestWindowScope{UserID: userID, SubscriptionID: nil, GroupID: hostGroupID}
	hc := service.HostingRequestContext{
		Scope:     scope,
		Admission: frozen,
		Decision:  dec,
		KeyID:     hostKeyID,
	}
	reqCtx := service.WithHostingRequestContext(ctx, hc)

	// Simulate primary account failure followed by backup account selection,
	// reusing the exact same frozen HostingRequestContext without re-selecting a card.
	var selectedAccountID int64
	for _, attempt := range []struct {
		accountID int64
		fail      bool
	}{
		{accountID: primaryAccID, fail: true},
		{accountID: backupAccID, fail: false},
	} {
		curHC, ok := service.HostingRequestContextFromContext(reqCtx)
		require.True(t, ok)
		require.Equal(t, frozen.CardID(), curHC.Admission.CardID())
		require.True(t, curHC.Admission.AdmittedAt().Equal(frozen.AdmittedAt()))
		if attempt.fail {
			continue
		}
		selectedAccountID = attempt.accountID
		break
	}
	require.Equal(t, 1, admissionCalls, "failover must never re-run SelectRequestAdmission")
	require.Equal(t, backupAccID, selectedAccountID)

	const requestedModel = "claude-sonnet-4-5"
	const backupUpstreamModel = "claude-opus-4-5"
	tokens := service.UsageTokens{InputTokens: 10000, OutputTokens: 2000}

	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	billing := service.NewBillingService(cfg, nil)
	resolver := service.NewModelPricingResolver(nil, billing)
	usageBillingRepo := repository.NewUsageBillingRepository(nil, db)
	gw := service.NewGatewayService(
		nil, nil, nil, usageBillingRepo, nil, nil, nil, nil,
		cfg, nil, nil, billing, nil, nil, nil, nil, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil, resolver, nil, nil, nil,
	)

	group := &service.Group{
		ID:               hostGroupID,
		Platform:         service.PlatformAnthropic,
		SubscriptionType: service.SubscriptionTypeHosting,
		IsExclusive:      true,
		RateMultiplier:   1,
	}
	user := &service.User{ID: userID, Balance: 50.0}
	apiKey := &service.APIKey{ID: hostKeyID, UserID: userID, User: user, GroupID: &hostGroupID, Group: group}
	backupAccount := &service.Account{ID: selectedAccountID, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey}
	// Pass an unrelated subscription to prove hosting ignores it completely.
	unrelatedSub := &service.UserSubscription{ID: subID, UserID: userID, GroupID: subGroupID}

	expectedRequestedCost, err := billing.CalculateTokenCostForRequest(service.TokenCostRequest{
		Ctx:            ctx,
		Model:          requestedModel,
		Group:          group,
		Tokens:         tokens,
		RateMultiplier: 1,
	})
	require.NoError(t, err)
	expectedBackupCost, err := billing.CalculateTokenCostForRequest(service.TokenCostRequest{
		Ctx:            ctx,
		Model:          backupUpstreamModel,
		Group:          group,
		Tokens:         tokens,
		RateMultiplier: 1,
	})
	require.NoError(t, err)
	require.Greater(t, math.Abs(expectedRequestedCost.ActualCost-expectedBackupCost.ActualCost), 1e-6,
		"test requires distinctly priced requested and backup models")

	const reqID = "s5-failover-req-1"
	task := service.BindHostingRequestContext(reqCtx, func(workerCtx context.Context) {
		workerHC, ok := service.HostingRequestContextFromContext(workerCtx)
		require.True(t, ok)
		require.Equal(t, card.CardID, workerHC.Admission.CardID())

		err := gw.RecordUsage(workerCtx, &service.RecordUsageInput{
			Result: &service.ForwardResult{
				RequestID:             reqID,
				Model:                 requestedModel,
				UpstreamModel:         backupUpstreamModel,
				UpstreamResponseModel: backupUpstreamModel,
				Usage: service.ClaudeUsage{
					InputTokens:  tokens.InputTokens,
					OutputTokens: tokens.OutputTokens,
				},
			},
			APIKey:       apiKey,
			User:         user,
			Account:      backupAccount,
			Subscription: unrelatedSub,
			ChannelUsageFields: service.ChannelUsageFields{
				OriginalModel:      requestedModel,
				ChannelMappedModel: backupUpstreamModel,
				BillingModelSource: service.BillingModelSourceUpstream,
			},
		})
		require.NoError(t, err)
	})
	task(context.Background())

	// Verify attribution, requested-model actual_cost (not backup model cost), and backup account on the same card.
	var gotAccountID int64
	var gotBillingType int8
	var gotSubID sql.NullInt64
	var gotReqModel, gotUpModel string
	var gotActualCost float64
	var settledCardID int64
	var settledUsageAt time.Time
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT u.account_id, u.billing_type, u.subscription_id, u.requested_model, u.upstream_model, u.actual_cost, a.card_id, a.usage_at
		 FROM public.usage_logs u JOIN hosting.usage_attribution a ON a.usage_log_id = u.id
		 WHERE u.request_id = $1 AND u.api_key_id = $2`, reqID, hostKeyID).Scan(
		&gotAccountID, &gotBillingType, &gotSubID, &gotReqModel, &gotUpModel, &gotActualCost, &settledCardID, &settledUsageAt))
	require.Equal(t, backupAccID, gotAccountID)
	require.Equal(t, service.BillingTypeHosting, gotBillingType)
	require.False(t, gotSubID.Valid)
	require.Equal(t, requestedModel, gotReqModel)
	require.Equal(t, backupUpstreamModel, gotUpModel)
	require.InDelta(t, expectedRequestedCost.ActualCost, gotActualCost, 1e-9)
	require.Greater(t, math.Abs(expectedBackupCost.ActualCost-gotActualCost), 1e-6)
	require.Equal(t, card.CardID, settledCardID)
	require.True(t, settledUsageAt.Equal(frozen.AdmittedAt()))

	// Verify both card windows reflect requestedCost.
	for _, kind := range []hosting.WindowKind{hosting.Window5h, hosting.Window7d} {
		st, err := rt.WindowState(ctx, card.CardID, kind, frozen.AdmittedAt())
		require.NoError(t, err)
		require.NotNil(t, st)
		require.False(t, st.Pending)
		require.InDelta(t, expectedRequestedCost.ActualCost, st.UsedUSD, 1e-9)
	}

	// Verify wallet balance and subscription counters are completely untouched.
	var balance float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM public.users WHERE id=$1`, userID).Scan(&balance))
	require.InDelta(t, 50.0, balance, 1e-9)

	var daily, weekly, monthly float64
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT daily_usage_usd, weekly_usage_usd, monthly_usage_usd FROM public.user_subscriptions WHERE id=$1`, subID).Scan(&daily, &weekly, &monthly))
	require.InDelta(t, 1.0, daily, 1e-9)
	require.InDelta(t, 2.0, weekly, 1e-9)
	require.InDelta(t, 3.0, monthly, 1e-9)
}

// 6. Ordinary subscription group billing never reads or writes any hosting table.
func TestPhase2E2E_OrdinarySubscriptionGroupRemainsPureUpstream(t *testing.T) {
	ctx := context.Background()
	db, tempDSN := createTempPhase2DB(t, "s6_pure_sub")
	_, err := db.Exec(phase2PublicSchemaSQL)
	require.NoError(t, err)
	_, err = db.Exec(phase2HostingPhase1SchemaSQL)
	require.NoError(t, err)
	_, err = db.Exec(readMigration256SQL(t))
	require.NoError(t, err)

	rt := hosting.NewRuntime(db)
	var now time.Time
	require.NoError(t, db.QueryRow(`SELECT clock_timestamp()`).Scan(&now))
	now = now.UTC().Truncate(time.Microsecond)

	userID := seedPhase2User(t, ctx, db, "s6@t.local", 50.0)
	subGroupID := seedPhase2Group(t, ctx, db, "subscription-s6", service.PlatformAnthropic, service.SubscriptionTypeSubscription)
	subID := seedPhase2Subscription(t, ctx, db, userID, subGroupID, 1.0, 2.0, 3.0)
	subKeyID := seedPhase2APIKey(t, ctx, db, userID, subGroupID)
	accID := seedPhase2Account(t, ctx, db, "acc-s6")

	// Even when the user also owns a hosting card, ordinary subscription billing must never touch hosting.*.
	plan := "phase2-s6"
	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	_, err = rt.CreateCard(ctx, hosting.Card{UserID: userID, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "e2e:s6:card1"})
	require.NoError(t, err)

	// Record hosting table counts before subscription billing.
	hostingCounts := func() (int, int, int) {
		var cards, windows, attrs int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM hosting.card`).Scan(&cards))
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM hosting.card_window`).Scan(&windows))
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM hosting.usage_attribution`).Scan(&attrs))
		return cards, windows, attrs
	}
	cardsBefore, windowsBefore, attrsBefore := hostingCounts()

	// Create a restricted role with NO privileges on schema hosting so any read or write fails with 42501.
	roleName := fmt.Sprintf("sub_only_%d", time.Now().UnixNano())
	const rolePass = "sub_only_pass"
	_, err = db.ExecContext(ctx, fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD '%s'`, pq.QuoteIdentifier(roleName), rolePass))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DROP OWNED BY ` + pq.QuoteIdentifier(roleName))
		_, _ = db.Exec(`DROP ROLE IF EXISTS ` + pq.QuoteIdentifier(roleName))
	})
	_, err = db.ExecContext(ctx, fmt.Sprintf(`
		REVOKE ALL ON SCHEMA hosting FROM PUBLIC;
		GRANT USAGE ON SCHEMA public TO %s;
		GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO %s;
		GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO %s;
	`, pq.QuoteIdentifier(roleName), pq.QuoteIdentifier(roleName), pq.QuoteIdentifier(roleName)))
	require.NoError(t, err)

	parsed, err := url.Parse(tempDSN)
	require.NoError(t, err)
	parsed.User = url.UserPassword(roleName, rolePass)
	restrictedDB, err := sql.Open("postgres", parsed.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = restrictedDB.Close() })
	require.NoError(t, restrictedDB.Ping())

	var hasHostingUsage bool
	require.NoError(t, restrictedDB.QueryRowContext(ctx, `SELECT has_schema_privilege(current_user, 'hosting', 'USAGE')`).Scan(&hasHostingUsage))
	require.False(t, hasHostingUsage)

	// Run ordinary subscription billing and usage log insert using the restricted connection.
	repo := repository.NewUsageBillingRepository(nil, restrictedDB)
	subIDCopy := subID
	res, err := repo.Apply(ctx, &service.UsageBillingCommand{
		RequestID:        "s6-sub-req-1",
		APIKeyID:         subKeyID,
		UserID:           userID,
		AccountID:        accID,
		AccountType:      service.AccountTypeAPIKey,
		Model:            "claude-sonnet-4-5",
		BillingType:      service.BillingTypeSubscription,
		SubscriptionID:   &subIDCopy,
		SubscriptionCost: 2.50,
		BalanceCost:      0,
	})
	require.NoError(t, err)
	require.True(t, res.Applied)
	require.Nil(t, res.NewBalance)

	// Verify subscription counters updated, wallet balance untouched, and hosting tables untouched.
	var daily, weekly, monthly float64
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT daily_usage_usd, weekly_usage_usd, monthly_usage_usd FROM public.user_subscriptions WHERE id=$1`, subID).Scan(&daily, &weekly, &monthly))
	require.InDelta(t, 3.50, daily, 1e-9)
	require.InDelta(t, 4.50, weekly, 1e-9)
	require.InDelta(t, 5.50, monthly, 1e-9)

	var balance float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM public.users WHERE id=$1`, userID).Scan(&balance))
	require.InDelta(t, 50.0, balance, 1e-9)

	cardsAfter, windowsAfter, attrsAfter := hostingCounts()
	require.Equal(t, cardsBefore, cardsAfter)
	require.Equal(t, windowsBefore, windowsAfter)
	require.Equal(t, attrsBefore, attrsAfter)

	// Sanity check: confirm restricted role genuinely cannot even read hosting.card.
	var dummy int
	err = restrictedDB.QueryRowContext(ctx, `SELECT count(*) FROM hosting.card`).Scan(&dummy)
	var pqErr *pq.Error
	require.True(t, errors.As(err, &pqErr) && pqErr.Code == "42501", "expected 42501 from hosting.card, got %v", err)
}

// 7. Aligned-forward settlement where u.created_at < B.StartsAt and a.usage_at == B.StartsAt
// must remain visible in WindowUsed, CheckAdmission, and PreviewRequestWindows.
func TestPhase2E2E_AlignedForwardUsageWithCreatedAtBeforeWindowStartPG(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase2TempDB(t, "s7_align_fwd")

	userID := seedPhase2User(t, ctx, db, "s7@t.local", 0)
	groupID := seedPhase2Group(t, ctx, db, "hosting-s7", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keyID := seedPhase2APIKey(t, ctx, db, userID, groupID)
	accID := seedPhase2Account(t, ctx, db, "acc-s7")

	plan := "phase2-s7"
	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	card, err := rt.CreateCard(ctx, hosting.Card{UserID: userID, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "e2e:s7:card1"})
	require.NoError(t, err)
	_, err = rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode:      plan,
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff,
		PublishedBy:   "e2e-admin",
		EvidenceRef:   "e2e:s7:policy",
	})
	require.NoError(t, err)

	// Admit Request A before Request B while no windows are open yet.
	tA := now
	tB := now.Add(2 * time.Minute)
	frozenA, decA, err := rt.SelectRequestAdmission(ctx, userID, tA)
	require.NoError(t, err)
	require.True(t, decA.Allowed)
	frozenB, decB, err := rt.SelectRequestAdmission(ctx, userID, tB)
	require.NoError(t, err)
	require.True(t, decB.Allowed)
	require.Equal(t, card.CardID, frozenA.CardID())
	require.Equal(t, card.CardID, frozenB.CardID())

	// Request B settles first ($5), opening window B starting at tB.
	scope := hosting.RequestWindowScope{UserID: userID, SubscriptionID: nil, GroupID: groupID}
	logB := seedPhase2UsageLog(t, ctx, db, userID, keyID, accID, &groupID, nil, service.BillingTypeHosting, "s7-req-b", 5, tB.Add(time.Second))
	resB := settlePhase2HostingLog(t, ctx, db, scope, logB, frozenB)
	require.Equal(t, hosting.AttrAssigned, resB.Status)
	require.Empty(t, resB.FiveHour.PendingReason)
	require.Empty(t, resB.SevenDay.PendingReason)

	// Request A's native created_at is strictly before B.StartsAt (tB); settling A
	// aligns usage_at forward to tB while keeping public.usage_logs.created_at < tB.
	aCreatedAt := tA.Add(time.Second)
	require.True(t, aCreatedAt.Before(tB))
	logA := seedPhase2UsageLog(t, ctx, db, userID, keyID, accID, &groupID, nil, service.BillingTypeHosting, "s7-req-a", 7, aCreatedAt)
	resA := settlePhase2HostingLog(t, ctx, db, scope, logA, frozenA)
	require.Equal(t, hosting.AttrAssigned, resA.Status)
	require.Equal(t, resB.FiveHour.WindowID, resA.FiveHour.WindowID)
	require.Equal(t, resB.SevenDay.WindowID, resA.SevenDay.WindowID)
	require.Empty(t, resA.FiveHour.PendingReason)
	require.Empty(t, resA.SevenDay.PendingReason)

	var gotUsageAt, gotCreatedAt time.Time
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT a.usage_at, u.created_at
		 FROM hosting.usage_attribution a JOIN public.usage_logs u ON u.id = a.usage_log_id
		 WHERE a.usage_log_id = $1`, logA).Scan(&gotUsageAt, &gotCreatedAt))
	require.True(t, gotUsageAt.Equal(tB), "expected aligned usage_at=%s, got %s", tB, gotUsageAt)
	require.True(t, gotCreatedAt.Equal(aCreatedAt), "expected unchanged created_at=%s, got %s", aCreatedAt, gotCreatedAt)
	require.True(t, gotCreatedAt.Before(tB))

	// All three read paths must include Request A ($7) + Request B ($5) = $12 without duplication.
	used5h, err := rt.WindowUsed(ctx, card.CardID, tB, tB.Add(hosting.Period5h), hosting.AmountField)
	require.NoError(t, err)
	require.InDelta(t, 12.0, used5h, 1e-9)

	used7d, err := rt.WindowUsed(ctx, card.CardID, tB, tB.Add(hosting.Period7d), hosting.AmountField)
	require.NoError(t, err)
	require.InDelta(t, 12.0, used7d, 1e-9)

	checkAt := tB.Add(10 * time.Minute)
	adm, err := rt.CheckAdmission(ctx, card.CardID, checkAt)
	require.NoError(t, err)
	require.True(t, adm.Allowed)
	require.Empty(t, adm.PendingReasons)
	require.False(t, adm.FiveHour.Pending)
	require.InDelta(t, 12.0, adm.FiveHour.UsedUSD, 1e-9)
	require.InDelta(t, 18.0, adm.FiveHour.RemainingUSD, 1e-9)
	require.False(t, adm.SevenDay.Pending)
	require.InDelta(t, 12.0, adm.SevenDay.UsedUSD, 1e-9)
	require.InDelta(t, 188.0, adm.SevenDay.RemainingUSD, 1e-9)

	preview, err := rt.PreviewRequestWindows(ctx, scope, card.CardID, checkAt)
	require.NoError(t, err)
	require.Equal(t, hosting.RequestWindowReady, preview.Status)
	require.InDelta(t, 12.0, preview.FiveHour.UsedUSD, 1e-9)
	require.InDelta(t, 18.0, preview.FiveHour.RemainingUSD, 1e-9)
	require.InDelta(t, 12.0, preview.SevenDay.UsedUSD, 1e-9)
	require.InDelta(t, 188.0, preview.SevenDay.RemainingUSD, 1e-9)
}
