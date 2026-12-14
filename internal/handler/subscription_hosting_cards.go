package handler

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// GetMyHostingCards reads cards for the authenticated user only.
func (h *SubscriptionHandler) GetMyHostingCards(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not found in context")
		return
	}
	h.respondHostingCards(c, subject.UserID)
}

// AdminGetUserHostingCards requires a JWT-authenticated administrator even
// though the admin route group also supports API key authentication.
func (h *SubscriptionHandler) AdminGetUserHostingCards(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not found in context")
		return
	}
	role, ok := middleware.GetUserRoleFromContext(c)
	if !ok || role != service.RoleAdmin || c.GetString("auth_method") != service.AuditAuthMethodJWT {
		response.Error(c, 403, "Admin JWT required")
		return
	}

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid user id")
		return
	}
	h.respondHostingCards(c, id)
}

func (h *SubscriptionHandler) respondHostingCards(c *gin.Context, userID int64) {
	view, err := h.subscriptionService.ListHostingCards(c.Request.Context(), userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, view)
}
