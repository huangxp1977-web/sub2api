package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUsageUnrestricted_HostingDoesNotReturnBalanceOrSubscription(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/usage", nil)

	// userService is nil: if hosting fell through to balance mode it would panic.
	handler := &GatewayHandler{}
	handler.usageUnrestricted(
		c,
		context.Background(),
		&service.APIKey{Group: &service.Group{
			ID:               77,
			Name:             "Hosting Plan",
			SubscriptionType: service.SubscriptionTypeHosting,
		}},
		middleware.AuthSubject{UserID: 99},
		gin.H{"total_requests": 3},
		nil,
		nil,
	)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Equal(t, "unrestricted", body["mode"])
	require.Equal(t, true, body["isValid"])
	require.Equal(t, "Hosting Plan", body["planName"])
	require.NotContains(t, body, "balance")
	require.NotContains(t, body, "remaining")
	require.NotContains(t, body, "subscription")
}
