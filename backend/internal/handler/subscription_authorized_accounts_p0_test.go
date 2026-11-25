package handler

import (
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"testing"
)

func TestAuthorizedUsageRejectsInvalidAccountID(t *testing.T) {
	for _, id := range []string{"abc", "0", "-1", "1.5", "9223372036854775808", "%20"} {
		t.Run(id, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/api/v1/user/authorized-accounts/usage?account_id="+id, nil)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})
			(&SubscriptionHandler{}).GetAuthorizedAccountsUsage(c)
			require.Equal(t, 400, w.Code)
		})
	}
}
func TestAuthorizedUsageRequiresAuthentication(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/api/v1/user/authorized-accounts/usage", nil)
	(&SubscriptionHandler{}).GetAuthorizedAccountsUsage(c)
	require.Equal(t, 401, w.Code)
}
