//go:build unit

package routes

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type fallbackGroups struct {
	firstReleaseGroups
	balance *service.Group
	lookups int
}

func (g *fallbackGroups) GetByIDLite(ctx context.Context, id int64) (*service.Group, error) {
	if id == g.balance.ID {
		g.lookups++
		return g.balance, nil
	}
	return g.firstReleaseGroups.GetByIDLite(ctx, id)
}
func (g *fallbackGroups) GetByID(ctx context.Context, id int64) (*service.Group, error) {
	return g.GetByIDLite(ctx, id)
}

type fallbackAccounts struct {
	firstReleaseAccounts
	backup service.Account
}

func (a *fallbackAccounts) ListSchedulableByGroupIDAndPlatform(ctx context.Context, id int64, platform string) ([]service.Account, error) {
	if id == a.backup.AccountGroups[0].GroupID {
		return []service.Account{a.backup}, nil
	}
	return []service.Account{a.account}, nil
}
func (a *fallbackAccounts) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	if id == a.backup.ID {
		return &a.backup, nil
	}
	return &a.account, nil
}

type fallbackWallet struct {
	firstReleaseNoWallet
	reads, deductions atomic.Int64
}

func (w *fallbackWallet) GetUserBalance(context.Context, int64) (float64, error) {
	w.reads.Add(1)
	return 20, nil
}
func (w *fallbackWallet) DeductUserBalance(context.Context, int64, float64) error {
	w.deductions.Add(1)
	return nil
}

type fallbackPort struct {
	firstReleasePort
	ag int
}

func (p *fallbackPort) Do(r *http.Request, proxy string, id int64, n int) (*http.Response, error) {
	if id == 5 {
		p.ag++
		r.Body.Close()
		return &http.Response{StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Prompt is too long"}}`))}, nil
	}
	return p.firstReleasePort.Do(r, proxy, id, n)
}
func (p *fallbackPort) DoWithTLS(r *http.Request, proxy string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.Do(r, proxy, id, n)
}

func TestMessagesAGPromptTooLongBillingFallback(t *testing.T) {
	for _, mode := range []string{service.SubscriptionTypeSubscription, service.SubscriptionTypeHosting, service.SubscriptionTypeStandard} {
		t.Run(mode, func(t *testing.T) {
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20}}
			backup := &service.Group{ID: 7, Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeStandard, Hydrated: true, RateMultiplier: 1}
			orig := &service.Group{ID: 3, Status: service.StatusActive, Platform: service.PlatformAntigravity, SubscriptionType: mode, Hydrated: true, RateMultiplier: 1, FallbackGroupIDOnInvalidRequest: &backup.ID}
			groups := &fallbackGroups{firstReleaseGroups: firstReleaseGroups{group: orig}, balance: backup}
			user := &service.User{ID: 2, Status: service.StatusActive, Concurrency: 1}
			if mode == service.SubscriptionTypeStandard {
				user.Balance = 20
			}
			key := &service.APIKey{ID: 1, Key: "fixture-fallback", Status: service.StatusAPIKeyActive, UserID: user.ID, User: user, GroupID: &orig.ID, Group: orig}
			now := time.Now()
			sub := &service.UserSubscription{ID: 4, UserID: user.ID, GroupID: orig.ID, Status: service.SubscriptionStatusActive, StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now}
			subsRepo := firstReleaseSubs{sub: sub}
			subs := service.NewSubscriptionService(groups, subsRepo, nil, nil, cfg)
			t.Cleanup(subs.Stop)
			wallet := &fallbackWallet{}
			b := service.NewBillingCacheService(wallet, nil, subsRepo, nil, nil, nil, cfg, nil)
			t.Cleanup(b.Stop)
			ag := service.Account{ID: 5, Type: service.AccountTypeOAuth, Platform: service.PlatformAntigravity, Credentials: map[string]any{"access_token": "fixture-only", "project_id": "fixture-project"}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, AccountGroups: []service.AccountGroup{{GroupID: orig.ID}}}
			cash := service.Account{ID: 6, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "fixture-only"}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, AccountGroups: []service.AccountGroup{{GroupID: backup.ID}}}
			accounts := &fallbackAccounts{firstReleaseAccounts: firstReleaseAccounts{account: ag}, backup: cash}
			keys := service.NewAPIKeyService(firstReleaseKeys{key: key}, nil, nil, nil, nil, nil, cfg)
			settings := service.NewSettingService(firstReleaseSettings{}, cfg)
			conc := service.NewConcurrencyService(firstReleaseSlots{})
			port := &fallbackPort{firstReleasePort: firstReleasePort{t: t}}
			usage := &firstReleaseUsage{}
			rl := service.NewRateLimitService(accounts, usage, cfg, nil, nil)
			gw := service.NewGatewayService(accounts, groups, usage, usage, nil, subsRepo, nil, nil, cfg, nil, conc, service.NewBillingService(cfg, nil), rl, b, nil, port, &service.DeferredService{}, nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil)
			agGW := service.NewAntigravityGatewayService(accounts, nil, nil, &service.AntigravityTokenProvider{}, rl, port, settings, nil)
			h := handler.NewGatewayHandler(gw, nil, nil, agGW, nil, conc, b, nil, keys, nil, nil, nil, nil, cfg, settings)
			router := gin.New()
			auth := middleware.NewAPIKeyAuthMiddleware(keys, subs, cfg)
			RegisterGatewayRoutes(router, &handler.Handlers{Gateway: h, OpenAIGateway: &handler.OpenAIGatewayHandler{}, AsyncImage: handler.NewAsyncImageHandler(nil, nil)}, auth, keys, subs, nil, settings, nil, cfg)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-opus-4-6","max_tokens":64,"messages":[{"role":"user","content":"fixture"}]}`))
			req.Header.Set("X-API-Key", key.Key)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			t.Logf("status=%d ag=%d fallbackLookups=%d fallbackDispatch=%v walletReads=%d usageCommands=%d", w.Code, port.ag, groups.lookups, port.dispatchIDs, wallet.reads.Load(), len(usage.commands))
			require.Equal(t, 1, port.ag, w.Body.String())
			if mode == service.SubscriptionTypeStandard {
				require.Equal(t, 200, w.Code, w.Body.String())
				require.Positive(t, groups.lookups)
				require.Equal(t, []int64{cash.ID}, port.dispatchIDs)
				require.Len(t, usage.commands, 1)
				require.Nil(t, usage.commands[0].SubscriptionID)
				require.Equal(t, cash.ID, usage.commands[0].AccountID)
				require.Positive(t, usage.commands[0].BalanceCost)
				require.Zero(t, usage.commands[0].SubscriptionCost)
				return
			}
			require.Equal(t, 400, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), "invalid_request_error")
			require.Contains(t, w.Body.String(), "Prompt is too long")
			require.Zero(t, groups.lookups)
			require.Empty(t, port.dispatchIDs)
			require.Zero(t, wallet.reads.Load())
			require.Zero(t, wallet.deductions.Load())
			require.Empty(t, usage.commands)
			require.Equal(t, orig.ID, sub.GroupID)
		})
	}
}

func (a *fallbackAccounts) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, id int64, platforms []string) ([]service.Account, error) {
	return a.ListSchedulableByGroupIDAndPlatform(ctx, id, platforms[0])
}
