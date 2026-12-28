//go:build unit

package handler

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type hostingScopeCacheStub struct {
	service.BillingCache
	mu       sync.Mutex
	entries  map[string]map[string]float64
	reserved []string
	released []string
}

func newHostingScopeCacheStub() *hostingScopeCacheStub {
	return &hostingScopeCacheStub{entries: map[string]map[string]float64{}}
}

func (c *hostingScopeCacheStub) ReserveInflightScope(_ context.Context, scope, requestID string, amount float64, _ time.Duration) (float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.entries[scope]
	if m == nil {
		m = map[string]float64{}
		c.entries[scope] = m
	}
	var prior float64
	for _, v := range m {
		prior += v
	}
	m[requestID] = amount
	c.reserved = append(c.reserved, scope)
	return prior, nil
}

func (c *hostingScopeCacheStub) ReleaseInflightScope(_ context.Context, scope, requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.entries[scope]; m != nil {
		delete(m, requestID)
	}
	c.released = append(c.released, scope)
	return nil
}

func (c *hostingScopeCacheStub) count(scope string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries[scope])
}

type countingHostingSelector struct {
	inner hosting.Runtime
	calls atomic.Int64
	fn    func(ctx context.Context, userID int64, now time.Time) (hosting.RequestAdmission, hosting.Admission, error)
}

func (s *countingHostingSelector) SelectRequestAdmission(ctx context.Context, userID int64, now time.Time) (hosting.RequestAdmission, hosting.Admission, error) {
	s.calls.Add(1)
	if s.fn != nil {
		return s.fn(ctx, userID, now)
	}
	return s.inner.SelectRequestAdmission(ctx, userID, now)
}

type capturingUsageBillingRepo struct {
	mu   sync.Mutex
	cmds []*service.UsageBillingCommand
}

func (r *capturingUsageBillingRepo) Apply(_ context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *cmd
	r.cmds = append(r.cmds, &cp)
	return &service.UsageBillingApplyResult{Applied: true, UsageLogPersisted: true}, nil
}

func (r *capturingUsageBillingRepo) ReserveBatchImageBalance(context.Context, *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error) {
	return &service.BatchImageBalanceHoldResult{}, nil
}

func (r *capturingUsageBillingRepo) CaptureBatchImageBalance(context.Context, *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error) {
	return &service.BatchImageBalanceHoldResult{}, nil
}

func (r *capturingUsageBillingRepo) ReleaseBatchImageBalance(context.Context, *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error) {
	return &service.BatchImageBalanceHoldResult{}, nil
}

func (r *capturingUsageBillingRepo) last() *service.UsageBillingCommand {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cmds) == 0 {
		return nil
	}
	return r.cmds[len(r.cmds)-1]
}

type hostingFailoverUpstream struct {
	mu    sync.Mutex
	calls []string
}

func (u *hostingFailoverUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls = append(u.calls, req.URL.String())
	callNum := len(u.calls)
	u.mu.Unlock()

	if accountID == 1001 || callNum == 1 {
		return &http.Response{
			StatusCode: http.StatusBadGateway,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewBufferString(`{"type":"error","error":{"type":"api_error","message":"upstream down"}}`)),
			Request:    req,
		}, nil
	}
	body := `{"id":"msg_hosting_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":50}}`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "Request-Id": []string{"req_hosting_backup_1"}},
		Body:       io.NopCloser(bytes.NewBufferString(body)),
		Request:    req,
	}, nil
}

func (u *hostingFailoverUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func (u *hostingFailoverUpstream) Close() error { return nil }

func mockSelectRequestAdmissionDB(t *testing.T, userID, cardID int64, used5h, cap5h, used7d, cap7d float64) *sql.DB {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now().UTC()
	eff := now.Add(-time.Hour)
	exp := now.Add(24 * time.Hour)
	plan := "pro"
	win5Start := now.Add(-time.Minute)
	win5End := win5Start.Add(5 * time.Hour)
	win7Start := now.Add(-time.Minute)
	win7End := win7Start.Add(168 * time.Hour)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id FROM public\.users WHERE id=\$1 FOR NO KEY UPDATE`).
		WithArgs(userID).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(userID))
	mock.ExpectQuery(`FROM hosting\.card WHERE user_id=\$1 ORDER BY ordinal FOR SHARE`).
		WithArgs(userID).
		WillReturnRows(sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}).
			AddRow(cardID, userID, 1, plan, eff, exp, "ev-card", true, int64(501)))
	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(userID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(501), "c@example.com"))

	// 5h window
	mock.ExpectQuery(`FROM hosting\.card_window`).
		WithArgs(cardID, "5h", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(1), cardID, "5h", win5Start, win5End, cap5h, "verified", "ev-5h"))
	mock.ExpectQuery(`SELECT COALESCE\(SUM`).
		WithArgs(cardID, userID, win5Start, win5End).
		WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(used5h, true))

	// 7d window
	mock.ExpectQuery(`FROM hosting\.card_window`).
		WithArgs(cardID, "7d", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(2), cardID, "7d", win7Start, win7End, cap7d, "verified", "ev-7d"))
	mock.ExpectQuery(`SELECT COALESCE\(SUM`).
		WithArgs(cardID, userID, win7Start, win7End).
		WillReturnRows(sqlmock.NewRows([]string{"used", "complete"}).AddRow(used7d, true))

	mock.ExpectCommit()
	return db
}

func newHostingMessagesTestEnv(t *testing.T, accounts []*service.Account, selector service.HostingAdmissionSelector, scopeCache *hostingScopeCacheStub, billingRepo *capturingUsageBillingRepo, upstream service.HTTPUpstream) (*GatewayHandler, *service.APIKey) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 3
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60, DefaultMaxTokens: 1024}

	groupID := int64(500)
	group := &service.Group{
		ID:               groupID,
		Hydrated:         true,
		Name:             "Hosting Test",
		Platform:         service.PlatformAnthropic,
		SubscriptionType: service.SubscriptionTypeHosting,
		IsExclusive:      true,
		Status:           service.StatusActive,
		RateMultiplier:   1,
	}
	user := &service.User{ID: 700, Concurrency: 10, Balance: 0}
	apiKey := &service.APIKey{
		ID:      900,
		UserID:  user.ID,
		User:    user,
		GroupID: &groupID,
		Group:   group,
		Status:  service.StatusActive,
	}

	schedulerCache := &groupScopedSchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: accounts}}
	billingSvc := service.NewBillingService(cfg, nil)
	gw := service.NewGatewayService(
		nil,
		&groupMapRepo{fakeGroupRepo: &fakeGroupRepo{}, groups: map[int64]*service.Group{groupID: group}},
		nil,
		billingRepo,
		nil,
		nil,
		nil,
		nil,
		cfg,
		service.NewSchedulerSnapshotService(schedulerCache, nil, nil, nil, cfg),
		nil,
		billingSvc,
		nil,
		nil,
		nil,
		upstream,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		service.NewModelPricingResolver(nil, billingSvc),
		nil,
		nil,
		nil,
	)
	gw.SetHostingRuntime(selector)

	billingCacheSvc := service.NewBillingCacheService(scopeCache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)

	h := &GatewayHandler{
		gatewayService:      gw,
		billingCacheService: billingCacheSvc,
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		maxAccountSwitches:  3,
		cfg:                 cfg,
	}
	return h, apiKey
}

func TestGatewayHandler_HostingMessages_FreezesCardAcrossPrimaryToBackupFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		userID  int64 = 700
		groupID int64 = 500
		cardID  int64 = 55
	)

	db := mockSelectRequestAdmissionDB(t, userID, cardID, 0, 10, 0, 100)
	selector := &countingHostingSelector{inner: *hosting.NewRuntime(db)}
	scopeCache := newHostingScopeCacheStub()
	billingRepo := &capturingUsageBillingRepo{}
	upstream := &hostingFailoverUpstream{}

	accounts := []*service.Account{
		{
			ID: 1001, Name: "primary-claude", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 1,
			Credentials:   map[string]any{"api_key": "sk-primary"},
			AccountGroups: []service.AccountGroup{{AccountID: 1001, GroupID: groupID, Priority: 1}},
		},
		{
			ID: 1002, Name: "backup-claude", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 2,
			Credentials:   map[string]any{"api_key": "sk-backup", "model_mapping": map[string]any{"claude-sonnet-4-5": "claude-opus-4-1"}},
			AccountGroups: []service.AccountGroup{{AccountID: 1002, GroupID: groupID, Priority: 2}},
		},
	}

	h, apiKey := newHostingMessagesTestEnv(t, accounts, selector, scopeCache, billingRepo, upstream)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"model":"claude-sonnet-4-5","max_tokens":256,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

	h.Messages(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int64(1), selector.calls.Load(), "SelectRequestAdmission must be called exactly once across failover")

	cmd := billingRepo.last()
	require.NotNil(t, cmd, "billing command must be recorded on backup success")
	require.Equal(t, service.BillingTypeHosting, cmd.BillingType)
	require.Nil(t, cmd.SubscriptionID)
	require.Zero(t, cmd.BalanceCost)
	require.Zero(t, cmd.SubscriptionCost)
	require.Nil(t, cmd.HostingScope.SubscriptionID)
	require.Equal(t, userID, cmd.HostingScope.UserID)
	require.Equal(t, groupID, cmd.HostingScope.GroupID)
	require.Equal(t, cardID, cmd.HostingAdmission.CardID())
	require.NotNil(t, cmd.UsageLog)
	require.Equal(t, service.BillingTypeHosting, cmd.UsageLog.BillingType)
	require.Nil(t, cmd.UsageLog.SubscriptionID)
	require.Equal(t, "claude-sonnet-4-5", cmd.UsageLog.RequestedModel)
	require.Greater(t, cmd.UsageLog.ActualCost, 0.0)
	require.Equal(t, 0, scopeCache.count("hosting:card:55"), "card inflight reservation must be released after settlement")
}

func TestGatewayHandler_HostingMessages_Rejects429WithoutInternalTopologyLeak(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		userID int64 = 700
		cardID int64 = 55
	)

	t.Run("persisted 5h exhausted", func(t *testing.T) {
		db := mockSelectRequestAdmissionDB(t, userID, cardID, 10, 10, 0, 100)
		selector := &countingHostingSelector{inner: *hosting.NewRuntime(db)}
		scopeCache := newHostingScopeCacheStub()
		h, apiKey := newHostingMessagesTestEnv(t, nil, selector, scopeCache, &capturingUsageBillingRepo{}, nil)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-5","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

		h.Messages(c)

		require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
		body := rec.Body.String()
		require.Contains(t, body, "rate_limit_error")
		for _, leaked := range []string{"hosting", "card_id", "GPT", "Antigravity", "failover"} {
			require.NotContains(t, body, leaked)
		}
	})

	t.Run("inflight 5h exhausted", func(t *testing.T) {
		db := mockSelectRequestAdmissionDB(t, userID, cardID, 9.9999, 10, 0, 100)
		selector := &countingHostingSelector{inner: *hosting.NewRuntime(db)}
		scopeCache := newHostingScopeCacheStub()
		// Pre-fill inflight for card 55 so remaining5h (0.0001) - prior (0.001) <= 0.
		_, err := scopeCache.ReserveInflightScope(context.Background(), "hosting:card:55", "existing", 0.001, time.Minute)
		require.NoError(t, err)

		h, apiKey := newHostingMessagesTestEnv(t, nil, selector, scopeCache, &capturingUsageBillingRepo{}, nil)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-5","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

		h.Messages(c)

		require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
		body := rec.Body.String()
		require.Contains(t, body, "rate_limit_error")
		for _, leaked := range []string{"hosting", "card_id", "GPT", "Antigravity", "failover"} {
			require.NotContains(t, body, leaked)
		}
		require.Equal(t, 1, scopeCache.count("hosting:card:55"), "existing inflight must remain while rejected request releases its own")
	})
}

func TestGatewayHandler_HostingMessages_PreDispatchFailureReleasesInflight(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		userID int64 = 700
		cardID int64 = 55
	)

	db := mockSelectRequestAdmissionDB(t, userID, cardID, 0, 10, 0, 100)
	selector := &countingHostingSelector{inner: *hosting.NewRuntime(db)}
	scopeCache := newHostingScopeCacheStub()
	// No accounts configured -> SelectAccountWithLoadAwareness fails before dispatch.
	h, apiKey := newHostingMessagesTestEnv(t, nil, selector, scopeCache, &capturingUsageBillingRepo{}, nil)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-5","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

	h.Messages(c)

	require.NotEqual(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(1), selector.calls.Load())
	require.NotEmpty(t, scopeCache.reserved, "card inflight must have been reserved before account selection")
	require.Equal(t, 0, scopeCache.count("hosting:card:55"), "card inflight must be released on pre-dispatch failure")
}

func TestGatewayHandler_HostingMessages_MissingExpiredPendingNoLeak(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name     string
		decision hosting.Admission
		err      error
		wantCode int
		wantType string
	}{
		{
			name:     "no card",
			decision: hosting.Admission{Blocked: []hosting.BlockReason{hosting.BlockCardNotFound}},
			wantCode: http.StatusForbidden,
			wantType: "permission_error",
		},
		{
			name:     "expired card",
			decision: hosting.Admission{Expired: true, Blocked: []hosting.BlockReason{hosting.BlockExpired}},
			wantCode: http.StatusForbidden,
			wantType: "permission_error",
		},
		{
			name:     "pending window",
			decision: hosting.Admission{PendingReasons: []string{"5h:window_missing"}},
			wantCode: http.StatusServiceUnavailable,
			wantType: "api_error",
		},
		{
			name:     "runtime error",
			err:      sql.ErrConnDone,
			wantCode: http.StatusServiceUnavailable,
			wantType: "api_error",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			selector := &countingHostingSelector{
				fn: func(context.Context, int64, time.Time) (hosting.RequestAdmission, hosting.Admission, error) {
					return hosting.RequestAdmission{}, tc.decision, tc.err
				},
			}
			h, apiKey := newHostingMessagesTestEnv(t, nil, selector, newHostingScopeCacheStub(), &capturingUsageBillingRepo{}, nil)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

			h.Messages(c)

			require.Equal(t, tc.wantCode, rec.Code, rec.Body.String())
			body := rec.Body.String()
			require.Contains(t, body, tc.wantType)
			for _, leaked := range []string{"hosting", "card_id", "GPT", "Antigravity", "failover", "window_missing", "sql"} {
				require.NotContains(t, body, leaked)
			}
		})
	}
}

func TestGatewayHandler_HostingMessages_RetryAfterMatchesExhaustedWindow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		userID int64 = 700
		cardID int64 = 55
	)

	t.Run("settled 5h-only uses 5h EndsAt", func(t *testing.T) {
		now := time.Now().UTC()
		end5h := now.Add(2 * time.Hour)
		end7d := now.Add(100 * time.Hour)
		decision := hosting.Admission{
			CardID:   cardID,
			Blocked:  []hosting.BlockReason{hosting.BlockFiveExhausted},
			FiveHour: &hosting.WindowState{Kind: hosting.Window5h, EndsAt: end5h, RemainingUSD: 0},
			SevenDay: &hosting.WindowState{Kind: hosting.Window7d, EndsAt: end7d, RemainingUSD: 50},
		}
		_, _, _, retryAfter := hostingAdmissionErrorDetails(decision, nil, now)
		require.Equal(t, int(2*time.Hour/time.Second), retryAfter)
	})

	t.Run("settled 7d-only uses 7d EndsAt", func(t *testing.T) {
		now := time.Now().UTC()
		end5h := now.Add(2 * time.Hour)
		end7d := now.Add(100 * time.Hour)
		decision := hosting.Admission{
			CardID:   cardID,
			Blocked:  []hosting.BlockReason{hosting.BlockSevenExhausted},
			FiveHour: &hosting.WindowState{Kind: hosting.Window5h, EndsAt: end5h, RemainingUSD: 8},
			SevenDay: &hosting.WindowState{Kind: hosting.Window7d, EndsAt: end7d, RemainingUSD: 0},
		}
		status, errType, _, retryAfter := hostingAdmissionErrorDetails(decision, nil, now)
		require.Equal(t, http.StatusTooManyRequests, status)
		require.Equal(t, "rate_limit_error", errType)
		require.Equal(t, int(100*time.Hour/time.Second), retryAfter)

		// Also verify end-to-end handler header via mockSelectRequestAdmissionDB (7d exhausted, 5h open).
		db := mockSelectRequestAdmissionDB(t, userID, cardID, 0, 10, 100, 100)
		selector := &countingHostingSelector{inner: *hosting.NewRuntime(db)}
		h, apiKey := newHostingMessagesTestEnv(t, nil, selector, newHostingScopeCacheStub(), &capturingUsageBillingRepo{}, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

		h.Messages(c)

		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		hdr, err := strconv.Atoi(rec.Header().Get("Retry-After"))
		require.NoError(t, err)
		require.Greater(t, hdr, int(160*time.Hour/time.Second), "7d-only exhaustion must return 7d Retry-After, not 5h")
	})

	t.Run("settled both exhausted uses latest EndsAt", func(t *testing.T) {
		now := time.Now().UTC()
		end5h := now.Add(2 * time.Hour)
		end7d := now.Add(100 * time.Hour)
		decision := hosting.Admission{
			CardID:   cardID,
			Blocked:  []hosting.BlockReason{hosting.BlockFiveExhausted, hosting.BlockSevenExhausted},
			FiveHour: &hosting.WindowState{Kind: hosting.Window5h, EndsAt: end5h, RemainingUSD: 0},
			SevenDay: &hosting.WindowState{Kind: hosting.Window7d, EndsAt: end7d, RemainingUSD: 0},
		}
		_, _, _, retryAfter := hostingAdmissionErrorDetails(decision, nil, now)
		require.Equal(t, int(100*time.Hour/time.Second), retryAfter)
	})

	t.Run("inflight 7d-only exhausted uses 7d EndsAt", func(t *testing.T) {
		db := mockSelectRequestAdmissionDB(t, userID, cardID, 0, 10, 99.9999, 100)
		selector := &countingHostingSelector{inner: *hosting.NewRuntime(db)}
		scopeCache := newHostingScopeCacheStub()
		_, err := scopeCache.ReserveInflightScope(context.Background(), "hosting:card:55", "existing", 0.001, time.Minute)
		require.NoError(t, err)

		h, apiKey := newHostingMessagesTestEnv(t, nil, selector, scopeCache, &capturingUsageBillingRepo{}, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

		h.Messages(c)

		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		hdr, err := strconv.Atoi(rec.Header().Get("Retry-After"))
		require.NoError(t, err)
		require.Greater(t, hdr, int(160*time.Hour/time.Second), "inflight 7d-only exhaustion must return 7d Retry-After, not 5h")
		require.Equal(t, 1, scopeCache.count("hosting:card:55"))
	})

	t.Run("inflight both exhausted uses latest EndsAt", func(t *testing.T) {
		db := mockSelectRequestAdmissionDB(t, userID, cardID, 9.9999, 10, 99.9999, 100)
		selector := &countingHostingSelector{inner: *hosting.NewRuntime(db)}
		scopeCache := newHostingScopeCacheStub()
		_, err := scopeCache.ReserveInflightScope(context.Background(), "hosting:card:55", "existing", 0.001, time.Minute)
		require.NoError(t, err)

		h, apiKey := newHostingMessagesTestEnv(t, nil, selector, scopeCache, &capturingUsageBillingRepo{}, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

		h.Messages(c)

		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		hdr, err := strconv.Atoi(rec.Header().Get("Retry-After"))
		require.NoError(t, err)
		require.Greater(t, hdr, int(160*time.Hour/time.Second), "inflight both-exhausted must return latest (7d) Retry-After")
		require.Equal(t, 1, scopeCache.count("hosting:card:55"))
	})
}

func TestGatewayHandler_HostingMessages_BlocksPromptTooLongFallbackFromHostingSource(t *testing.T) {
	fallbackID := int64(999)
	hostingKey := &service.APIKey{Group: &service.Group{ID: 500, SubscriptionType: service.SubscriptionTypeHosting, FallbackGroupIDOnInvalidRequest: &fallbackID}}
	standardKey := &service.APIKey{Group: &service.Group{ID: 501, SubscriptionType: service.SubscriptionTypeStandard, FallbackGroupIDOnInvalidRequest: &fallbackID}}

	require.False(t, allowPromptTooLongFallback(hostingKey, hostingKey, false, &fallbackID))
	require.False(t, allowPromptTooLongFallback(hostingKey, standardKey, false, &fallbackID))
	require.False(t, allowPromptTooLongFallback(standardKey, hostingKey, false, &fallbackID))
	require.False(t, allowPromptTooLongFallback(standardKey, standardKey, true, &fallbackID))
	require.False(t, allowPromptTooLongFallback(standardKey, standardKey, false, nil))
	require.True(t, allowPromptTooLongFallback(standardKey, standardKey, false, &fallbackID))
}

func TestGatewayHandler_HostingMessages_SVGRunsAdmissionBeforeSVGSupply(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		userID int64 = 700
		cardID int64 = 55
	)
	svgBody := `{"model":"claude-sonnet-4-5","max_tokens":128,"messages":[{"role":"user","content":"Generate an SVG icon of a star."}]}`

	t.Run("exhausted 5h rejects 429 before svg supply", func(t *testing.T) {
		db := mockSelectRequestAdmissionDB(t, userID, cardID, 10, 10, 0, 100)
		selector := &countingHostingSelector{inner: *hosting.NewRuntime(db)}
		scopeCache := newHostingScopeCacheStub()
		h, apiKey := newHostingMessagesTestEnv(t, nil, selector, scopeCache, &capturingUsageBillingRepo{}, nil)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(svgBody))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

		h.CanonicalMessages(c, nil, nil)

		require.Equal(t, int64(1), selector.calls.Load(), "hosting admission must run before svgSupply")
		require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
		body := rec.Body.String()
		require.Contains(t, body, "rate_limit_error")
		for _, leaked := range []string{"hosting", "card_id", "GPT", "Antigravity", "failover", "Claude supply"} {
			require.NotContains(t, body, leaked)
		}
	})

	t.Run("missing card rejects before svg supply", func(t *testing.T) {
		selector := &countingHostingSelector{
			fn: func(context.Context, int64, time.Time) (hosting.RequestAdmission, hosting.Admission, error) {
				return hosting.RequestAdmission{}, hosting.Admission{Blocked: []hosting.BlockReason{hosting.BlockCardNotFound}}, nil
			},
		}
		scopeCache := newHostingScopeCacheStub()
		h, apiKey := newHostingMessagesTestEnv(t, nil, selector, scopeCache, &capturingUsageBillingRepo{}, nil)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(svgBody))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

		h.CanonicalMessages(c, nil, nil)

		require.Equal(t, int64(1), selector.calls.Load(), "hosting admission must run before svgSupply")
		require.NotContains(t, rec.Body.String(), "Claude supply")
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	})
}

type svgHostingAccountRepo struct {
	service.AccountRepository
	account *service.Account
}

func (r *svgHostingAccountRepo) ListByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	if r.account == nil || r.account.Platform != platform {
		return nil, nil
	}
	return []service.Account{*r.account}, nil
}

func (r *svgHostingAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	if r.account == nil || r.account.ID != id {
		return nil, service.ErrAccountNotFound
	}
	return r.account, nil
}

type svgHostingAPIKeyRepo struct {
	service.APIKeyRepository
	key *service.APIKey
}

func (r *svgHostingAPIKeyRepo) GetByKeyForAuth(context.Context, string) (*service.APIKey, error) {
	return r.key, nil
}

func (r *svgHostingAPIKeyRepo) GetByIDForAuth(context.Context, int64) (*service.APIKey, error) {
	return r.key, nil
}

type svgHostingSettingRepo struct {
	service.SettingRepository
	raw string
}

func (r *svgHostingSettingRepo) GetValue(context.Context, string) (string, error) {
	if r.raw == "" {
		return "", service.ErrSettingNotFound
	}
	return r.raw, nil
}

func (r *svgHostingSettingRepo) CreateClaudeSupply(_ context.Context, _ *service.Account, _, next string) (bool, error) {
	if r.raw != "" {
		return false, nil
	}
	r.raw = next
	return true, nil
}

func (r *svgHostingSettingRepo) CompareAndSetClaudeSupply(_ context.Context, _ *service.Account, _, want, next string) (bool, error) {
	if r.raw != want {
		return false, nil
	}
	r.raw = next
	return true, nil
}

type svgHostingUpstream struct {
	calls atomic.Int64
}

func (u *svgHostingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls.Add(1)
	body := `{"id":"msg_svg_hosting_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"<svg></svg>"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":120,"output_tokens":60}}`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"req_svg_hosting_1"}},
		Body:       io.NopCloser(bytes.NewBufferString(body)),
		Request:    req,
	}, nil
}

func (u *svgHostingUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func (u *svgHostingUpstream) Close() error { return nil }

func TestGatewayHandler_HostingMessages_SVGSettlesToFrozenCard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		userID  int64 = 700
		groupID int64 = 500
		cardID  int64 = 55
	)
	now := time.Now().UTC().Truncate(time.Second)
	cfg := &config.Config{}
	cfg.JWT.Secret = "svg-hosting-e2e-secret"
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 3
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60, DefaultMaxTokens: 1024}

	group := &service.Group{
		ID:               groupID,
		Hydrated:         true,
		Name:             "Hosting SVG Test",
		Platform:         service.PlatformAnthropic,
		SubscriptionType: service.SubscriptionTypeHosting,
		IsExclusive:      true,
		Status:           service.StatusActive,
		RateMultiplier:   1,
	}
	user := &service.User{ID: userID, Status: service.StatusActive, Concurrency: 10, Balance: 0, AllowedGroups: []int64{groupID}}
	gid := groupID
	apiKey := &service.APIKey{
		ID:      900,
		Key:     "sk-hosting-svg-e2e",
		UserID:  userID,
		User:    user,
		GroupID: &gid,
		Group:   group,
		Status:  service.StatusAPIKeyActive,
	}
	account := &service.Account{
		ID:          88,
		Name:        "svg-upstream",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		CreatedAt:   now.Add(-time.Hour),
		UpdatedAt:   now.Add(-time.Minute),
		Credentials: map[string]any{"api_key": "sk-up-synthetic", "base_url": "https://api.anthropic.com"},
	}

	settingSvc := service.NewSettingService(&svgHostingSettingRepo{}, cfg)
	st, err := settingSvc.ClaudeSupplyStatus(context.Background(), account)
	require.NoError(t, err)
	require.NoError(t, settingSvc.SetClaudeSupplyEnabled(context.Background(), account, 0, true, st.ReviewVersion, 1))

	db := mockSelectRequestAdmissionDB(t, userID, cardID, 0, 10, 0, 100)
	selector := &countingHostingSelector{inner: *hosting.NewRuntime(db)}
	scopeCache := newHostingScopeCacheStub()
	billingRepo := &capturingUsageBillingRepo{}
	billingSvc := service.NewBillingService(cfg, nil)
	concurrencySvc := service.NewConcurrencyService(&fakeConcurrencyCache{})
	upstream := &svgHostingUpstream{}

	gw := service.NewGatewayService(
		&svgHostingAccountRepo{account: account},
		&groupMapRepo{fakeGroupRepo: &fakeGroupRepo{}, groups: map[int64]*service.Group{groupID: group}},
		nil,
		billingRepo,
		nil,
		nil,
		nil,
		nil,
		cfg,
		nil,
		concurrencySvc,
		billingSvc,
		nil,
		nil,
		nil,
		upstream,
		nil,
		nil,
		nil,
		nil,
		nil,
		settingSvc,
		nil,
		nil,
		service.NewModelPricingResolver(nil, billingSvc),
		nil,
		nil,
		nil,
	)
	gw.SetHostingRuntime(selector)

	apiKeySvc := service.NewAPIKeyService(&svgHostingAPIKeyRepo{key: apiKey}, nil, nil, nil, nil, nil, cfg)
	billingCacheSvc := service.NewBillingCacheService(scopeCache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)

	h := &GatewayHandler{
		gatewayService:      gw,
		apiKeyService:       apiKeySvc,
		billingCacheService: billingCacheSvc,
		concurrencyHelper:   NewConcurrencyHelper(concurrencySvc, SSEPingFormatClaude, 0),
		maxAccountSwitches:  3,
		cfg:                 cfg,
	}

	svgBody := `{"model":"claude-sonnet-4-5","max_tokens":128,"messages":[{"role":"user","content":"Generate an SVG icon of a star."}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(svgBody))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 10})

	h.CanonicalMessages(c, nil, nil)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "msg_svg_hosting_1")
	require.Equal(t, int64(1), selector.calls.Load(), "hosting admission must execute once before svgSupply")
	require.Equal(t, int64(1), upstream.calls.Load(), "SVG supply must dispatch to upstream")
	cmd := billingRepo.last()
	require.NotNil(t, cmd, "SVG hosting request must settle atomically")
	require.Equal(t, service.BillingTypeHosting, cmd.BillingType)
	require.Nil(t, cmd.SubscriptionID)
	require.Zero(t, cmd.BalanceCost)
	require.Zero(t, cmd.SubscriptionCost)
	require.Equal(t, cardID, cmd.HostingAdmission.CardID())
	require.Nil(t, cmd.HostingScope.SubscriptionID)
	require.Equal(t, 0, scopeCache.count("hosting:card:55"), "card inflight reservation must release after settlement")
}
