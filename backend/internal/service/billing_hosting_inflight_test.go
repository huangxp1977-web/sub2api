//go:build unit

package service

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/stretchr/testify/require"
)

type stubScopeReservationCache struct {
	BillingCache
	mu       sync.Mutex
	entries  map[string]map[string]float64
	releases []string
}

func newStubScopeReservationCache() *stubScopeReservationCache {
	return &stubScopeReservationCache{entries: map[string]map[string]float64{}}
}

func (s *stubScopeReservationCache) ReserveInflightScope(_ context.Context, scope, requestID string, amount float64, _ time.Duration) (float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.entries[scope]
	if m == nil {
		m = map[string]float64{}
		s.entries[scope] = m
	}
	var prior float64
	for _, v := range m {
		prior += v
	}
	m[requestID] = amount
	return prior, nil
}

func (s *stubScopeReservationCache) ReleaseInflightScope(_ context.Context, scope, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.entries[scope]; m != nil {
		delete(m, requestID)
	}
	s.releases = append(s.releases, scope+":"+requestID)
	return nil
}

func (s *stubScopeReservationCache) total(scope string) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum float64
	for _, v := range s.entries[scope] {
		sum += v
	}
	return sum
}

func (s *stubScopeReservationCache) count(scope string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries[scope])
}

func TestReserveHostingCardInflight_RejectsWhenInflightExhausts5hOr7dWithoutMutatingCard(t *testing.T) {
	cache := newStubScopeReservationCache()
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	svc := NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)

	const cardID int64 = 42
	const scope = "hosting:card:42"
	ctx := context.Background()

	// Request 1 reserves 6 within remaining5h=10, remaining7d=100 -> allowed.
	res1, err := svc.ReserveHostingCardInflight(ctx, cardID, 6, 10, 100)
	require.NoError(t, err)
	require.NotNil(t, res1)
	require.Equal(t, 1, cache.count(scope))
	require.InDelta(t, 6.0, cache.total(scope), 1e-9)

	// Request 2 reserves 5 (6+5 > 10) -> must release request 2 and return ErrHostingQuotaExhausted (5h only).
	res2, err := svc.ReserveHostingCardInflight(ctx, cardID, 5, 10, 100)
	require.ErrorIs(t, err, ErrHostingQuotaExhausted)
	var qErr *HostingQuotaExhaustedError
	require.ErrorAs(t, err, &qErr)
	require.True(t, qErr.Exhausted5h)
	require.False(t, qErr.Exhausted7d)
	require.Nil(t, res2)
	require.Equal(t, 1, cache.count(scope), "rejected reservation must be released immediately")
	require.InDelta(t, 6.0, cache.total(scope), 1e-9, "request 1 reservation must remain intact")
	require.Len(t, cache.releases, 1)

	// Once request 1 finishes, request 3 succeeds again.
	res1.HandlerDone()
	require.Equal(t, 0, cache.count(scope))

	res3, err := svc.ReserveHostingCardInflight(ctx, cardID, 5, 10, 100)
	require.NoError(t, err)
	require.NotNil(t, res3)
	require.Equal(t, 1, cache.count(scope))
	res3.HandlerDone()
	require.Equal(t, 0, cache.count(scope))

	// 7d-only exhaustion also rejects, reports Exhausted7d only, and releases.
	res4, err := svc.ReserveHostingCardInflight(ctx, cardID, 6, 100, 10)
	require.NoError(t, err)
	require.NotNil(t, res4)
	res5, err := svc.ReserveHostingCardInflight(ctx, cardID, 5, 100, 10)
	require.ErrorIs(t, err, ErrHostingQuotaExhausted)
	qErr = nil
	require.ErrorAs(t, err, &qErr)
	require.False(t, qErr.Exhausted5h)
	require.True(t, qErr.Exhausted7d)
	require.Nil(t, res5)
	require.Equal(t, 1, cache.count(scope))
	res4.HandlerDone()
	require.Equal(t, 0, cache.count(scope))

	// Both windows exhausted reports both flags.
	res6, err := svc.ReserveHostingCardInflight(ctx, cardID, 6, 10, 10)
	require.NoError(t, err)
	res7, err := svc.ReserveHostingCardInflight(ctx, cardID, 5, 10, 10)
	require.ErrorIs(t, err, ErrHostingQuotaExhausted)
	qErr = nil
	require.ErrorAs(t, err, &qErr)
	require.True(t, qErr.Exhausted5h)
	require.True(t, qErr.Exhausted7d)
	require.Nil(t, res7)
	require.Equal(t, 1, cache.count(scope))
	res6.HandlerDone()
	require.Equal(t, 0, cache.count(scope))
}

func TestReserveHostingCardInflight_FailOpenWhenScopeCacheUnconfigured(t *testing.T) {
	cfg := &config.Config{}
	svc := NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)

	res, err := svc.ReserveHostingCardInflight(context.Background(), 7, 5, 10, 100)
	require.NoError(t, err)
	require.Nil(t, res)

	res, err = svc.ReserveHostingCardInflight(context.Background(), 7, 5, 0, 100)
	require.ErrorIs(t, err, ErrHostingQuotaExhausted)
	require.Nil(t, res)

	res, err = svc.ReserveHostingCardInflight(context.Background(), 7, 5, 10, 0)
	require.ErrorIs(t, err, ErrHostingQuotaExhausted)
	require.Nil(t, res)
}

func TestCheckBillingEligibility_HostingSkipsBalanceAndPlatformQuota(t *testing.T) {
	cfg := &config.Config{}
	// nil cache & nil userRepo: if hosting fell through to balance check it would fail/panic.
	svc := NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)

	groupID := int64(88)
	user := &User{ID: 12, Balance: 0}
	group := &Group{ID: groupID, Platform: PlatformAnthropic, SubscriptionType: SubscriptionTypeHosting, IsExclusive: true}
	apiKey := &APIKey{ID: 34, UserID: user.ID, User: user, GroupID: &groupID, Group: group}

	err := svc.CheckBillingEligibility(context.Background(), user, apiKey, group, nil, PlatformAnthropic)
	require.NoError(t, err)
}

func TestHostingRequestContext_BindAndPreventOverwrite(t *testing.T) {
	hc := HostingRequestContext{
		KeyID: 10,
	}
	require.False(t, hc.Valid())
	_, ok := HostingRequestContextFromContext(WithHostingRequestContext(context.Background(), hc))
	require.False(t, ok)
}

type hostingBillingCaptureRepo struct {
	mu   sync.Mutex
	cmds []*UsageBillingCommand
}

func (r *hostingBillingCaptureRepo) Apply(_ context.Context, cmd *UsageBillingCommand) (*UsageBillingApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *cmd
	r.cmds = append(r.cmds, &cp)
	return &UsageBillingApplyResult{Applied: true, UsageLogPersisted: true}, nil
}

func (r *hostingBillingCaptureRepo) ReserveBatchImageBalance(context.Context, *BatchImageBalanceHoldCommand) (*BatchImageBalanceHoldResult, error) {
	return &BatchImageBalanceHoldResult{}, nil
}

func (r *hostingBillingCaptureRepo) CaptureBatchImageBalance(context.Context, *BatchImageBalanceHoldCommand) (*BatchImageBalanceHoldResult, error) {
	return &BatchImageBalanceHoldResult{}, nil
}

func (r *hostingBillingCaptureRepo) ReleaseBatchImageBalance(context.Context, *BatchImageBalanceHoldCommand) (*BatchImageBalanceHoldResult, error) {
	return &BatchImageBalanceHoldResult{}, nil
}

type hostingUsageLogFailIfCalledRepo struct {
	UsageLogRepository
	calls int
}

func (r *hostingUsageLogFailIfCalledRepo) Create(context.Context, *UsageLog) (bool, error) {
	r.calls++
	return false, nil
}

func mockSingleHostingAdmission(t *testing.T, userID, cardID int64, now time.Time) hosting.RequestAdmission {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	eff := now.Add(-time.Hour)
	exp := now.Add(24 * time.Hour)
	plan := "pro"
	win5Start := now.Add(-time.Minute)
	win7Start := now.Add(-time.Minute)
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id FROM public\.users`).WithArgs(userID).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(userID))
	mock.ExpectQuery(`FROM hosting\.card`).WithArgs(userID).WillReturnRows(
		sqlmock.NewRows([]string{"card_id", "user_id", "ordinal", "plan_code", "effective_at", "expires_at", "evidence_ref", "is_current", "bound_account_id"}).
			AddRow(cardID, userID, 1, plan, eff, exp, "ev-card", true, int64(501)))
	mock.ExpectQuery(`(?s)SELECT DISTINCT a\.id,.*FROM public\.groups g.*a\.platform\s*=\s*'anthropic'`).
		WithArgs(userID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(int64(501), "c@example.com"))
	mock.ExpectQuery(`FROM hosting\.card_window`).WithArgs(cardID, "5h", sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(1), cardID, "5h", win5Start, win5Start.Add(5*time.Hour), 10.0, "verified", "ev-5h"))
	mock.ExpectQuery(`SELECT COALESCE\(SUM`).WithArgs(cardID, userID, win5Start, win5Start.Add(5*time.Hour)).WillReturnRows(
		sqlmock.NewRows([]string{"used", "complete"}).AddRow(0.0, true))
	mock.ExpectQuery(`FROM hosting\.card_window`).WithArgs(cardID, "7d", sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"window_id", "card_id", "window_kind", "starts_at", "ends_at", "capacity_usd", "coverage_status", "evidence_ref"}).
			AddRow(int64(2), cardID, "7d", win7Start, win7Start.Add(168*time.Hour), 100.0, "verified", "ev-7d"))
	mock.ExpectQuery(`SELECT COALESCE\(SUM`).WithArgs(cardID, userID, win7Start, win7Start.Add(168*time.Hour)).WillReturnRows(
		sqlmock.NewRows([]string{"used", "complete"}).AddRow(0.0, true))
	mock.ExpectCommit()

	rt := hosting.NewRuntime(db)
	adm, decision, err := rt.SelectRequestAdmission(context.Background(), userID, now)
	require.NoError(t, err)
	require.True(t, decision.Allowed)
	require.Equal(t, sql.ErrNoRows, sql.ErrNoRows)
	return adm
}

func TestRecordUsage_HostingPricesByRequestedModelAndFailsClosedWithoutContext(t *testing.T) {
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	billing := NewBillingService(cfg, nil)
	captureRepo := &hostingBillingCaptureRepo{}
	usageRepo := &hostingUsageLogFailIfCalledRepo{}
	gw := &GatewayService{
		cfg:              cfg,
		billingService:   billing,
		resolver:         NewModelPricingResolver(nil, billing),
		usageBillingRepo: captureRepo,
		usageLogRepo:     usageRepo,
		deferredService:  &DeferredService{},
	}

	groupID := int64(50)
	user := &User{ID: 100, Balance: 0}
	group := &Group{ID: groupID, Platform: PlatformAnthropic, SubscriptionType: SubscriptionTypeHosting, IsExclusive: true, RateMultiplier: 1}
	apiKey := &APIKey{ID: 200, UserID: user.ID, User: user, GroupID: &groupID, Group: group}
	account := &Account{ID: 300, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	sub := &UserSubscription{ID: 999, UserID: user.ID, GroupID: groupID}

	input := &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:             "req_h_1",
			Model:                 "claude-sonnet-4-5",
			UpstreamModel:         "claude-opus-4-1",
			UpstreamResponseModel: "claude-opus-4-1",
			Usage:                 ClaudeUsage{InputTokens: 1000, OutputTokens: 500},
		},
		APIKey:       apiKey,
		User:         user,
		Account:      account,
		Subscription: sub, // even if caller erroneously passes a sub, hosting must ignore it
		ChannelUsageFields: ChannelUsageFields{
			OriginalModel:      "claude-sonnet-4-5",
			ChannelMappedModel: "claude-opus-4-1",
			BillingModelSource: BillingModelSourceUpstream,
		},
	}

	// Missing HostingRequestContext must fail closed.
	err := gw.RecordUsage(context.Background(), input)
	require.ErrorIs(t, err, ErrHostingUnavailable)
	require.Empty(t, captureRepo.cmds)
	require.Zero(t, usageRepo.calls)

	// With frozen HostingRequestContext, must bill by requested public model and skip usageLogRepo.
	now := time.Now().UTC()
	adm := mockSingleHostingAdmission(t, user.ID, 77, now)
	ctx := WithHostingRequestContext(context.Background(), HostingRequestContext{
		Scope:     hosting.RequestWindowScope{UserID: user.ID, SubscriptionID: nil, GroupID: groupID},
		Admission: adm,
		KeyID:     apiKey.ID,
	})
	err = gw.RecordUsage(ctx, input)
	require.NoError(t, err)
	require.Len(t, captureRepo.cmds, 1)
	require.Zero(t, usageRepo.calls, "hosting usage_logs row must be inserted atomically in usageBillingRepo tx")

	cmd := captureRepo.cmds[0]
	require.Equal(t, BillingTypeHosting, cmd.BillingType)
	require.Nil(t, cmd.SubscriptionID)
	require.Zero(t, cmd.BalanceCost)
	require.Zero(t, cmd.SubscriptionCost)
	require.Equal(t, int64(77), cmd.HostingAdmission.CardID())
	require.Nil(t, cmd.HostingScope.SubscriptionID)

	expectedSonnet, err := billing.CalculateTokenCostForRequest(TokenCostRequest{
		Ctx:            context.Background(),
		Model:          "claude-sonnet-4-5",
		Group:          group,
		Tokens:         UsageTokens{InputTokens: 1000, OutputTokens: 500},
		RateMultiplier: 1,
	})
	require.NoError(t, err)
	require.InDelta(t, expectedSonnet.ActualCost, cmd.UsageLog.ActualCost, 1e-12)
	require.Nil(t, cmd.UsageLog.SubscriptionID)
	require.Equal(t, BillingTypeHosting, cmd.UsageLog.BillingType)

	// OpenAIGatewayService backup path settles identically.
	openaiGW := &OpenAIGatewayService{
		cfg:              cfg,
		billingService:   billing,
		resolver:         NewModelPricingResolver(nil, billing),
		usageBillingRepo: captureRepo,
		usageLogRepo:     usageRepo,
		deferredService:  &DeferredService{},
	}
	err = openaiGW.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:     "req_h_gpt_backup",
			Model:         "claude-sonnet-4-5",
			UpstreamModel: "gpt-5",
			Usage:         OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
		},
		APIKey:       apiKey,
		User:         user,
		Account:      &Account{ID: 301, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
		Subscription: sub,
		ChannelUsageFields: ChannelUsageFields{
			OriginalModel:      "claude-sonnet-4-5",
			ChannelMappedModel: "gpt-5",
			BillingModelSource: BillingModelSourceUpstream,
		},
	})
	require.NoError(t, err)
	require.Len(t, captureRepo.cmds, 2)
	require.Zero(t, usageRepo.calls)
	cmd2 := captureRepo.cmds[1]
	require.Equal(t, BillingTypeHosting, cmd2.BillingType)
	require.Nil(t, cmd2.SubscriptionID)
	require.Zero(t, cmd2.BalanceCost)
	require.Zero(t, cmd2.SubscriptionCost)
	require.Equal(t, int64(77), cmd2.HostingAdmission.CardID())
	require.InDelta(t, expectedSonnet.ActualCost, cmd2.UsageLog.ActualCost, 1e-12)
}
