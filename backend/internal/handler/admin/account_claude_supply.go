package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"net/http"
	"strconv"
)

func (h *AccountHandler) ClaudeSupplyStatus(s *service.SettingService) gin.HandlerFunc {
	return func(c *gin.Context) {
		actor, ok := middleware.GetAuthSubjectFromContext(c)
		role, _ := middleware.GetUserRoleFromContext(c)
		if !ok || actor.UserID <= 0 || role != service.RoleAdmin || c.GetString("auth_method") != service.AuditAuthMethodJWT {
			response.Error(c, http.StatusForbidden, "Administrator session required")
			return
		}
		id, err := strconv.ParseInt(c.Param("id"), 10, 64)
		if err != nil || id <= 0 {
			response.BadRequest(c, "Invalid account id")
			return
		}
		if s == nil || h == nil || h.adminService == nil {
			response.Error(c, http.StatusServiceUnavailable, "Supply management unavailable")
			return
		}
		ctx := c.Request.Context()
		a, err := h.adminService.GetAccount(ctx, id)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		if a == nil || a.ID != id {
			response.Error(c, http.StatusNotFound, "Account not found")
			return
		}
		st, err := s.ClaudeSupplyStatus(ctx, a)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		response.Success(c, st)
	}
}
