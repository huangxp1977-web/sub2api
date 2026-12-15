package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

type hosting404Checkpoint struct {
	Killed, Healthy, Rejected, Locked, Persisted int64
	Evidence, Financial, PostmasterStart         string
}

func TestHostingPostCommitIsolation(t *testing.T) {
	if os.Getenv("HOSTING_404_PG_TEST") != "1" {
		t.Skip("requires the disposable localhost PostgreSQL fixture")
	}
	const dsn = "postgres://hosting@127.0.0.1:5432/postgres?sslmode=disable"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()

	snapshot := func(q string) string {
		t.Helper()
		var s string
		require.NoError(t, db.QueryRowContext(ctx, q).Scan(&s))
		return s
	}
	require.Equal(t, "on/on", snapshot(`SELECT current_setting('synchronous_commit') || '/' || current_setting('fsync')`))
	scope := hosting.RequestWindowScope{UserID: 14, SubscriptionID: 15, GroupID: 3}
	assertMissing := func(id int64) {
		t.Helper()
		_, err := hosting.RecoverSettledUsage(ctx, db, scope, id)
		require.ErrorIs(t, err, hosting.ErrRecordIntentMissing)
		require.EqualError(t, err, fmt.Sprintf("%s: usage log %d", hosting.ErrRecordIntentMissing, id))
	}
	const financial = `SELECT jsonb_build_object(
		'native',(SELECT jsonb_agg(to_jsonb(u) ORDER BY id) FROM public.usage_logs u),
		'users',(SELECT jsonb_agg(to_jsonb(u) ORDER BY id) FROM public.users u),
		'accounts',(SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM public.accounts a),
		'subscriptions',(SELECT jsonb_agg(to_jsonb(s) ORDER BY id) FROM public.user_subscriptions s),
		'dedup',(SELECT jsonb_agg(to_jsonb(d) ORDER BY id) FROM public.usage_billing_dedup d),
		'archive',(SELECT jsonb_agg(to_jsonb(d) ORDER BY id) FROM public.usage_billing_dedup_archive d),
		'old_pending',(SELECT jsonb_agg(to_jsonb(e) ORDER BY usage_log_id) FROM fulfillment_v1.exceptions e),
		'old_receipts',(SELECT jsonb_agg(to_jsonb(r) ORDER BY usage_log_id) FROM fulfillment_v1.receipts r))::text`
	const hostingState = `SELECT jsonb_build_object(
		'attribution',(SELECT jsonb_agg(to_jsonb(a) ORDER BY usage_log_id) FROM hosting.usage_attribution a),
		'cards',(SELECT jsonb_agg(to_jsonb(c) ORDER BY card_id) FROM hosting.card c),
		'windows',(SELECT jsonb_agg(to_jsonb(w) ORDER BY window_id) FROM hosting.card_window w))::text`
	const currentCard = `SELECT card_id::text FROM hosting.card WHERE user_id=14 AND is_current`
	const postmasterStart = `SELECT pg_postmaster_start_time()::text`
	const checkpointPath = "/out/hosting-404-checkpoint.json"
	phase := os.Getenv("HOSTING_404_PHASE")
	var checkpoint hosting404Checkpoint
	switch phase {
	case "seed":
		checkpoint = seedHosting404(t, ctx, db, scope, snapshot, assertMissing)
		require.Equal(t, "2", snapshot(currentCard))
		checkpoint.Financial = snapshot(financial)
		checkpoint.PostmasterStart = snapshot(postmasterStart)
		data, err := json.Marshal(checkpoint)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(checkpointPath, data, 0600))
	case "replay":
		data, err := os.ReadFile(checkpointPath)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &checkpoint))
		require.NotEmpty(t, checkpoint.PostmasterStart)
		require.NotEqual(t, checkpoint.PostmasterStart, snapshot(postmasterStart), "PostgreSQL must restart between seed and replay")
		require.Equal(t, checkpoint.Financial, snapshot(financial))
		require.Equal(t, "2", snapshot(currentCard))

		for _, entry := range []struct {
			requestID string
			id        int64
		}{
			{"404-killed", checkpoint.Killed},
			{"404-healthy", checkpoint.Healthy},
			{"404-check", checkpoint.Rejected},
			{"404-locked", checkpoint.Locked},
			{"404-assignment", checkpoint.Persisted},
		} {
			var id int64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT id FROM public.usage_logs WHERE request_id=$1 AND api_key_id=70`, entry.requestID).Scan(&id))
			require.Equal(t, entry.id, id, entry.requestID)
		}
		for _, id := range []int64{checkpoint.Killed, checkpoint.Rejected, checkpoint.Locked} {
			assertMissing(id)
		}
		var evidence string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT evidence_ref FROM hosting.usage_attribution
			WHERE usage_log_id=$1 AND status='pending' AND card_id IS NULL AND pending_reason='recording_intent_v1'`, checkpoint.Persisted).Scan(&evidence))
		require.Equal(t, checkpoint.Evidence, evidence)
		var healthyCard int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT card_id FROM hosting.usage_attribution
			WHERE usage_log_id=$1 AND status='assigned'`, checkpoint.Healthy).Scan(&healthyCard))
		require.Equal(t, int64(1), healthyCard)

		// This process has no request context or admission, just the persisted ID.
		replay := func() {
			t.Helper()
			result, err := hosting.RecoverSettledUsage(ctx, db, scope, checkpoint.Persisted)
			require.NoError(t, err)
			require.Equal(t, hosting.AttrAssigned, result.Status)
			require.Equal(t, int64(1), result.CardID)
			var assignedEvidence string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT evidence_ref FROM hosting.usage_attribution
				WHERE usage_log_id=$1 AND status='assigned'`, checkpoint.Persisted).Scan(&assignedEvidence))
			require.Equal(t, checkpoint.Evidence, assignedEvidence)
			require.Equal(t, checkpoint.Financial, snapshot(financial))
			require.Equal(t, "2", snapshot(currentCard))
		}
		replay()
		assigned := snapshot(hostingState)
		for i := 0; i < 3; i++ {
			replay()
			require.Equal(t, assigned, snapshot(hostingState))
		}
		for _, id := range []int64{checkpoint.Killed, checkpoint.Rejected, checkpoint.Locked} {
			assertMissing(id)
		}
		require.Equal(t, checkpoint.Financial, snapshot(financial))
		require.Equal(t, assigned, snapshot(hostingState))
	default:
		t.Fatalf("HOSTING_404_PHASE must be seed or replay, got %q", phase)
	}
	t.Logf("phase=%s killed=%d healthy=%d rejected=%d locked=%d persisted=%d", phase,
		checkpoint.Killed, checkpoint.Healthy, checkpoint.Rejected, checkpoint.Locked, checkpoint.Persisted)
	t.Logf("phase=%s final counters: %s", phase, snapshot(`SELECT jsonb_build_object(
		'native',(SELECT count(*) FROM public.usage_logs),
		'dedup',(SELECT count(*) FROM public.usage_billing_dedup),
		'canonical',(SELECT count(*) FROM fulfillment_v1.exceptions) + (SELECT count(*) FROM fulfillment_v1.receipts),
		'pending',(SELECT count(*) FROM hosting.usage_attribution WHERE status='pending'),
		'assigned',(SELECT count(*) FROM hosting.usage_attribution WHERE status='assigned'),
		'daily_usd',daily_usage_usd,'weekly_usd',weekly_usage_usd,'monthly_usd',monthly_usage_usd)
		FROM public.user_subscriptions WHERE id=15`))
}

func seedHosting404(t *testing.T, ctx context.Context, db *sql.DB, scope hosting.RequestWindowScope, snapshot func(string) string, assertMissing func(int64)) hosting404Checkpoint {
	t.Helper()
	binary, contract := strings.Repeat("a", 64), strings.Repeat("b", 64)
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_DB328_SCOPES", "14:15:3")
	t.Setenv("FULFILLMENT_BINARY_SHA256", binary)
	t.Setenv("FULFILLMENT_CONTRACT_SHA256", contract)

	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	require.Equal(t, "on/on", snapshot(`SELECT current_setting('synchronous_commit') || '/' || current_setting('fsync')`))
	exec(`INSERT INTO public.users(id) VALUES(14);
		INSERT INTO public.groups VALUES(3,NULL);
		INSERT INTO public.accounts VALUES(99);
		INSERT INTO public.user_subscriptions(id,user_id,group_id) VALUES(15,14,3);
		INSERT INTO fulfillment_v1.entitlements VALUES(14,15,3);
		INSERT INTO hosting.card(user_id,ordinal,plan_code,effective_at,expires_at,evidence_ref,is_current)
		VALUES (14,1,'fixture',clock_timestamp()-interval '10 minutes',clock_timestamp()+interval '30 days','fixture:original',true),
		       (14,2,'fixture',clock_timestamp()-interval '10 minutes',clock_timestamp()+interval '30 days','fixture:successor',false)`)
	exec(`ALTER TABLE public.groups ADD COLUMN IF NOT EXISTS status text, ADD COLUMN IF NOT EXISTS deleted_at timestamptz;
		UPDATE public.groups SET status='active' WHERE id=3;
		CREATE TABLE IF NOT EXISTS public.api_keys(id bigint PRIMARY KEY,user_id bigint,group_id bigint,status text,expires_at timestamptz,deleted_at timestamptz);
		CREATE TABLE IF NOT EXISTS public.account_groups(account_id bigint,group_id bigint,PRIMARY KEY(account_id,group_id));
		INSERT INTO public.api_keys (id,user_id,group_id,status) VALUES(70,14,3,'active');
		INSERT INTO public.account_groups VALUES(99,3);`)

	exec(`INSERT INTO fulfillment_v1.runs VALUES($1,$2,$3,0,clock_timestamp())`, "runtime:db328-r1:"+binary, binary, contract)

	// A normal SELECT can see this transaction's own uncommitted writes. Check
	// MVCC snapshot visibility as well, excluding the trigger's own XID, so the
	// marker proves both rows were already visible to another fresh snapshot.
	// Sequence advances survive both statement failure and backend death.
	exec(`CREATE SEQUENCE hosting.test_404_visible;
		CREATE SEQUENCE hosting.test_404_assignment;
		CREATE FUNCTION hosting.test_404_observe() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.status='pending' THEN
				IF EXISTS (
					SELECT 1 FROM public.usage_logs u JOIN public.usage_billing_dedup d USING (request_id,api_key_id)
					WHERE u.id=NEW.usage_log_id AND u.xmin=d.xmin
					  AND u.xmin::text::xid8 <> pg_current_xact_id()
					  AND pg_visible_in_snapshot(u.xmin::text::xid8, pg_current_snapshot())
				) THEN
					PERFORM nextval('hosting.test_404_visible');
				END IF;
				IF EXISTS (SELECT 1 FROM public.usage_logs WHERE id=NEW.usage_log_id AND request_id='404-killed') THEN
					PERFORM pg_terminate_backend(pg_backend_pid());
					PERFORM pg_sleep(1);
				END IF;
			ELSIF NEW.status='assigned' THEN
				PERFORM nextval('hosting.test_404_assignment');
			END IF;
			RETURN NEW;
		END; $$;
		CREATE TRIGGER test_404_observe BEFORE INSERT ON hosting.usage_attribution
		FOR EACH ROW EXECUTE FUNCTION hosting.test_404_observe()`)

	user := &service.User{ID: scope.UserID}
	group := &service.Group{ID: scope.GroupID, SubscriptionType: service.SubscriptionTypeHosting}
	sub := &service.UserSubscription{ID: scope.SubscriptionID, UserID: user.ID, GroupID: group.ID}
	key := &service.APIKey{ID: 70, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
	repo := NewUsageBillingRepository(nil, db)
	gw := service.NewGatewayService(
		nil, nil, nil, repo, nil, nil, nil, nil, &config.Config{},
		nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil,
		nil, nil, nil, nil,
	)

	ids := make(map[int64]bool)
	apply := func(name string) int64 {
		t.Helper()
		observation := gw.FreezeHostingUsageObservation(ctx, user.ID, key, sub, 99)
		cmd := &service.UsageBillingCommand{
			RequestID: name, UserID: user.ID, SubscriptionID: &sub.ID, APIKeyID: key.ID, AccountID: 99, SubscriptionCost: 1.25,
			UsageLog: &service.UsageLog{
				RequestID: name, UserID: user.ID, SubscriptionID: &sub.ID, GroupID: &group.ID, APIKeyID: key.ID,
				AccountID: 99, ActualCost: 1.25, TotalCost: 2, CreatedAt: time.Now().UTC(),
			},
		}
		result, err := repo.Apply(observation.WithContext(ctx), cmd)
		require.NoError(t, err, name)
		require.Equal(t, &service.UsageBillingApplyResult{Applied: true}, result, name)
		var id int64
		var nativeCount, dedupCount, canonicalCount int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT u.id,
			(SELECT count(*) FROM public.usage_logs n WHERE n.request_id=u.request_id),
			(SELECT count(*) FROM public.usage_billing_dedup d WHERE d.request_id=u.request_id AND d.api_key_id=u.api_key_id),
			(SELECT count(*) FROM fulfillment_v1.exceptions e WHERE e.usage_log_id=u.id)
			  + (SELECT count(*) FROM fulfillment_v1.receipts r WHERE r.usage_log_id=u.id)
			FROM public.usage_logs u WHERE u.request_id=$1 AND u.user_id=14 AND u.subscription_id=15 AND u.group_id=3
			AND u.api_key_id=70 AND u.account_id=99 AND u.actual_cost=1.25 AND u.total_cost=2`, name).
			Scan(&id, &nativeCount, &dedupCount, &canonicalCount))
		require.Positive(t, id)
		require.False(t, ids[id], name)
		ids[id] = true
		require.Equal(t, 1, nativeCount, name)
		require.Equal(t, 1, dedupCount, name)
		require.Equal(t, 1, canonicalCount, name)
		var daily, weekly, monthly float64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT daily_usage_usd,weekly_usage_usd,monthly_usage_usd
			FROM public.user_subscriptions WHERE id=15`).Scan(&daily, &weekly, &monthly))
		want := 1.25 * float64(len(ids))
		require.Equal(t, []float64{want, want, want}, []float64{daily, weekly, monthly}, name)
		files, err := os.ReadDir(service.DefaultBillingJournal().Dir)
		if !os.IsNotExist(err) {
			require.NoError(t, err)
		}
		require.Empty(t, files, name)
		return id
	}
	visible := func() string {
		return snapshot(`SELECT CASE WHEN is_called THEN last_value ELSE 0 END::text FROM hosting.test_404_visible`)
	}
	assignmentAttempts := func() int64 {
		t.Helper()
		var n int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM hosting.test_404_assignment`).Scan(&n))
		return n
	}

	// Run the transport fault first: on the old source this kills the finance
	// transaction itself, so Apply fails before a native ID can be returned.
	killed := apply("404-killed")
	assertMissing(killed)
	require.Equal(t, "1", visible())

	healthy := apply("404-healthy")
	var card int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT card_id FROM hosting.usage_attribution
		WHERE usage_log_id=$1 AND status='assigned'`, healthy).Scan(&card))
	require.Equal(t, int64(1), card)
	require.Equal(t, "2", visible())

	// A real CHECK rejects only pending inserts (23514), after the trigger.
	exec(`ALTER TABLE hosting.usage_attribution ADD CONSTRAINT test_404_checkpoint_check CHECK (status <> 'pending') NOT VALID`)
	rejected := apply("404-check")
	exec(`ALTER TABLE hosting.usage_attribution DROP CONSTRAINT test_404_checkpoint_check`)
	assertMissing(rejected)
	require.Equal(t, "3", visible())

	lock, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer lock.Rollback()
	_, err = lock.ExecContext(ctx, `LOCK TABLE hosting.usage_attribution IN SHARE MODE`)
	require.NoError(t, err)
	// Confirm the fixture blocks an independent writer with 55P03.
	probe, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer probe.Rollback()
	_, err = probe.ExecContext(ctx, `LOCK TABLE hosting.usage_attribution IN ROW EXCLUSIVE MODE NOWAIT`)
	var pgErr *pq.Error
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "55P03", string(pgErr.Code))
	require.NoError(t, probe.Rollback())
	start := time.Now()
	locked := apply("404-locked")
	require.Less(t, time.Since(start), 2*time.Second)
	require.NoError(t, lock.Rollback())
	assertMissing(locked)
	require.Equal(t, "3", visible())

	exec(`ALTER TABLE hosting.usage_attribution ADD CONSTRAINT test_404_assignment_check CHECK (status <> 'assigned') NOT VALID`)
	priorAttempts := assignmentAttempts()
	persisted := apply("404-assignment")
	require.Equal(t, "4", visible())
	require.Equal(t, priorAttempts+1, assignmentAttempts())
	var evidence string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT evidence_ref FROM hosting.usage_attribution
		WHERE usage_log_id=$1 AND status='pending' AND card_id IS NULL AND pending_reason='recording_intent_v1'`, persisted).Scan(&evidence))
	require.True(t, strings.HasPrefix(evidence, fmt.Sprintf("hosting_record_v1/%d/1/", persisted)), evidence)
	exec(`ALTER TABLE hosting.usage_attribution DROP CONSTRAINT test_404_assignment_check;
		UPDATE hosting.card SET is_current=false WHERE card_id=1;
		UPDATE hosting.card SET is_current=true WHERE card_id=2`)
	require.Equal(t, "2", snapshot(`SELECT card_id::text FROM hosting.card WHERE user_id=14 AND is_current`))
	return hosting404Checkpoint{Killed: killed, Healthy: healthy, Rejected: rejected, Locked: locked, Persisted: persisted, Evidence: evidence}
}
