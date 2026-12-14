//go:build integration

package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Only authentication's user repository is a fixture. JWT verification, role
// checks, both handlers, the service, persistent reader and database are real.
// This mounts the production endpoint/middleware pair, not the whole application
// router (rate limiting, compliance and audit are outside this test).
type fulfillmentHTTPUsers struct {
	service.UserRepository
	users map[int64]*service.User
}

func (r *fulfillmentHTTPUsers) GetByID(_ context.Context, id int64) (*service.User, error) {
	u, ok := r.users[id]
	if !ok {
		return nil, service.ErrUserNotFound
	}
	copy := *u
	return &copy, nil
}
func (r *fulfillmentHTTPUsers) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

// Requires its own NEW EMPTY database, separate from the runtime/repository tests.
func TestDB328AuthorizedHTTPPostgres(t *testing.T) {
	dsn, root := os.Getenv("FULFILLMENT_DB328_HTTP_TEST_DSN"), os.Getenv("FULFILLMENT_WORKSPACE")
	require.NotEmpty(t, dsn, "dedicated empty HTTP database required")
	require.NotEmpty(t, root)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	exec := func(q string, args ...any) {
		t.Helper()
		_, e := db.ExecContext(ctx, q, args...)
		require.NoError(t, e)
	}
	exec(`CREATE TABLE users(id bigint PRIMARY KEY,email text,status text,deleted_at timestamptz);
 CREATE TABLE groups(id bigint PRIMARY KEY,name text,status text,platform text,subscription_type text,daily_limit_usd numeric,weekly_limit_usd numeric,monthly_limit_usd numeric,deleted_at timestamptz);
 CREATE TABLE user_allowed_groups(user_id bigint,group_id bigint);
 CREATE TABLE user_subscriptions(id bigint PRIMARY KEY,user_id bigint,group_id bigint,status text,starts_at timestamptz,expires_at timestamptz,daily_window_start timestamptz,weekly_window_start timestamptz,monthly_window_start timestamptz,daily_usage_usd numeric DEFAULT 0,weekly_usage_usd numeric DEFAULT 0,monthly_usage_usd numeric DEFAULT 0,deleted_at timestamptz);
 CREATE TABLE accounts(id bigint PRIMARY KEY,name text,platform text,type text,status text,credentials jsonb,extra jsonb,session_window_end timestamptz,expires_at timestamptz,deleted_at timestamptz);
 CREATE TABLE account_groups(account_id bigint,group_id bigint,created_at timestamptz);
 CREATE TABLE usage_logs(id bigint PRIMARY KEY,user_id bigint,group_id bigint,subscription_id bigint,api_key_id bigint,request_id text,account_id bigint,created_at timestamptz,actual_cost numeric,total_cost numeric);
 INSERT INTO users VALUES(1,'admin@example.test','active',NULL),(2,'customer@example.test','active',NULL),(9,'other@example.test','active',NULL);
 INSERT INTO groups VALUES(10,'hosting','active','anthropic','subscription',20,200,600,NULL);
 INSERT INTO user_subscriptions(id,user_id,group_id,status,starts_at,expires_at) VALUES(20,2,10,'active',now()-interval '2 days',now()+interval '20 days');
 INSERT INTO accounts(id,name,platform,type,status,credentials,extra) VALUES(41,'business','anthropic','oauth','active','{}','{}');
 INSERT INTO account_groups VALUES(41,10,now()-interval '3 days');`)
	for _, name := range []string{"up.sql", "guard.sql"} {
		raw, e := os.ReadFile(filepath.Join(root, "contracts/db328-r1/ddl/db328", name))
		require.NoError(t, e)
		exec(string(raw))
	}
	binary, contract := strings.Repeat("a", 64), strings.Repeat("b", 64)
	runID := "runtime:db328-r1:" + binary
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_DB328_SCOPES", "2:20:10")
	t.Setenv("FULFILLMENT_BINARY_SHA256", binary)
	t.Setenv("FULFILLMENT_CONTRACT_SHA256", contract)
	exec(`INSERT INTO fulfillment_v1.runs(run_id,input_hash,evidence_hash,highwater) VALUES($1,$2,$3,0)`, runID, binary, contract)
	start := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
	end := start.Add(7 * 24 * time.Hour)
	exec(`INSERT INTO fulfillment_v1.entitlements VALUES(2,20,10)`)
	exec(`INSERT INTO fulfillment_v1.cycles VALUES(2,20,10,$1,$2,'{"source":"isolated-certified-cycle"}')`, start, end)
	exec(`INSERT INTO fulfillment_v1.cards VALUES(2,20,10,41,1,$1,NULL,140,'{"capacity_source":"fixture:approved140","service_expiry_source":"fixture:no-independent-expiry"}')`, start)
	entClient := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	h := NewSubscriptionHandler(service.NewSubscriptionService(nil, nil, nil, entClient, nil))
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "db328-http-test-secret", ExpireHour: 1}}
	auth := service.NewAuthService(nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	now := time.Now()
	users := &fulfillmentHTTPUsers{users: map[int64]*service.User{
		1: {ID: 1, Email: "admin@example.test", Role: service.RoleAdmin, Status: service.StatusActive, TokenVersion: 2, TokenVersionResolved: true, Concurrency: 1, LastActiveAt: &now},
		2: {ID: 2, Email: "customer@example.test", Role: service.RoleUser, Status: service.StatusActive, TokenVersion: 2, TokenVersionResolved: true, Concurrency: 1, LastActiveAt: &now},
		9: {ID: 9, Email: "other@example.test", Role: service.RoleUser, Status: service.StatusActive, TokenVersion: 2, TokenVersionResolved: true, Concurrency: 1, LastActiveAt: &now}}}
	userSvc := service.NewUserService(users, nil, nil, nil)
	tokens := map[int64]string{}
	for id, u := range users.users {
		tokens[id], err = auth.GenerateToken(ctx, u)
		require.NoError(t, err)
	}
	router := gin.New()
	customer := router.Group("/api/v1/user", gin.HandlerFunc(middleware.NewJWTAuthMiddleware(auth, userSvc, nil, nil)))
	customer.GET("/authorized-accounts/usage", h.GetAuthorizedAccountsUsage)
	admin := router.Group("/api/v1/admin", gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, userSvc, nil, nil)))
	admin.GET("/users/:id/authorized-accounts/usage", h.GetAdminHostingUser)
	request := func(path, token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil).WithContext(ctx)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	customerPath := "/api/v1/user/authorized-accounts/usage?user_id=9"
	adminPath := "/api/v1/admin/users/2/authorized-accounts/usage"
	for _, path := range []string{customerPath, adminPath} {
		w := request(path, "")
		require.Equal(t, 401, w.Code, w.Body.String())
	}
	w := request(adminPath, tokens[2])
	require.Equal(t, 403, w.Code, w.Body.String())
	w = request("/api/v1/user/authorized-accounts/usage?user_id=2", tokens[9])
	require.Equal(t, 200, w.Code, w.Body.String())
	var other struct {
		Data service.AuthorizedAccountsUsageProjection `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &other))
	require.Empty(t, other.Data.Accounts)
	read := func() (*fulfillment.Projection, *fulfillment.Projection) {
		t.Helper()
		w := request(customerPath, tokens[2])
		require.Equal(t, 200, w.Code, w.Body.String())
		var c struct {
			Data service.AuthorizedAccountsUsageProjection `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &c))
		require.Len(t, c.Data.Accounts, 1)
		require.NotNil(t, c.Data.Accounts[0].Fulfillment)
		if path := os.Getenv("FULFILLMENT_HTTP_EVIDENCE_DIR"); path != "" {
			require.NoError(t, os.WriteFile(filepath.Join(path, "customer."+c.Data.Accounts[0].FulfillmentLifecycle.Status+".json"), w.Body.Bytes(), 0644))
		}
		w = request(adminPath, tokens[1])
		require.Equal(t, 200, w.Code, w.Body.String())
		var a struct {
			Data service.AdminHostingUserDetail `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))
		require.EqualValues(t, 2, a.Data.ID)
		require.Len(t, a.Data.Accounts, 1)
		require.Equal(t, c.Data.Accounts[0].Fulfillment, a.Data.Accounts[0].Fulfillment)
		require.Equal(t, c.Data.Accounts[0].FulfillmentLifecycle, a.Data.Accounts[0].FulfillmentLifecycle)
		if path := os.Getenv("FULFILLMENT_HTTP_EVIDENCE_DIR"); path != "" {
			require.NoError(t, os.WriteFile(filepath.Join(path, "admin."+a.Data.Accounts[0].FulfillmentLifecycle.Status+".json"), w.Body.Bytes(), 0644))
		}
		return c.Data.Accounts[0].Fulfillment, a.Data.Accounts[0].Fulfillment
	}
	pending, _ := read()
	require.Equal(t, "pending", pending.Coverage)
	require.Nil(t, pending.ActualCostUSD)
	require.Nil(t, pending.Utilization)
	highwater := int64(0)
	approval := fulfillment.InitializationApproval{Identity: fulfillment.Identity{UserID: 2, SubscriptionID: 20, GroupID: 10}, CycleStart: start, CycleEnd: end, Highwater: &highwater, RunID: runID, DrainReference: "fixture:stopped-drained", OpeningReference: "fixture:independent-retention-zero", CycleReference: "fixture:certified-cycle", OpeningActual: "0", Cards: map[int64]string{41: "fixture:certified-card"}}
	require.NoError(t, fulfillment.InitializeVerified(ctx, db, approval))
	complete, _ := read()
	require.Equal(t, "fulfillment.v1", complete.SchemaVersion)
	require.Equal(t, "complete", complete.Coverage)
	require.NotNil(t, complete.ActualCostUSD)
	require.Zero(t, *complete.ActualCostUSD)
	require.EqualValues(t, 2, complete.UserID)
	// Equal aggregates cannot conceal a newly missing source, even with zero cost.
	exec(`INSERT INTO usage_logs VALUES(1,2,10,20,7,'missing',41,$1,0,0)`, start.Add(time.Hour))
	drift, _ := read()
	require.Equal(t, "pending", drift.Coverage)
	require.Nil(t, drift.ActualCostUSD)

	// Explicit pre-window proof is independently versioned and never changes
	// fulfillment.v1 status/coverage or initializes a shared admission state.
	exec(`DELETE FROM usage_logs; DELETE FROM fulfillment_v1.shared_state; DELETE FROM fulfillment_v1.cycles`)
	for _, status := range []string{"not_started", "ready"} {
		exec(`UPDATE fulfillment_v1.cards SET evidence=evidence || jsonb_build_object('lifecycle',jsonb_build_object('version','1','status',$1::text,'reference','fixture:operator-certified','observed_at',$2::timestamptz))`, status, time.Now().Add(-time.Second))
		p, _ := read()
		require.Equal(t, "pending", p.Status)
		require.Nil(t, p.ActualCostUSD)
		w := request(customerPath, tokens[2])
		var value struct {
			Data service.AuthorizedAccountsUsageProjection `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &value))
		require.Equal(t, status, value.Data.Accounts[0].FulfillmentLifecycle.Status)
	}
	exec(`UPDATE fulfillment_v1.cards SET evidence=evidence-'lifecycle'`)
	read()
	w = request(customerPath, tokens[2])
	var value struct {
		Data service.AuthorizedAccountsUsageProjection `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &value))
	require.Equal(t, "unknown", value.Data.Accounts[0].FulfillmentLifecycle.Status)
}
