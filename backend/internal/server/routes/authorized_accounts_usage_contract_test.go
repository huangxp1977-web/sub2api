//go:build unit

package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAuthorizedAccountsUsageRegisteredContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, path string
		loggedIn   bool
		status     int
	}{
		{"usage", "/api/v1/user/authorized-accounts/usage", true, 200},
		{"alias", "/api/v1/user/authorized-accounts", true, 200},
		{"unauthenticated", "/api/v1/user/authorized-accounts/usage", false, 401},
		{"invalid_account", "/api/v1/user/authorized-accounts/usage?account_id=0", true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, dbMock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			serviceLayer := service.NewSubscriptionService(nil, nil, nil, dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db))), nil)
			t.Cleanup(serviceLayer.Stop)
			if tc.status == 200 {
				dbMock.ExpectQuery(`(?is)WITH\s`).WithArgs(int64(42), sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id"}))
			}
			router := gin.New()
			RegisterUserRoutes(router.Group("/api/v1"), &handler.Handlers{Subscription: handler.NewSubscriptionHandler(serviceLayer)},
				middleware.JWTAuthMiddleware(func(c *gin.Context) {
					if tc.loggedIn {
						c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
					}
					c.Next()
				}), func(c *gin.Context) { c.Next() }, nil, nil)
			result := httptest.NewRecorder()
			router.ServeHTTP(result, httptest.NewRequest(http.MethodGet, tc.path, nil))
			require.Equal(t, tc.status, result.Code, result.Body.String())
			require.NoError(t, dbMock.ExpectationsWereMet())
			if tc.status == 200 {
				require.Equal(t, "[]", gjson.Get(result.Body.String(), "data.accounts").Raw)
				require.Equal(t, "[]", gjson.Get(result.Body.String(), "data.subscription_summaries").Raw)
			}
		})
	}
}
