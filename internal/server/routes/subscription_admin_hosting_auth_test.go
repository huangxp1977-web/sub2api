//go:build unit

package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminHostingProductionUserRouteRegistration(t *testing.T) {
	router := gin.New()
	h := &handler.Handlers{
		Subscription: handler.NewSubscriptionHandler(nil),
		Admin:        &handler.AdminHandlers{},
	}
	// Exercise the production registration helper, not a copy of its route paths.
	registerUserManagementRoutes(router.Group("/api/v1/admin"), h)
	want := map[string]string{
		"/api/v1/admin/users/hosting":                       "ListAdminHostingUsers",
		"/api/v1/admin/users/:id/authorized-accounts/usage": "GetAdminHostingUser",
	}
	for _, route := range router.Routes() {
		if target, ok := want[route.Path]; ok && route.Method == http.MethodGet {
			require.Contains(t, route.Handler, target)
			delete(want, route.Path)
		}
	}
	require.Empty(t, want, "production hosting GET routes must be registered")
	// Validation runs in the actual targets before the deliberately nil service.
	for _, path := range []string{
		"/api/v1/admin/users/hosting?page=0",
		"/api/v1/admin/users/bad/authorized-accounts/usage",
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
}
