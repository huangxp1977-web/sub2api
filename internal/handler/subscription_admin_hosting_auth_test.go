//go:build unit

package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

type hostingAuthUserRepo struct {
	service.UserRepository
	users map[int64]*service.User
}

func (r *hostingAuthUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	user, ok := r.users[id]
	if !ok {
		return nil, service.ErrUserNotFound
	}
	clone := *user
	return &clone, nil
}

// UserService.GetByID always hydrates the avatar, including during authentication.
func (r *hostingAuthUserRepo) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

func TestAdminHostingJWTPostgres(t *testing.T) {
	dsn := os.Getenv("AUTHORIZED_LEDGER_TEST_DSN")
	if dsn == "" {
		t.Skip("AUTHORIZED_LEDGER_TEST_DSN is not set")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// TEMP tables shadow production names on the sole connection; no persistent writes.
	_, err = db.ExecContext(ctx, `
CREATE TEMP TABLE users (id bigint, email text, status text, deleted_at timestamptz);
CREATE TEMP TABLE groups (id bigint, name text, status text, platform text, subscription_type text, daily_limit_usd numeric, weekly_limit_usd numeric, monthly_limit_usd numeric, deleted_at timestamptz);
CREATE TEMP TABLE user_allowed_groups (user_id bigint, group_id bigint);
CREATE TEMP TABLE user_subscriptions (id bigint, user_id bigint, group_id bigint, status text, starts_at timestamptz, expires_at timestamptz, daily_window_start timestamptz, weekly_window_start timestamptz, monthly_window_start timestamptz, daily_usage_usd numeric DEFAULT 0, weekly_usage_usd numeric DEFAULT 0, monthly_usage_usd numeric DEFAULT 0, deleted_at timestamptz);
CREATE TEMP TABLE accounts (id bigint, name text, platform text, type text, status text, credentials jsonb, extra jsonb, session_window_end timestamptz, expires_at timestamptz, deleted_at timestamptz);
CREATE TEMP TABLE account_groups (account_id bigint, group_id bigint, created_at timestamptz);
CREATE TEMP TABLE usage_logs (user_id bigint, group_id bigint, subscription_id bigint, account_id bigint, created_at timestamptz, total_cost numeric, actual_cost numeric);
INSERT INTO users VALUES (1,'admin@example.com','active',NULL),(2,'customer@example.com','active',NULL),(9,'regular@example.com','active',NULL);
INSERT INTO groups VALUES (10,'hosting','active','anthropic','subscription',20,200,600,NULL);
INSERT INTO user_subscriptions (id,user_id,group_id,status,starts_at,expires_at,daily_window_start,weekly_window_start,monthly_window_start,weekly_usage_usd) VALUES
 (20,2,10,'active',now()-interval '2 days',now()+interval '20 days',now()-interval '1 hour',now()-interval '1 day',now()-interval '2 days',140.012);
INSERT INTO accounts (id,name,platform,type,status,credentials,extra) VALUES
 (41,'customer account','anthropic','oauth','active','{"plan_type":"max","access_token":"HOSTING_AUTH_SECRET"}','{}');
INSERT INTO account_groups VALUES (41,10,now()-interval '3 days');
INSERT INTO usage_logs VALUES (2,10,20,41,now()-interval '2 hours',110,108.866);
`)
	require.NoError(t, err)
	entClient := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	h := NewSubscriptionHandler(service.NewSubscriptionService(nil, nil, nil, entClient, nil))
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "hosting-auth-test-secret", ExpireHour: 1}}
	auth := service.NewAuthService(nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	now := time.Now()
	repo := &hostingAuthUserRepo{users: map[int64]*service.User{
		1: {ID: 1, Email: "admin@example.com", Role: service.RoleAdmin, Status: service.StatusActive, TokenVersion: 2, TokenVersionResolved: true, Concurrency: 1, LastActiveAt: &now},
		2: {ID: 2, Email: "customer@example.com", Role: service.RoleUser, Status: service.StatusActive, TokenVersion: 2, TokenVersionResolved: true, Concurrency: 1, LastActiveAt: &now},
		9: {ID: 9, Email: "regular@example.com", Role: service.RoleUser, Status: service.StatusActive, TokenVersion: 2, TokenVersionResolved: true, Concurrency: 1, LastActiveAt: &now},
	}}
	userSvc := service.NewUserService(repo, nil, nil, nil)
	tokens := make(map[int64]string)
	for id, user := range repo.users {
		tokens[id], err = auth.GenerateToken(ctx, user)
		require.NoError(t, err)
	}
	router := gin.New()
	admin := router.Group("/api/v1/admin", gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, userSvc, nil, nil)))
	admin.GET("/users/hosting", h.ListAdminHostingUsers)
	admin.GET("/users/:id/authorized-accounts/usage", h.GetAdminHostingUser)
	user := router.Group("/api/v1/user", gin.HandlerFunc(middleware.NewJWTAuthMiddleware(auth, userSvc, nil, nil)))
	user.GET("/authorized-accounts/usage", h.GetAuthorizedAccountsUsage)
	request := func(path, token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	const detailPath = "/api/v1/admin/users/2/authorized-accounts/usage"
	for _, path := range []string{detailPath, "/api/v1/admin/users/hosting"} {
		w := request(path, "")
		require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
		w = request(path, tokens[9])
		require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	}

	w := request(detailPath, tokens[1])
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var detail struct {
		Data service.AdminHostingUserDetail `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &detail))
	require.EqualValues(t, 2, detail.Data.ID)
	require.Equal(t, repo.users[2].Email, detail.Data.Email)
	require.NotEqual(t, repo.users[1].Email, detail.Data.Email)
	require.Len(t, detail.Data.Accounts, 1)
	require.EqualValues(t, 41, detail.Data.Accounts[0].AccountID)
	require.NotNil(t, detail.Data.Accounts[0].CumulativeActualCostUSD)
	require.InDelta(t, 108.866, *detail.Data.Accounts[0].CumulativeActualCostUSD, 1e-9)
	require.Len(t, detail.Data.ServiceStatuses, 1)
	require.InDelta(t, 140.012, detail.Data.ServiceStatuses[0].Weekly.UsageUSD, 1e-9)
	require.Len(t, detail.Data.SubscriptionSummaries, 1)
	comparison, ok := detail.Data.SubscriptionSummaries[0].CounterComparison["seven_day"]
	require.True(t, ok)
	require.NotNil(t, comparison.LedgerActualCostUSD)
	require.NotNil(t, comparison.DeltaUSD)
	require.InDelta(t, 108.866, *comparison.LedgerActualCostUSD, 1e-9)
	require.InDelta(t, 31.146, *comparison.DeltaUSD, 1e-9)
	if path := os.Getenv("ADMIN_HOSTING_FIXTURE_OUT"); path != "" {
		require.NoError(t, os.WriteFile(path, w.Body.Bytes(), 0600))
	}
	require.NotContains(t, w.Body.String(), "HOSTING_AUTH_SECRET")

	for _, tc := range []struct {
		id   string
		code int
	}{{"999", http.StatusNotFound}, {"bad", http.StatusBadRequest}, {"0", http.StatusBadRequest}} {
		w = request("/api/v1/admin/users/"+tc.id+"/authorized-accounts/usage", tokens[1])
		require.Equal(t, tc.code, w.Code, w.Body.String())
	}
	for _, tc := range []struct {
		query string
		total int64
		page  int
		items int
	}{
		{"?search=CUSTOMER&page=1&page_size=1", 1, 1, 1},
		{"?search=2&page=1&page_size=1", 1, 1, 1},
		{"?page=2&page_size=1", 1, 2, 0},
		{"?search=absent&page=1&page_size=1", 0, 1, 0},
	} {
		w = request("/api/v1/admin/users/hosting"+tc.query, tokens[1])
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var page struct {
			Data service.AdminHostingUsersPage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
		require.Equal(t, tc.total, page.Data.Total)
		require.Equal(t, tc.page, page.Data.Page)
		require.Equal(t, 1, page.Data.PageSize)
		require.Len(t, page.Data.Items, tc.items)
		if tc.items > 0 {
			require.EqualValues(t, 2, page.Data.Items[0].ID)
			require.Equal(t, repo.users[2].Email, page.Data.Items[0].Email)
		}
	}

	// Real customer JWT chooses the current user, not a supplied target user_id.
	for _, id := range []int64{2, 9} {
		w = request("/api/v1/user/authorized-accounts/usage?user_id=2", tokens[id])
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var projection struct {
			Data service.AuthorizedAccountsUsageProjection `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &projection))
		if id == 2 {
			require.Len(t, projection.Data.Accounts, 1)
			stableAdmin := append([]service.AuthorizedSubscriptionSummary(nil), detail.Data.SubscriptionSummaries...)
			stableCustomer := append([]service.AuthorizedSubscriptionSummary(nil), projection.Data.SubscriptionSummaries...)
			require.Len(t, stableCustomer, len(stableAdmin))
			for i := range stableAdmin {
				for _, windows := range [][2]*service.UsageWindowInfo{
					{stableAdmin[i].SevenDay, stableCustomer[i].SevenDay},
					{stableAdmin[i].UnassignedUsage.SevenDay, stableCustomer[i].UnassignedUsage.SevenDay},
				} {
					require.NotNil(t, windows[0])
					require.NotNil(t, windows[1])
					require.InDelta(t, windows[0].RemainingSeconds, windows[1].RemainingSeconds, 5)
					windows[0].RemainingSeconds = 0
					windows[1].RemainingSeconds = 0
				}
			}
			require.Equal(t, stableAdmin, stableCustomer)
		} else {
			require.Empty(t, projection.Data.Accounts)
			require.Empty(t, projection.Data.SubscriptionSummaries)
		}
	}
}
