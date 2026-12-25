package handler

import (
	"errors"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const t3UsageLimitsSchemaVersion = 1

type t3UsageLimitsResponse struct {
	Version  int                           `json:"version"`
	Accounts []hosting.T3UsageLimitAccount `json:"accounts"`
}

// T3UsageLimits returns the pure-hosting read-only Usage -> Limits payload for T3 Code.
// GET /v1/t3/usage-limits
func (h *GatewayHandler) T3UsageLimits(c *gin.Context) {
	c.Header("Cache-Control", "no-store")

	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	// Fail closed when GroupID is set but Group metadata failed to hydrate.
	if apiKey.GroupID != nil && apiKey.Group == nil {
		h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "Service temporarily unavailable")
		return
	}
	// Non-hosting groups (subscription, standard, unassigned) return empty accounts.
	if apiKey.Group == nil || !apiKey.Group.IsHostingType() {
		c.JSON(http.StatusOK, t3UsageLimitsResponse{
			Version:  t3UsageLimitsSchemaVersion,
			Accounts: []hosting.T3UsageLimitAccount{},
		})
		return
	}
	if h.gatewayService == nil {
		h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "Service temporarily unavailable")
		return
	}

	accounts, err := h.gatewayService.ReadHostingT3UsageLimits(c.Request.Context(), apiKey.UserID, time.Now().UTC())
	if err != nil {
		if errors.Is(err, service.ErrHostingUnavailable) {
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "Service temporarily unavailable")
			return
		}
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "Unable to load usage limits")
		return
	}
	if accounts == nil {
		accounts = []hosting.T3UsageLimitAccount{}
	}
	c.JSON(http.StatusOK, t3UsageLimitsResponse{
		Version:  t3UsageLimitsSchemaVersion,
		Accounts: accounts,
	})
}
