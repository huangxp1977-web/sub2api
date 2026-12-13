package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) ClaudeSupplyStatus(s *service.SettingService) gin.HandlerFunc {
	return func(c *gin.Context) { h.claudeSupplyAccess(c, s, false) }
}

func (h *AccountHandler) RebindClaudeSupply(s *service.SettingService) gin.HandlerFunc {
	return func(c *gin.Context) { h.claudeSupplyAccess(c, s, true) }
}

func (h *AccountHandler) claudeSupplyAccess(c *gin.Context, s *service.SettingService, write bool) {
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
	var body struct {
		Revision            int64  `json:"revision"`
		ReviewVersion       string `json:"review_version"`
		ConfirmSharedSupply bool   `json:"confirm_shared_supply"`
	}
	if write {
		d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 512))
		d.DisallowUnknownFields()
		if d.Decode(&body) != nil || body.Revision <= 0 || len(body.ReviewVersion) != 64 || !body.ConfirmSharedSupply || d.Decode(new(any)) != io.EOF {
			response.BadRequest(c, "Review the current account and explicitly confirm its use in the shared supply pool")
			return
		}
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
	if write {
		middleware.SetAuditExtra(c, map[string]any{"account_id": id, "supply_revision_before": body.Revision})
		if err = s.RebindClaudeSupply(ctx, a, body.Revision, body.ReviewVersion, actor.UserID); err != nil {
			response.ErrorFrom(c, err)
			return
		}
		a, err = h.adminService.GetAccount(ctx, id)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
	}
	st, err := s.ClaudeSupplyStatus(ctx, a)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if write && !st.BindingCurrent {
		response.Error(c, http.StatusConflict, "Account changed; reload supply status")
		return
	}
	if write {
		middleware.SetAuditExtra(c, map[string]any{"supply_revision_after": st.Revision})
	}
	response.Success(c, st)
}
