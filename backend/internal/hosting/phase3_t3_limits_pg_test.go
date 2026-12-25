package hosting_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type phase3APIKeyRepo struct {
	service.APIKeyRepository
	keys       map[string]*service.APIKey
	touchCalls atomic.Int32
}

func (r *phase3APIKeyRepo) GetByKeyForAuth(_ context.Context, key string) (*service.APIKey, error) {
	found, ok := r.keys[key]
	if !ok || found == nil {
		return nil, service.ErrAPIKeyNotFound
	}
	cp := *found
	if found.User != nil {
		u := *found.User
		cp.User = &u
	}
	if found.Group != nil {
		g := *found.Group
		cp.Group = &g
	}
	return &cp, nil
}

func (r *phase3APIKeyRepo) UpdateLastUsed(context.Context, int64, time.Time) error {
	r.touchCalls.Add(1)
	return nil
}

type phase3SubRepo struct {
	service.UserSubscriptionRepository
	calls atomic.Int32
}

func (r *phase3SubRepo) GetActiveByUserIDAndGroupID(context.Context, int64, int64) (*service.UserSubscription, error) {
	r.calls.Add(1)
	return nil, service.ErrSubscriptionNotFound
}

func newPhase3T3Router(
	rt *hosting.Runtime,
	keys map[string]*service.APIKey,
) (*gin.Engine, *phase3APIKeyRepo, *phase3SubRepo) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		RunMode: config.RunModeStandard,
		Gateway: config.GatewayConfig{
			MaxBodySize:     1024 * 1024,
			TextMaxBodySize: 1024 * 1024,
		},
	}
	keyRepo := &phase3APIKeyRepo{keys: keys}
	subRepo := &phase3SubRepo{}
	apiKeySvc := service.NewAPIKeyService(keyRepo, nil, nil, nil, nil, nil, cfg)
	subSvc := service.NewSubscriptionService(nil, subRepo, nil, nil, nil)
	gwSvc := service.NewGatewayService(
		nil, nil, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	if rt != nil {
		gwSvc.SetHostingRuntime(rt)
	}
	gwHandler := handler.NewGatewayHandler(
		gwSvc, nil, nil, nil, nil, nil, nil, nil,
		apiKeySvc, nil, nil, nil, nil, cfg, nil,
	)
	router := gin.New()
	routes.RegisterGatewayRoutes(
		router,
		&handler.Handlers{Gateway: gwHandler, OpenAIGateway: &handler.OpenAIGatewayHandler{}},
		servermiddleware.NewAPIKeyAuthMiddleware(apiKeySvc, subSvc, cfg),
		apiKeySvc,
		subSvc,
		nil,
		nil,
		nil,
		cfg,
	)
	return router, keyRepo, subRepo
}

type phase3T3Payload struct {
	Version  int                           `json:"version"`
	Accounts []hosting.T3UsageLimitAccount `json:"accounts"`
}

func hostingTableCounts(t *testing.T, ctx context.Context, db *sql.DB) (cards, windows, attrs int) {
	t.Helper()
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM hosting.card`).Scan(&cards))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM hosting.card_window`).Scan(&windows))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM hosting.usage_attribution`).Scan(&attrs))
	return cards, windows, attrs
}

func TestPhase3T3UsageLimitsPG_ReadOnlyTxAndZeroSideEffects(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase2TempDB(t, "p3_ro")

	userID := seedPhase2User(t, ctx, db, "ro-user@example.com", 0)
	groupID := seedPhase2Group(t, ctx, db, "ro-hosting-group", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keyID := seedPhase2APIKey(t, ctx, db, userID, groupID)
	acctID := seedPhase2Account(t, ctx, db, "claude-primary-ro")

	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	_, err := rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode:      "default",
		Capacity5hUSD: 30,
		Capacity7dUSD: 200,
		EffectiveAt:   eff.Add(-time.Hour),
		PublishedBy:   "admin",
		EvidenceRef:   "policy:p3:ro",
	})
	require.NoError(t, err)

	plan := "default"
	card1, err := rt.CreateCard(ctx, hosting.Card{
		UserID: userID, Ordinal: 1, PlanCode: &plan,
		EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p3:ro:c1",
	})
	require.NoError(t, err)
	card2, err := rt.CreateCard(ctx, hosting.Card{
		UserID: userID, Ordinal: 2, PlanCode: &plan,
		EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p3:ro:c2",
	})
	require.NoError(t, err)

	// Settle one request on Card 1 so Card 1 has active verified 5h/7d windows,
	// while Card 2 remains an idle 1A card with zero windows in hosting.card_window.
	admittedAt := now.Add(-15 * time.Minute)
	frozen, adm, err := rt.SelectRequestAdmission(ctx, userID, admittedAt)
	require.NoError(t, err)
	require.True(t, adm.Allowed)
	require.Equal(t, card1.CardID, frozen.CardID())

	logID := seedPhase2UsageLog(t, ctx, db, userID, keyID, acctID, &groupID, nil, service.BillingTypeHosting, "req-ro-1", 4.5, admittedAt.Add(time.Second))
	settlePhase2HostingLog(t, ctx, db, hosting.RequestWindowScope{UserID: userID, GroupID: groupID}, logID, frozen)

	beforeCards, beforeWindows, beforeAttrs := hostingTableCounts(t, ctx, db)

	// Execute ReadUserT3UsageLimits inside a PostgreSQL READ ONLY transaction.
	roTx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = roTx.Rollback() }()

	accounts, err := hosting.NewRuntime(roTx).ReadUserT3UsageLimits(ctx, userID, now)
	require.NoError(t, err)
	require.NoError(t, roTx.Commit())

	require.Len(t, accounts, 2)
	// Card 1: active verified 5h (15%) & 7d (2.3%) with resetsAt
	require.Equal(t, hosting.T3OpaqueCardID(card1.CardID), accounts[0].ID)
	require.Equal(t, "Claude 卡 1", accounts[0].Label)
	require.Len(t, accounts[0].Windows, 2)
	require.Equal(t, 15.0, accounts[0].Windows[0].UsedPercent)
	require.NotNil(t, accounts[0].Windows[0].ResetsAt)
	require.Equal(t, admittedAt.Add(hosting.Period5h).UTC().Format(time.RFC3339), *accounts[0].Windows[0].ResetsAt)
	require.Equal(t, 2.3, accounts[0].Windows[1].UsedPercent)
	require.NotNil(t, accounts[0].Windows[1].ResetsAt)

	// Card 2: idle 1A card with usedPercent=0 and resetsAt omitted
	require.Equal(t, hosting.T3OpaqueCardID(card2.CardID), accounts[1].ID)
	require.Equal(t, "Claude 卡 2", accounts[1].Label)
	require.Len(t, accounts[1].Windows, 2)
	require.Equal(t, 0.0, accounts[1].Windows[0].UsedPercent)
	require.Nil(t, accounts[1].Windows[0].ResetsAt)
	require.Equal(t, 0.0, accounts[1].Windows[1].UsedPercent)
	require.Nil(t, accounts[1].Windows[1].ResetsAt)

	afterCards, afterWindows, afterAttrs := hostingTableCounts(t, ctx, db)
	require.Equal(t, beforeCards, afterCards)
	require.Equal(t, beforeWindows, afterWindows)
	require.Equal(t, beforeAttrs, afterAttrs)
}

func TestPhase3T3UsageLimitsPG_CrossTenantAndGroupTypeIsolation(t *testing.T) {
	ctx := context.Background()
	db, rt, _ := bootstrapPhase2TempDB(t, "p3_iso")
	now := time.Now().UTC().Truncate(time.Microsecond)

	userA := seedPhase2User(t, ctx, db, "tenant-a@secret-corp.example", 0)
	userB := seedPhase2User(t, ctx, db, "tenant-b@secret-corp.example", 0)
	groupA := seedPhase2Group(t, ctx, db, "internal-gpt-backup-group-a", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	groupB := seedPhase2Group(t, ctx, db, "internal-antigravity-group-b", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	subGroupA := seedPhase2Group(t, ctx, db, "ordinary-sub-group-a", service.PlatformAnthropic, service.SubscriptionTypeSubscription)
	stdGroupA := seedPhase2Group(t, ctx, db, "ordinary-std-group-a", service.PlatformAnthropic, service.SubscriptionTypeStandard)

	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	_, err := rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedBy: "admin", EvidenceRef: "policy:p3:iso",
	})
	require.NoError(t, err)

	plan := "default"
	cardA1, err := rt.CreateCard(ctx, hosting.Card{UserID: userA, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:a1"})
	require.NoError(t, err)
	cardA2, err := rt.CreateCard(ctx, hosting.Card{UserID: userA, Ordinal: 2, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:a2"})
	require.NoError(t, err)
	cardB1, err := rt.CreateCard(ctx, hosting.Card{UserID: userB, Ordinal: 1, PlanCode: &plan, EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:b1"})
	require.NoError(t, err)

	keys := map[string]*service.APIKey{
		"sk-user-a-hosting": {
			ID: 1, UserID: userA, Key: "sk-user-a-hosting", Status: service.StatusActive, GroupID: &groupA,
			User: &service.User{ID: userA, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{groupA}},
			Group: &service.Group{
				ID: groupA, Name: "internal-gpt-backup-group-a", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true, IsExclusive: true, PortalKeyHidden: true,
				SubscriptionType: service.SubscriptionTypeHosting,
			},
		},
		"sk-user-b-hosting": {
			ID: 2, UserID: userB, Key: "sk-user-b-hosting", Status: service.StatusActive, GroupID: &groupB,
			User: &service.User{ID: userB, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{groupB}},
			Group: &service.Group{
				ID: groupB, Name: "internal-antigravity-group-b", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true, IsExclusive: true, PortalKeyHidden: true,
				SubscriptionType: service.SubscriptionTypeHosting,
			},
		},
		"sk-user-a-sub": {
			ID: 3, UserID: userA, Key: "sk-user-a-sub", Status: service.StatusActive, GroupID: &subGroupA,
			User: &service.User{ID: userA, Role: service.RoleUser, Status: service.StatusActive},
			Group: &service.Group{
				ID: subGroupA, Name: "ordinary-sub-group-a", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true, SubscriptionType: service.SubscriptionTypeSubscription,
			},
		},
		"sk-user-a-std": {
			ID: 4, UserID: userA, Key: "sk-user-a-std", Status: service.StatusActive, GroupID: &stdGroupA,
			User: &service.User{ID: userA, Role: service.RoleUser, Status: service.StatusActive, Balance: 0},
			Group: &service.Group{
				ID: stdGroupA, Name: "ordinary-std-group-a", Platform: service.PlatformAnthropic,
				Status: service.StatusActive, Hydrated: true, SubscriptionType: service.SubscriptionTypeStandard,
			},
		},
		"sk-user-a-unassigned": {
			ID: 5, UserID: userA, Key: "sk-user-a-unassigned", Status: service.StatusActive,
			User: &service.User{ID: userA, Role: service.RoleUser, Status: service.StatusActive, Balance: 0},
		},
	}

	router, keyRepo, subRepo := newPhase3T3Router(rt, keys)

	getLimits := func(bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/v1/t3/usage-limits", nil)
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// User A sees only Card A1 & A2
	recA := getLimits("sk-user-a-hosting")
	require.Equal(t, http.StatusOK, recA.Code, recA.Body.String())
	require.Equal(t, "no-store", recA.Header().Get("Cache-Control"))
	var payloadA phase3T3Payload
	require.NoError(t, json.Unmarshal(recA.Body.Bytes(), &payloadA))
	require.Equal(t, 1, payloadA.Version)
	require.Len(t, payloadA.Accounts, 2)
	require.Equal(t, hosting.T3OpaqueCardID(cardA1.CardID), payloadA.Accounts[0].ID)
	require.Equal(t, hosting.T3OpaqueCardID(cardA2.CardID), payloadA.Accounts[1].ID)

	// User B sees only Card B1
	recB := getLimits("sk-user-b-hosting")
	require.Equal(t, http.StatusOK, recB.Code, recB.Body.String())
	var payloadB phase3T3Payload
	require.NoError(t, json.Unmarshal(recB.Body.Bytes(), &payloadB))
	require.Len(t, payloadB.Accounts, 1)
	require.Equal(t, hosting.T3OpaqueCardID(cardB1.CardID), payloadB.Accounts[0].ID)

	// Anti-leak assertions across both hosting responses
	for _, body := range []string{recA.Body.String(), recB.Body.String()} {
		lower := strings.ToLower(body)
		for _, forbidden := range []string{
			"tenant-a", "tenant-b", "secret-corp", "internal-gpt", "internal-antigravity",
			"gpt", "antigravity", "gemini", "fallback", "backup", "subscription_id",
			fmt.Sprintf(`"%d"`, cardA1.CardID), fmt.Sprintf(`"%d"`, cardB1.CardID),
		} {
			require.NotContains(t, lower, forbidden, "response leaked forbidden token %q: %s", forbidden, body)
		}
	}

	// Non-hosting keys return 200 {"version":1,"accounts":[]}
	for _, key := range []string{"sk-user-a-sub", "sk-user-a-std", "sk-user-a-unassigned"} {
		rec := getLimits(key)
		require.Equal(t, http.StatusOK, rec.Code, "key=%s body=%s", key, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		require.JSONEq(t, `{"version":1,"accounts":[]}`, rec.Body.String())
	}

	require.Zero(t, keyRepo.touchCalls.Load())
	require.Zero(t, subRepo.calls.Load())
}

func TestPhase3T3UsageLimitsPG_ExhaustedCrossExpiryAndDemandDrivenTransition(t *testing.T) {
	ctx := context.Background()
	db, rt, _ := bootstrapPhase2TempDB(t, "p3_trans")
	now := time.Now().UTC().Truncate(time.Microsecond)

	userID := seedPhase2User(t, ctx, db, "trans@example.com", 0)
	groupID := seedPhase2Group(t, ctx, db, "trans-hosting", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keyID := seedPhase2APIKey(t, ctx, db, userID, groupID)
	acctID := seedPhase2Account(t, ctx, db, "claude-primary-trans")

	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	_, err := rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedBy: "admin", EvidenceRef: "policy:p3:trans",
	})
	require.NoError(t, err)

	plan := "default"
	card1, err := rt.CreateCard(ctx, hosting.Card{
		UserID: userID, Ordinal: 1, PlanCode: &plan,
		EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:p3:trans:c1",
	})
	require.NoError(t, err)

	apiKey := &service.APIKey{
		ID: keyID, UserID: userID, Key: "sk-trans", Status: service.StatusActive, GroupID: &groupID,
		User: &service.User{ID: userID, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{groupID}},
		Group: &service.Group{
			ID: groupID, Name: "trans-hosting", Platform: service.PlatformAnthropic,
			Status: service.StatusActive, Hydrated: true, IsExclusive: true,
			SubscriptionType: service.SubscriptionTypeHosting,
		},
	}
	router, _, _ := newPhase3T3Router(rt, map[string]*service.APIKey{"sk-trans": apiKey})

	poll := func() phase3T3Payload {
		req := httptest.NewRequest(http.MethodGet, "/v1/t3/usage-limits", nil)
		req.Header.Set("Authorization", "Bearer sk-trans")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var p phase3T3Payload
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		return p
	}

	// Step 1: Idle 1A card -> usedPercent=0, resetsAt omitted.
	p0 := poll()
	require.Len(t, p0.Accounts, 1)
	require.Equal(t, 0.0, p0.Accounts[0].Windows[0].UsedPercent)
	require.Nil(t, p0.Accounts[0].Windows[0].ResetsAt)
	require.Equal(t, 0.0, p0.Accounts[0].Windows[1].UsedPercent)
	require.Nil(t, p0.Accounts[0].Windows[1].ResetsAt)

	// Step 2: Settle first request ($15.00) -> 5h=50%, 7d=7.5%, both with resetsAt.
	admitted1 := now.Add(-10 * time.Minute)
	frozen1, adm1, err := rt.SelectRequestAdmission(ctx, userID, admitted1)
	require.NoError(t, err)
	require.True(t, adm1.Allowed)
	require.Equal(t, card1.CardID, frozen1.CardID())

	log1 := seedPhase2UsageLog(t, ctx, db, userID, keyID, acctID, &groupID, nil, service.BillingTypeHosting, "req-trans-1", 15.0, admitted1.Add(time.Second))
	settlePhase2HostingLog(t, ctx, db, hosting.RequestWindowScope{UserID: userID, GroupID: groupID}, log1, frozen1)

	p1 := poll()
	require.Len(t, p1.Accounts, 1)
	require.Equal(t, 50.0, p1.Accounts[0].Windows[0].UsedPercent)
	require.NotNil(t, p1.Accounts[0].Windows[0].ResetsAt)
	require.Equal(t, admitted1.Add(hosting.Period5h).UTC().Format(time.RFC3339), *p1.Accounts[0].Windows[0].ResetsAt)
	require.Equal(t, 7.5, p1.Accounts[0].Windows[1].UsedPercent)
	require.NotNil(t, p1.Accounts[0].Windows[1].ResetsAt)
	require.Equal(t, admitted1.Add(hosting.Period7d).UTC().Format(time.RFC3339), *p1.Accounts[0].Windows[1].ResetsAt)

	// Step 3: Settle second request pushing 5h over $30 ($15 + $20 = $35) AND mark key quota_exhausted.
	admitted2 := now.Add(-5 * time.Minute)
	frozen2, adm2, err := rt.SelectRequestAdmission(ctx, userID, admitted2)
	require.NoError(t, err)
	require.True(t, adm2.Allowed)
	log2 := seedPhase2UsageLog(t, ctx, db, userID, keyID, acctID, &groupID, nil, service.BillingTypeHosting, "req-trans-2", 20.0, admitted2.Add(time.Second))
	settlePhase2HostingLog(t, ctx, db, hosting.RequestWindowScope{UserID: userID, GroupID: groupID}, log2, frozen2)

	apiKey.Status = service.StatusAPIKeyQuotaExhausted
	p2 := poll()
	require.Len(t, p2.Accounts, 1)
	require.Equal(t, 100.0, p2.Accounts[0].Windows[0].UsedPercent)
	require.NotNil(t, p2.Accounts[0].Windows[0].ResetsAt)
	require.Equal(t, 17.5, p2.Accounts[0].Windows[1].UsedPercent)

	// Step 4: Deterministic cross-expiry usage_at check (admitted before expires_at, created_at after expires_at).
	user2 := seedPhase2User(t, ctx, db, "cross-exp@example.com", 0)
	group2 := seedPhase2Group(t, ctx, db, "cross-exp-hosting", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	key2 := seedPhase2APIKey(t, ctx, db, user2, group2)
	expShort := eff.Add(48 * time.Hour)
	_, err = rt.CreateCard(ctx, hosting.Card{
		UserID: user2, Ordinal: 1, PlanCode: &plan,
		EffectiveAt: eff, ExpiresAt: &expShort, EvidenceRef: "ev:p3:cross:c1",
	})
	require.NoError(t, err)

	admittedBeforeExp := expShort.Add(-20 * time.Minute)
	frozenCE, admCE, err := rt.SelectRequestAdmission(ctx, user2, admittedBeforeExp)
	require.NoError(t, err)
	require.True(t, admCE.Allowed)
	logCE := seedPhase2UsageLog(t, ctx, db, user2, key2, acctID, &group2, nil, service.BillingTypeHosting, "req-cross-exp", 33.0, expShort.Add(5*time.Minute))
	resCE := settlePhase2HostingLog(t, ctx, db, hosting.RequestWindowScope{UserID: user2, GroupID: group2}, logCE, frozenCE)
	require.Equal(t, hosting.AttrAssigned, resCE.Status)

	// Reading just before expires_at sees clamped 100% on 5h and 16.5% on 7d via usage_at.
	ceAccounts, err := rt.ReadUserT3UsageLimits(ctx, user2, expShort.Add(-time.Minute))
	require.NoError(t, err)
	require.Len(t, ceAccounts, 1)
	require.Equal(t, 100.0, ceAccounts[0].Windows[0].UsedPercent)
	require.Equal(t, 16.5, ceAccounts[0].Windows[1].UsedPercent)
}

func TestPhase3T3UsageLimitsPG_PendingUnverifiedAndMissingPolicyFailClosed(t *testing.T) {
	ctx := context.Background()
	db, rt, now := bootstrapPhase2TempDB(t, "p3_failclosed")

	eff := now.Add(-24 * time.Hour)
	exp := now.Add(29 * 24 * time.Hour)
	plan := "default"

	// Subcase A: No policy published -> idle card omitted completely (accounts: []).
	userNoPol := seedPhase2User(t, ctx, db, "nopol@example.com", 0)
	_, err := rt.CreateCard(ctx, hosting.Card{
		UserID: userNoPol, Ordinal: 1, PlanCode: &plan,
		EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:nopol:c1",
	})
	require.NoError(t, err)
	gotNoPol, err := rt.ReadUserT3UsageLimits(ctx, userNoPol, now)
	require.NoError(t, err)
	require.NotNil(t, gotNoPol)
	require.Empty(t, gotNoPol)

	// Publish policy for remaining subcases.
	_, err = rt.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode: "default", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: eff.Add(-time.Hour), PublishedBy: "admin", EvidenceRef: "policy:p3:fc",
	})
	require.NoError(t, err)

	// Subcase B: Active 5h verified, 7d unverified -> only 5h emitted (never fabricate 0% for 7d).
	userPartial := seedPhase2User(t, ctx, db, "partial@example.com", 0)
	cardPartial, err := rt.CreateCard(ctx, hosting.Card{
		UserID: userPartial, Ordinal: 1, PlanCode: &plan,
		EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:partial:c1",
	})
	require.NoError(t, err)
	cap5, cap7 := 30.0, 200.0
	_, err = rt.InsertWindow(ctx, hosting.CardWindow{
		CardID: cardPartial.CardID, WindowKind: hosting.Window5h,
		StartsAt: now.Add(-time.Hour), EndsAt: now.Add(4 * time.Hour),
		CapacityUSD: &cap5, CoverageStatus: hosting.CoverageVerified, EvidenceRef: "ev:partial:w5",
	})
	require.NoError(t, err)
	_, err = rt.InsertWindow(ctx, hosting.CardWindow{
		CardID: cardPartial.CardID, WindowKind: hosting.Window7d,
		StartsAt: now.Add(-24 * time.Hour), EndsAt: now.Add(6 * 24 * time.Hour),
		CapacityUSD: &cap7, CoverageStatus: hosting.CoverageUnverified, EvidenceRef: "ev:partial:w7",
	})
	require.NoError(t, err)

	gotPartial, err := rt.ReadUserT3UsageLimits(ctx, userPartial, now)
	require.NoError(t, err)
	require.Len(t, gotPartial, 1)
	require.Len(t, gotPartial[0].Windows, 1)
	require.Equal(t, "five_hour", gotPartial[0].Windows[0].ID)

	// Subcase C: Pending attribution in an idle 1A card term -> card omitted completely.
	userPending := seedPhase2User(t, ctx, db, "pending@example.com", 0)
	groupPending := seedPhase2Group(t, ctx, db, "pending-hosting", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	keyPending := seedPhase2APIKey(t, ctx, db, userPending, groupPending)
	acctPending := seedPhase2Account(t, ctx, db, "claude-primary-pending")
	_, err = rt.CreateCard(ctx, hosting.Card{
		UserID: userPending, Ordinal: 1, PlanCode: &plan,
		EffectiveAt: eff, ExpiresAt: &exp, EvidenceRef: "ev:pending:c1",
	})
	require.NoError(t, err)
	pendingLog := seedPhase2UsageLog(t, ctx, db, userPending, keyPending, acctPending, &groupPending, nil, service.BillingTypeHosting, "req-pending-1", 5.0, now.Add(-2*time.Hour))
	_, err = db.ExecContext(ctx,
		`INSERT INTO hosting.usage_attribution (usage_log_id, status, pending_reason, evidence_ref) VALUES ($1, 'pending', 'card_ambiguous', 'ev:pending:attr')`,
		pendingLog)
	require.NoError(t, err)

	gotPending, err := rt.ReadUserT3UsageLimits(ctx, userPending, now)
	require.NoError(t, err)
	require.NotNil(t, gotPending)
	require.Empty(t, gotPending)
}

func TestPhase3T3UsageLimitsPG_DBFailureReturnsNon200(t *testing.T) {
	ctx := context.Background()
	db, rt, _ := bootstrapPhase2TempDB(t, "p3_dbfail")

	userID := seedPhase2User(t, ctx, db, "dbfail@example.com", 0)
	groupID := seedPhase2Group(t, ctx, db, "dbfail-hosting", service.PlatformAnthropic, service.SubscriptionTypeHosting)
	apiKey := &service.APIKey{
		ID: 1, UserID: userID, Key: "sk-dbfail", Status: service.StatusActive, GroupID: &groupID,
		User: &service.User{ID: userID, Role: service.RoleUser, Status: service.StatusActive, AllowedGroups: []int64{groupID}},
		Group: &service.Group{
			ID: groupID, Name: "dbfail-hosting", Platform: service.PlatformAnthropic,
			Status: service.StatusActive, Hydrated: true, IsExclusive: true,
			SubscriptionType: service.SubscriptionTypeHosting,
		},
	}
	router, _, _ := newPhase3T3Router(rt, map[string]*service.APIKey{"sk-dbfail": apiKey})

	// Close the underlying DB pool to force a real read failure.
	require.NoError(t, db.Close())

	req := httptest.NewRequest(http.MethodGet, "/v1/t3/usage-limits", nil)
	req.Header.Set("Authorization", "Bearer sk-dbfail")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	lower := strings.ToLower(rec.Body.String())
	require.NotContains(t, lower, "database is closed")
	require.NotContains(t, lower, "postgres")
	require.NotContains(t, lower, strconv.FormatInt(userID, 10))
}
