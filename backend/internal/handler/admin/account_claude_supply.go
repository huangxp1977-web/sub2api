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
	return func(c *gin.Context) { h.claudeSupplyAccess(c, s, "read") }
}

func (h *AccountHandler) RebindClaudeSupply(s *service.SettingService) gin.HandlerFunc {
	return func(c *gin.Context) { h.claudeSupplyAccess(c, s, "rebind") }
}

func (h *AccountHandler) SetClaudeSupplyEnabled(s *service.SettingService) gin.HandlerFunc {
	return func(c *gin.Context) { h.claudeSupplyAccess(c, s, "state") }
}

func (h *AccountHandler) claudeSupplyAccess(c *gin.Context, s *service.SettingService, operation string) {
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
	var state struct {
		Revision            *int64 `json:"revision"`
		Enabled             *bool  `json:"enabled"`
		ReviewVersion       string `json:"review_version"`
		ConfirmSharedSupply bool   `json:"confirm_shared_supply"`
	}
	if operation != "read" {
		d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 512))
		d.DisallowUnknownFields()
		if operation == "rebind" {
			if d.Decode(&body) != nil || body.Revision <= 0 || len(body.ReviewVersion) != 64 || !body.ConfirmSharedSupply || d.Decode(new(any)) != io.EOF {
				response.BadRequest(c, "Review the current account and explicitly confirm its use in the shared supply pool")
				return
			}
		} else if d.Decode(&state) != nil || state.Revision == nil || *state.Revision < 0 || state.Enabled == nil ||
			(*state.Enabled && (len(state.ReviewVersion) != 64 || !state.ConfirmSharedSupply)) || d.Decode(new(any)) != io.EOF {
			response.BadRequest(c, "Specify the current revision and explicitly confirm any enablement")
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
	if operation != "read" {
		if operation == "rebind" {
			middleware.SetAuditExtra(c, map[string]any{"account_id": id, "supply_revision_before": body.Revision})
			err = s.RebindClaudeSupply(ctx, a, body.Revision, body.ReviewVersion, actor.UserID)
		} else {
			middleware.SetAuditExtra(c, map[string]any{"account_id": id, "supply_revision_before": *state.Revision, "enabled": *state.Enabled})
			err = s.SetClaudeSupplyEnabled(ctx, a, *state.Revision, *state.Enabled, state.ReviewVersion, actor.UserID)
		}
		if err != nil {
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
	if (operation == "rebind" && !st.BindingCurrent) ||
		(operation == "state" && (*state.Enabled != (st.State == "enabled") || (*state.Enabled && !st.BindingCurrent))) {
		response.Error(c, http.StatusConflict, "Account or supply state changed; reload supply status")
		return
	}
	if operation != "read" {
		middleware.SetAuditExtra(c, map[string]any{"supply_revision_after": st.Revision})
	}
	response.Success(c, st)
}
