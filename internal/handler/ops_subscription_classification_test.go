package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsErrorLoggerMiddleware_Subscription403UsesLocalType(t *testing.T) {
	for _, tc := range []struct {
		name, phase, typ, source string
		local, limited           bool
	}{
		{"marked local", "request", "subscription_error", "client_request", true, true},
		{"upstream lookalike", "upstream", "api_error", "upstream_http", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupOpsErrorLogTestQueue(t, 2)
			gin.SetMode(gin.TestMode)
			ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			router := gin.New()
			router.Use(OpsErrorLoggerMiddleware(ops))
			router.GET("/v1/models", func(c *gin.Context) {
				if tc.local {
					service.SetOpsLocalErrorType(c, "subscription_error", "SUBSCRIPTION_NOT_FOUND")
				} else {
					service.SetOpsUpstreamError(c, http.StatusForbidden, "upstream rejected request", "")
				}
				c.JSON(http.StatusForbidden, gin.H{"code": "SUBSCRIPTION_NOT_FOUND", "message": "No active subscription found for this group"})
			})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
			require.Equal(t, http.StatusForbidden, w.Code)
			require.Equal(t, int64(1), OpsErrorLogQueueLength())
			job := <-opsErrorLogQueue
			require.Equal(t, tc.phase, job.entry.ErrorPhase)
			require.Equal(t, tc.typ, job.entry.ErrorType)
			require.Equal(t, tc.source, job.entry.ErrorSource)
			if tc.local {
				require.Equal(t, tc.limited, job.entry.IsBusinessLimited)
				require.Equal(t, "quota", service.MapUserErrorCategory(job.entry.ErrorPhase, job.entry.ErrorType))
				_, types := service.CategoryToFilter("quota")
				require.ElementsMatch(t, []string{"billing_error", "subscription_error"}, types)
			}
		})
	}
}
