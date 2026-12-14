//go:build unit

package handler

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

const hostingForwardModel = "claude-sonnet-4-5"

const hostingForwardClaudeResponse = `{"id":"msg_hosting_fixture","type":"message","role":"assistant","content":[{"type":"text","text":"fixture answer"}],"model":"` + hostingForwardModel + `","stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":50}}`

const hostingForwardDRResponse = `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"fixture answer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":50,"totalTokenCount":150}}}

`

type hostingForwardStep struct {
	account               int64
	host, path, requestID string
	status                int
	body                  string
}

type hostingForwardUpstream struct {
	t              *testing.T
	steps          []hostingForwardStep
	calls          int
	beforeResponse func(int)
}

var _ service.HTTPUpstream = (*hostingForwardUpstream)(nil)

func (u *hostingForwardUpstream) Do(r *http.Request, proxy string, account int64, _ int) (*http.Response, error) {
	return u.respond(r, proxy, account)
}

func (u *hostingForwardUpstream) DoWithTLS(r *http.Request, proxy string, account int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.respond(r, proxy, account)
}

func (u *hostingForwardUpstream) respond(r *http.Request, proxy string, account int64) (*http.Response, error) {
	u.t.Helper()
	require.Less(u.t, u.calls, len(u.steps), "unexpected outbound call: account=%d path=%s", account, r.URL.Path)
	step := u.steps[u.calls]
	u.calls++
	require.Equal(u.t, step.account, account, "outbound call %d", u.calls)
	require.Equal(u.t, step.host, r.URL.Host)
	require.Equal(u.t, step.path, r.URL.Path)
	require.Equal(u.t, http.MethodPost, r.Method)
	require.Empty(u.t, proxy)
	body, err := io.ReadAll(r.Body)
	require.NoError(u.t, err)
	_ = r.Body.Close()
	require.Contains(u.t, string(body), "synthetic hosting prompt")
	header := make(http.Header)
	header.Set("Request-Id", step.requestID)
	header.Set("X-Request-Id", step.requestID)
	header.Set("Content-Type", "application/json")
	if account == 100 {
		header.Set("Content-Type", "text/event-stream")
	}
	if u.beforeResponse != nil {
		u.beforeResponse(u.calls)
	}
	return &http.Response{StatusCode: step.status, Header: header, Body: io.NopCloser(strings.NewReader(step.body))}, nil
}

type hostingForwardSchedulerCache struct {
	fakeSchedulerCache
	accounts []service.Account
}

func (s *hostingForwardSchedulerCache) GetSnapshot(_ context.Context, bucket service.SchedulerBucket) ([]*service.Account, bool, error) {
	if bucket.GroupID != 3 || bucket.Platform != service.PlatformAnthropic || bucket.Mode != service.SchedulerModeMixed {
		return nil, false, fmt.Errorf("unexpected hosting scheduler bucket %s", bucket)
	}
	result := make([]*service.Account, 0, len(s.accounts))
	for _, account := range s.accounts {
		copy := account
		result = append(result, &copy)
	}
	return result, true, nil
}

func (s *hostingForwardSchedulerCache) GetAccount(_ context.Context, id int64) (*service.Account, error) {
	for _, account := range s.accounts {
		if account.ID == id {
			return &account, nil
		}
	}
	return nil, fmt.Errorf("unexpected scheduler account %d", id)
}

type hostingForwardAccountRepo struct {
	service.AccountRepository
	cache *hostingForwardSchedulerCache
}

func (r *hostingForwardAccountRepo) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	return r.cache.GetAccount(ctx, id)
}

func (r *hostingForwardAccountRepo) SetError(context.Context, int64, string) error { return nil }

type hostingForwardSubscriptionRepo struct {
	service.UserSubscriptionRepository
	sub *service.UserSubscription
}

func (r *hostingForwardSubscriptionRepo) GetActiveByUserIDAndGroupID(_ context.Context, userID, groupID int64) (*service.UserSubscription, error) {
	if r.sub.UserID != userID || r.sub.GroupID != groupID {
		return nil, fmt.Errorf("unexpected billing-cache scope %d:%d", userID, groupID)
	}
	return r.sub, nil
}

type hostingForwardSettingsRepo struct {
	service.SettingRepository
}

func (*hostingForwardSettingsRepo) GetValue(context.Context, string) (string, error) {
	return "", service.ErrSettingNotFound
}

func (*hostingForwardSettingsRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

type hostingForwardLoopbackDialer struct{}

func (d hostingForwardLoopbackDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialTimeout(network, address, 5*time.Second)
}

func (d hostingForwardLoopbackDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

func (hostingForwardLoopbackDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if host == "localhost" {
		host = "127.0.0.1"
	}
	if err != nil || network != "tcp" || !net.ParseIP(host).IsLoopback() {
		return nil, fmt.Errorf("HOSTING_FORWARD_TEST_DSN must use loopback TCP")
	}
	return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(host, port))
}

func TestHostingRecordForwardPG(t *testing.T) {
	dsn := os.Getenv("HOSTING_FORWARD_TEST_DSN")
	if dsn == "" {
		t.Skip("HOSTING_FORWARD_TEST_DSN not set (requires a preloaded isolated PostgreSQL database)")
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		t.Fatal("invalid HOSTING_FORWARD_TEST_DSN")
	}
	connector.Dialer(hostingForwardLoopbackDialer{})
	db := sql.OpenDB(connector)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	t.Setenv("DATA_DIR", t.TempDir())
	binary, contract := strings.Repeat("a", 64), strings.Repeat("b", 64)
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_DB328_SCOPES", "14:15:3")
	t.Setenv("FULFILLMENT_BINARY_SHA256", binary)
	t.Setenv("FULFILLMENT_CONTRACT_SHA256", contract)
	t.Setenv("GATEWAY_ANTIGRAVITY_FORWARD_BASE_URL", "prod")

	// The controller loads the four schema layers; only synthetic data is added here.
	exec(`CREATE TABLE IF NOT EXISTS public.api_keys(id bigint PRIMARY KEY,user_id bigint,group_id bigint,status text,expires_at timestamptz,deleted_at timestamptz);
		INSERT INTO public.users(id) VALUES(14);
		INSERT INTO public.groups VALUES(3,NULL),(5,NULL);
		INSERT INTO public.accounts VALUES(99),(100);
		INSERT INTO public.user_subscriptions(id,user_id,group_id) VALUES(15,14,3);
		INSERT INTO public.api_keys(id,user_id,group_id,status) VALUES(70,14,3,'active');
		INSERT INTO fulfillment_v1.entitlements VALUES(14,15,3)`)
	run := "runtime:db328-r1:" + binary
	exec(`INSERT INTO fulfillment_v1.runs VALUES($1,$2,$3,0,clock_timestamp())`, run, binary, contract)
	start, end := time.Now().UTC().Truncate(time.Second).Add(-time.Hour), time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	exec(`INSERT INTO fulfillment_v1.cycles VALUES(14,15,3,$1,$2,'{"source":"hosting-forward"}')`, start, end)
	exec(`INSERT INTO fulfillment_v1.cards VALUES(14,15,3,99,1,$1,NULL,100,'{"source":"hosting-forward"}')`, start)
	high := int64(0)
	identity := fulfillment.Identity{UserID: 14, SubscriptionID: 15, GroupID: 3}
	require.NoError(t, fulfillment.InitializeVerified(ctx, db, fulfillment.InitializationApproval{
		Identity: identity, CycleStart: start, CycleEnd: end, Highwater: &high, RunID: run,
		DrainReference: "fixture:drained", OpeningReference: "fixture:zero", CycleReference: "fixture:cycle",
		OpeningActual: "0", Cards: map[int64]string{99: "fixture:card"},
	}))
	var cardID int64
	var isCurrent bool
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO hosting.card(user_id,ordinal,plan_code,effective_at,expires_at,evidence_ref,is_current)
		VALUES(14,1,'fixture',$2,$1::timestamptz+interval '30 days','fixture:hosting-card',true)
		RETURNING card_id,is_current`, start, start.Add(-7*24*time.Hour)).Scan(&cardID, &isCurrent))
	require.True(t, isCurrent)
	// Seed only expired windows so the normal request must renew both using the policy.
	exec(`INSERT INTO hosting.card_window(card_id,window_kind,starts_at,ends_at,capacity_usd,coverage_status,evidence_ref)
		VALUES($1,'5h',$3,$2,100,'verified','fixture:predecessor'),
		      ($1,'7d',$4,$2,100,'verified','fixture:predecessor')`, cardID, start, start.Add(-5*time.Hour), start.Add(-7*24*time.Hour))
	exec(`INSERT INTO public.settings(key,value) VALUES ('hosting_quota_policy_v1',
		jsonb_build_array(jsonb_build_object('policy_id',1,'plan_code','fixture','capacity_5h_usd',30,'capacity_7d_usd',200,
		'effective_at',$1::timestamptz,'published_at',$1::timestamptz,'published_by','fixture','evidence_ref','fixture:policy'))::text)`, start)

	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 2
	group := &service.Group{ID: 3, Platform: service.PlatformAnthropic, RateMultiplier: 1, SubscriptionType: service.SubscriptionTypeHosting, Status: service.StatusActive, Hydrated: true}
	user := &service.User{ID: 14, Concurrency: 1}
	key := &service.APIKey{ID: 70, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
	sub := &service.UserSubscription{ID: 15, UserID: user.ID, GroupID: group.ID, Status: service.SubscriptionStatusActive, ExpiresAt: end}
	subRepo := &hostingForwardSubscriptionRepo{sub: sub}
	billingCache := service.NewBillingCacheService(nil, nil, subRepo, nil, nil, nil, cfg, nil)
	defer billingCache.Stop()
	billing := repository.NewUsageBillingRepository(nil, db)
	logs := repository.NewUsageLogRepository(nil, db)

	exec(`ALTER TABLE public.groups ADD COLUMN IF NOT EXISTS subscription_type text, ADD COLUMN IF NOT EXISTS status text, ADD COLUMN IF NOT EXISTS deleted_at timestamptz;
		ALTER TABLE public.user_subscriptions ADD COLUMN IF NOT EXISTS starts_at timestamptz, ADD COLUMN IF NOT EXISTS expires_at timestamptz, ADD COLUMN IF NOT EXISTS status text, ADD COLUMN IF NOT EXISTS deleted_at timestamptz;
		ALTER TABLE hosting.card ADD COLUMN IF NOT EXISTS record_subscription_id bigint, ADD COLUMN IF NOT EXISTS record_group_id bigint;
		UPDATE public.groups SET subscription_type='hosting',status='active' WHERE id=3;
		UPDATE public.user_subscriptions SET starts_at=now()-interval '1 day',expires_at=now()+interval '1 day',status='active' WHERE id=15`)
	var successorID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO hosting.card(user_id,ordinal,plan_code,effective_at,expires_at,evidence_ref)
		VALUES(14,2,'fixture',$1,$1::timestamptz+interval '31 days','fixture:successor') RETURNING card_id`, start).Scan(&successorID))
	exec(`UPDATE hosting.card SET record_subscription_id=15,record_group_id=3 WHERE user_id=14`)
	setCurrent := func(id int64) {
		exec(`UPDATE hosting.card SET is_current=false WHERE user_id=14 AND is_current`)
		exec(`UPDATE hosting.card SET is_current=true WHERE card_id=$1`, id)
	}
	var expiry time.Time
	var normalBody string
	var normalCost, oldTotal, hostingTotal float64
	for _, tc := range []struct {
		name                   string
		dr, cross, first, fail bool
	}{
		{name: "normal"},
		{name: "mixed-failover", dr: true},
		{name: "first-open", first: true},
		{name: "cross-expiry", dr: true, cross: true},
		{name: "checkpoint-gap", fail: true},
	} {
		if !t.Run(tc.name, func(t *testing.T) {

			wantCard := cardID
			if tc.first {
				setCurrent(successorID)
				defer setCurrent(cardID)
				wantCard = successorID
			}
			if tc.cross {
				require.NoError(t, db.QueryRowContext(ctx, `UPDATE hosting.card SET expires_at=clock_timestamp()+interval '2 seconds' WHERE card_id=$1 RETURNING expires_at`, cardID).Scan(&expiry))
				sub.ExpiresAt = expiry // existing admission, independent of hosting recording
				defer func() { sub.ExpiresAt = end }()
			}
			requestID := "hosting-forward-" + tc.name
			primary := hostingForwardStep{99, "primary.fixture.invalid", "/v1/messages", requestID, 200, hostingForwardClaudeResponse}
			upstream := &hostingForwardUpstream{t: t, steps: []hostingForwardStep{primary}}
			if tc.dr {
				upstream.steps = []hostingForwardStep{
					{99, primary.host, primary.path, requestID + "-primary", 401, `{"type":"error","error":{"type":"authentication_error","message":"synthetic primary rejection"}}`},
					{100, "cloudcode-pa.googleapis.com", "/v1internal:streamGenerateContent", requestID, 200, hostingForwardDRResponse},
				}
			}
			if tc.cross {
				upstream.beforeResponse = func(call int) {
					if call != 1 {
						return
					}
					require.True(t, time.Now().Before(expiry), "first dispatch must precede expiry")
					time.Sleep(time.Until(expiry) + 30*time.Millisecond)
					setCurrent(successorID)
				}
			}
			if tc.fail {
				// A sequence is nontransactional: it proves the final write reached
				// PostgreSQL even though the injected exception rolls back the insert.
				exec(`CREATE SEQUENCE hosting.forward_test_failed_write;
					CREATE FUNCTION hosting.forward_test_fail_write() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN
					  IF EXISTS (SELECT 1 FROM public.usage_logs WHERE id=NEW.usage_log_id AND request_id='hosting-forward-checkpoint-gap') THEN
					    PERFORM nextval('hosting.forward_test_failed_write');
					    RAISE EXCEPTION 'synthetic final hosting write failure';
					  END IF;
					  RETURN NEW;
					END $$;
					CREATE TRIGGER forward_test_fail_write BEFORE INSERT ON hosting.usage_attribution
					FOR EACH ROW EXECUTE FUNCTION hosting.forward_test_fail_write()`)
			}
			schedulerCache := &hostingForwardSchedulerCache{accounts: []service.Account{
				{ID: 99, Name: "fixture-primary", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: 1, Concurrency: 1,
					Credentials: map[string]any{"api_key": "fixture-primary-key", "base_url": "https://primary.fixture.invalid"}},
				{ID: 100, Name: "fixture-dr", Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
					Status: service.StatusActive, Schedulable: true, Priority: 2, Concurrency: 1,
					Credentials: map[string]any{"access_token": "fixture-dr-token", "project_id": "fixture-dr-project", "expires_at": end.Format(time.RFC3339)},
					Extra:       map[string]any{"mixed_scheduling": true}},
			}}
			accounts := &hostingForwardAccountRepo{cache: schedulerCache}
			groups := &fakeGroupRepo{group: group}
			concurrency := service.NewConcurrencyService(&fakeConcurrencyCache{})
			snapshot := service.NewSchedulerSnapshotService(schedulerCache, nil, accounts, groups, cfg)
			rateLimit := service.NewRateLimitService(accounts, logs, cfg, nil, nil)
			gateway := service.NewGatewayService(accounts, groups, logs, billing, nil, subRepo, nil, nil, cfg,
				snapshot, concurrency, service.NewBillingService(cfg, nil), rateLimit, billingCache, nil, upstream,
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			antigravity := service.NewAntigravityGatewayService(accounts, nil, snapshot,
				service.NewAntigravityTokenProvider(accounts, nil, nil), rateLimit, upstream, service.NewSettingService(&hostingForwardSettingsRepo{}, cfg), nil)
			pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 8, TaskTimeout: 10 * time.Second})
			defer pool.Stop()
			h := NewGatewayHandler(gateway, nil, nil, antigravity, nil, concurrency, billingCache, nil, nil, pool, nil, nil, nil, cfg, nil)

			send := func() *httptest.ResponseRecorder {
				proof, err := fulfillment.CaptureAdmission(ctx, db, identity, key.ID)
				require.NoError(t, err, "legacy CaptureAdmission")
				require.NotNil(t, proof, "legacy CaptureAdmission")
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"`+hostingForwardModel+`","max_tokens":64,"messages":[{"role":"user","content":"synthetic hosting prompt"}]}`)).WithContext(fulfillment.WithAdmission(ctx, proof))
				c.Request.Header.Set("Content-Type", "application/json")
				c.Request.Header.Set("User-Agent", "hosting-forward-fixture")
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: user.Concurrency})
				c.Set(string(middleware.ContextKeySubscription), sub)
				h.Messages(c)
				return rec
			}
			rec := send()
			require.Equal(t, http.StatusOK, rec.Code, "calls=%d response=%s", upstream.calls, rec.Body)
			require.Equal(t, len(upstream.steps), upstream.calls)
			require.Contains(t, rec.Body.String(), "fixture answer")
			// FIFO marker on the single real worker, after the handler's callback.
			drained := make(chan struct{})
			pool.Submit(func(context.Context) { close(drained) })
			select {
			case <-drained:
			case <-ctx.Done():
				t.Fatal("usage worker did not drain")
			}

			var usageID, accountID int64
			var actual, inputCost, outputCost float64
			var input, output int
			var model, agent string
			var streamed bool
			var usageAt time.Time
			require.NoError(t, db.QueryRowContext(ctx, `SELECT id,account_id,model,input_tokens,output_tokens,input_cost,output_cost,actual_cost,stream,user_agent,created_at
				FROM public.usage_logs WHERE request_id=$1 AND user_id=14 AND api_key_id=70 AND group_id=3 AND subscription_id=15`, requestID).
				Scan(&usageID, &accountID, &model, &input, &output, &inputCost, &outputCost, &actual, &streamed, &agent, &usageAt),
				"native usage missing for upstream request %q", requestID)
			require.Positive(t, usageID)
			require.Equal(t, upstream.steps[len(upstream.steps)-1].account, accountID)
			require.Equal(t, hostingForwardModel, model)
			require.Equal(t, 100, input)
			require.Equal(t, 50, output)
			require.Positive(t, inputCost)
			require.Positive(t, outputCost)
			require.Positive(t, actual)
			require.False(t, streamed)
			require.Equal(t, "hosting-forward-fixture", agent)

			var receiptCost float64
			var receiptAt time.Time
			var admission, fingerprint string
			var costMatches bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT r.actual_cost,r.usage_at,r.evidence->>'admission_status',d.request_fingerprint,
				r.actual_cost=(SELECT actual_cost FROM public.usage_logs WHERE id=$2)
				FROM fulfillment_v1.receipts r JOIN public.usage_billing_dedup d ON d.request_id=r.request_id AND d.api_key_id=70
				WHERE r.request_id=$1 AND r.usage_log_id=$2 AND r.user_id=14 AND r.subscription_id=15 AND r.group_id=3`, requestID, usageID).
				Scan(&receiptCost, &receiptAt, &admission, &fingerprint, &costMatches), "legacy verified receipt for %s", requestID)
			require.True(t, costMatches)
			require.True(t, usageAt.Equal(receiptAt))
			require.Equal(t, "verified", admission)
			require.NotEmpty(t, fingerprint)
			oldTotal += receiptCost
			var daily, weekly, monthly float64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT daily_usage_usd,weekly_usage_usd,monthly_usage_usd FROM public.user_subscriptions WHERE id=15`).Scan(&daily, &weekly, &monthly))
			for _, got := range []float64{daily, weekly, monthly} {
				require.InDelta(t, oldTotal, got, 1e-12)
			}

			if tc.name == "normal" {
				snapshot := func() string {
					var state string
					require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_build_object(
					 'usage',(SELECT jsonb_agg(to_jsonb(u) ORDER BY id) FROM public.usage_logs u),
					 'dedup',(SELECT jsonb_agg(to_jsonb(d) ORDER BY id) FROM public.usage_billing_dedup d),
					 'subscription',(SELECT to_jsonb(s) FROM public.user_subscriptions s WHERE id=15),
					 'receipt',(SELECT jsonb_agg(to_jsonb(r) ORDER BY usage_log_id) FROM fulfillment_v1.receipts r),
					 'attr',(SELECT jsonb_agg(to_jsonb(a) ORDER BY usage_log_id) FROM hosting.usage_attribution a),
					 'window',(SELECT jsonb_agg(to_jsonb(w) ORDER BY window_id) FROM hosting.card_window w))::text`).Scan(&state))
					return state
				}
				before := snapshot()
				upstream.steps = append(upstream.steps, primary)
				replay := send()
				require.Equal(t, http.StatusOK, replay.Code, replay.Body.String())
				require.Equal(t, 2, upstream.calls, "replay must reach the same real forwarding path")
				replayed := make(chan struct{})
				pool.Submit(func(context.Context) { close(replayed) })
				select {
				case <-replayed:
				case <-ctx.Done():
					t.Fatal("replayed usage worker did not drain")
				}
				require.Equal(t, before, snapshot(), "same native request must not bill or attribute twice")
				t.Logf("native replay id=%d: exact financial and hosting snapshots unchanged", usageID)
			}
			if tc.cross {
				require.False(t, usageAt.Before(expiry), "native settlement must be on/after expiry")
				before := upstream.calls
				denied := send()
				require.Equal(t, http.StatusForbidden, denied.Code, "expired subscription: %s", denied.Body)
				require.Equal(t, before, upstream.calls, "expired new request must make zero calls")
				var pointer int64
				require.NoError(t, db.QueryRowContext(ctx, `SELECT card_id FROM hosting.card WHERE user_id=14 AND is_current`).Scan(&pointer))
				require.Equal(t, successorID, pointer)
				t.Logf("expiry=%s native_at=%s successor=%d denied=%d extra_calls=0", expiry, usageAt, pointer, denied.Code)
			}
			var actualCard int64
			var status, evidence string
			err = db.QueryRowContext(ctx, `SELECT COALESCE(card_id,0),status,evidence_ref FROM hosting.usage_attribution WHERE usage_log_id=$1`, usageID).Scan(&actualCard, &status, &evidence)
			if tc.fail {
				require.ErrorIs(t, err, sql.ErrNoRows)
				require.Equal(t, normalBody, rec.Body.String())
				require.Equal(t, normalCost, actual)
				beforeState := func() string {
					var snapshot string
					require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_build_object(
					 'usage',(SELECT to_jsonb(u) FROM public.usage_logs u WHERE id=$1),
					 'dedup',(SELECT to_jsonb(d) FROM public.usage_billing_dedup d WHERE request_id=$2 AND api_key_id=70),
					 'old_receipt',(SELECT to_jsonb(r) FROM fulfillment_v1.receipts r WHERE usage_log_id=$1),
					 'sub',(SELECT to_jsonb(s) FROM public.user_subscriptions s WHERE id=15),
					 'attr',(SELECT to_jsonb(a) FROM hosting.usage_attribution a WHERE usage_log_id=$1))::text`, usageID, requestID).Scan(&snapshot))
					return snapshot
				}
				before := beforeState()
				items, err := hosting.InspectRecordRecovery(ctx, db, hosting.RequestWindowScope{UserID: 14, SubscriptionID: 15, GroupID: 3}, []int64{usageID})
				require.NoError(t, err)
				require.Equal(t, []hosting.RecordRecoveryItem{{UsageLogID: usageID, Status: hosting.RecordRecoveryMissingIntent}}, items)
				require.Equal(t, before, beforeState(), "exact-ID readback changes no ledger or attribution")
				t.Logf("exact missing_intent native_usage_id=%d", usageID)
			} else {
				require.NoError(t, err, "hosting attribution for native usage ID %d", usageID)
				require.Equal(t, "assigned", status, "native ID %d evidence=%s", usageID, evidence)
				require.Equal(t, wantCard, actualCard)
				if tc.cross {
					scope := hosting.RequestWindowScope{UserID: 14, SubscriptionID: 15, GroupID: 3}
					resolved, businessAt, err := hosting.NewRuntime(db).ResolveUsageCard(ctx, usageID)
					require.NoError(t, err)
					require.Equal(t, cardID, resolved.CardID)
					require.True(t, businessAt.Before(expiry), "stored hosting business time must predate expiry")
					items, err := hosting.InspectRecordRecovery(ctx, db, scope, []int64{usageID})
					require.NoError(t, err)
					require.Equal(t, hosting.RecordRecoveryAssigned, items[0].Status)
					t.Logf("native_id=%d frozen_business_at=%s original_card=%d", usageID, businessAt, resolved.CardID)
				}
				if !tc.first {
					hostingTotal += actual
				}
			}
			if tc.fail {
				var injected bool
				require.NoError(t, db.QueryRowContext(ctx, `SELECT is_called FROM hosting.forward_test_failed_write`).Scan(&injected))
				require.True(t, injected, "the final hosting INSERT never reached the failure trigger")
			}
			for _, window := range []struct {
				kind     string
				duration time.Duration
				capacity int
			}{
				{kind: "5h", duration: 5 * time.Hour, capacity: 30},
				{kind: "7d", duration: 7 * 24 * time.Hour, capacity: 200},
			} {
				kind := window.kind
				if tc.first {
					var firstWindows int
					require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM hosting.card_window WHERE card_id=$1 AND window_kind=$2 AND starts_at=$3 AND ends_at=$4 AND capacity_usd=$5 AND coverage_status='verified'`, wantCard, kind, start, start.Add(window.duration), window.capacity).Scan(&firstWindows))
					require.Equal(t, 1, firstWindows, "first verified %s window", kind)
					continue
				}
				var predecessors, successors, windows int
				require.NoError(t, db.QueryRowContext(ctx, `SELECT
					count(*) FILTER (WHERE starts_at=$3 AND ends_at=$4 AND capacity_usd=100
					  AND coverage_status='verified' AND evidence_ref='fixture:predecessor'),
					count(*) FILTER (WHERE starts_at=$4 AND ends_at=$5 AND capacity_usd=$6
					  AND coverage_status='verified'),
					count(*)
					FROM hosting.card_window WHERE card_id=$1 AND window_kind=$2`,
					cardID, kind, start.Add(-window.duration), start, start.Add(window.duration), window.capacity).
					Scan(&predecessors, &successors, &windows))
				require.Equal(t, 1, predecessors, "preserved %s predecessor", kind)
				require.Equal(t, 1, successors, "renewed %s successor", kind)
				require.Equal(t, 2, windows, "total %s windows", kind)

				usedEnd := start.Add(window.duration)
				if !expiry.IsZero() && expiry.Before(usedEnd) {
					usedEnd = expiry
				}
				windowRuntime := hosting.NewRuntime(db)
				used, err := windowRuntime.WindowUsed(ctx, cardID, start, usedEnd, "actual_cost")
				require.NoError(t, err)
				require.InDelta(t, hostingTotal, used, 1e-10, "continued %s window", kind)
				if tc.cross {
					decision, err := windowRuntime.PreviewRequestWindows(ctx, hosting.RequestWindowScope{UserID: 14, SubscriptionID: 15, GroupID: 3}, cardID, expiry.Add(-time.Millisecond))
					require.NoError(t, err)
					windowState := decision.FiveHour
					if kind == "7d" {
						windowState = decision.SevenDay
					}
					require.NotNil(t, windowState)
					require.InDelta(t, hostingTotal, windowState.UsedUSD, 1e-10, "scoped %s charge stays in original term", kind)
				}
			}
			if tc.name == "normal" {
				normalBody, normalCost = rec.Body.String(), actual
			}
			t.Logf("case=%s native_usage_id=%d account_id=%d cost=%g upstream_calls=%d new_status=%q two_window_total=%g original_counter=%g",
				tc.name, usageID, accountID, actual, upstream.calls, status, hostingTotal, daily)
		}) {
			return // Preserve the first failing stage and don't compare against a failed baseline.
		}
	}

	// Count the isolated tables without filtering by request ID to catch extra writes.
	var usageCount, receiptCount, dedupCount, assignedCount int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.usage_logs),
		(SELECT count(*) FROM fulfillment_v1.receipts),
		(SELECT count(*) FROM public.usage_billing_dedup),
		(SELECT count(*) FROM hosting.usage_attribution WHERE status='assigned')`).
		Scan(&usageCount, &receiptCount, &dedupCount, &assignedCount))
	require.Equal(t, 5, usageCount, "native usage rows")
	require.Equal(t, 5, receiptCount, "legacy receipts")
	require.Equal(t, 5, dedupCount, "billing dedup rows")
	require.Equal(t, 4, assignedCount, "assigned hosting rows")
}
