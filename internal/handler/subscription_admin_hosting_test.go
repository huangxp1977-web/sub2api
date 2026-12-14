package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// These handlers are admin route targets, not wrappers that impersonate a user.
// A nil service makes validation-before-database-access observable.
func TestAdminHostingRejectsMalformedListQueryBeforeService(t *testing.T) {
	for _, query := range []string{
		"page=", "page=0", "page=-1", "page=abc", "page=1.5", "page=%201", "page=%2B1",
		"page=9223372036854775808", "page=1000001", "page=1&page=2",
		"page_size=", "page_size=0", "page_size=-1", "page_size=abc", "page_size=1.5",
		"page_size=9223372036854775808", "page_size=20&page_size=30",
	} {
		t.Run(query, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/api/v1/admin/users/hosting?"+query, nil)
			(&SubscriptionHandler{}).ListAdminHostingUsers(c)
			require.Equal(t, 400, w.Code, w.Body.String())
		})
	}
}

func TestAdminHostingRejectsMalformedDetailIDBeforeService(t *testing.T) {
	for _, id := range []string{"", "abc", "0", "-1", "+1", " 1", "1.5", "9223372036854775808"} {
		t.Run(id, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/api/v1/admin/users/invalid/authorized-accounts/usage", nil)
			c.Params = gin.Params{{Key: "id", Value: id}}
			(&SubscriptionHandler{}).GetAdminHostingUser(c)
			require.Equal(t, 400, w.Code, w.Body.String())
		})
	}
}
