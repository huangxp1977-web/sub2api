package admin

import (
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// HostingHandler handles audited admin operations for hosting cards, policies,
// pending attribution resolution, and in-place subscription -> hosting conversion.
type HostingHandler struct {
	adminService service.AdminService
}

// NewHostingHandler creates a new admin hosting handler.
func NewHostingHandler(adminService service.AdminService) *HostingHandler {
	return &HostingHandler{adminService: adminService}
}

type issueHostingCardRequest struct {
	UserID          int64     `json:"user_id" binding:"required,gt=0"`
	EffectiveAt     time.Time `json:"effective_at" binding:"required"`
	EvidenceRef     string    `json:"evidence_ref"`
	PlanCode        string    `json:"plan_code"`
	SetCurrent      bool      `json:"set_current"`
	BoundAccountID  *int64    `json:"bound_account_id"`
	Mode            string    `json:"mode"`
	PlaceholderName string    `json:"placeholder_name"`
}

type publishHostingPolicyRequest struct {
	PlanCode      string     `json:"plan_code"`
	Capacity5hUSD float64    `json:"capacity_5h_usd" binding:"required"`
	Capacity7dUSD float64    `json:"capacity_7d_usd" binding:"required"`
	EffectiveAt   *time.Time `json:"effective_at"`
	EvidenceRef   string     `json:"evidence_ref" binding:"required"`
}

type resolveHostingAttributionRequest struct {
	CardID      int64  `json:"card_id" binding:"required,gt=0"`
	EvidenceRef string `json:"evidence_ref" binding:"required"`
}

type convertGroupToHostingRequest struct {
	UserID int64 `json:"user_id" binding:"required,gt=0"`
}

// IssueCard handles POST /api/v1/admin/hosting/cards.
func (h *HostingHandler) IssueCard(c *gin.Context) {
	var req issueHostingCardRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	card, err := h.adminService.IssueHostingCard(c.Request.Context(), service.IssueHostingCardInput{
		UserID:          req.UserID,
		EffectiveAt:     req.EffectiveAt,
		EvidenceRef:     req.EvidenceRef,
		PlanCode:        req.PlanCode,
		SetCurrent:      req.SetCurrent,
		BoundAccountID:  req.BoundAccountID,
		Mode:            req.Mode,
		PlaceholderName: req.PlaceholderName,
		ActorAdminID:    getAdminIDFromContext(c),
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, card)
}

// ListCards handles GET /api/v1/admin/hosting/cards?user_id=<id>.
func (h *HostingHandler) ListCards(c *gin.Context) {
	userID, err := strconv.ParseInt(strings.TrimSpace(c.Query("user_id")), 10, 64)
	if err != nil || userID <= 0 {
		response.BadRequest(c, "Invalid user_id")
		return
	}
	cards, err := h.adminService.ListHostingCards(c.Request.Context(), userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	var currentCardID *int64
	for i := range cards {
		if cards[i].Card.IsCurrent {
			id := cards[i].Card.CardID
			currentCardID = &id
			break
		}
	}
	response.Success(c, gin.H{
		"user_id":         userID,
		"current_card_id": currentCardID,
		"cards":           cards,
	})
}

// PublishPolicy handles POST /api/v1/admin/hosting/policies.
func (h *HostingHandler) PublishPolicy(c *gin.Context) {
	var req publishHostingPolicyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if strings.TrimSpace(req.EvidenceRef) == "" {
		response.BadRequest(c, "evidence_ref is required")
		return
	}
	var effectiveAt time.Time
	if req.EffectiveAt != nil {
		effectiveAt = *req.EffectiveAt
	}
	version, err := h.adminService.PublishHostingPolicy(c.Request.Context(), service.PublishHostingPolicyInput{
		PlanCode:      req.PlanCode,
		Capacity5hUSD: req.Capacity5hUSD,
		Capacity7dUSD: req.Capacity7dUSD,
		EffectiveAt:   effectiveAt,
		PublishedBy:   c.GetString(middleware.ContextKeyAuthEmail),
		EvidenceRef:   req.EvidenceRef,
		ActorAdminID:  getAdminIDFromContext(c),
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, version)
}

// ListPolicies handles GET /api/v1/admin/hosting/policies.
func (h *HostingHandler) ListPolicies(c *gin.Context) {
	versions, err := h.adminService.ListHostingPolicies(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, versions)
}

// ResolvePendingAttribution handles POST /api/v1/admin/hosting/attributions/:usage_log_id/resolve.
func (h *HostingHandler) ResolvePendingAttribution(c *gin.Context) {
	usageLogID, err := strconv.ParseInt(c.Param("usage_log_id"), 10, 64)
	if err != nil || usageLogID <= 0 {
		response.BadRequest(c, "Invalid usage_log_id")
		return
	}
	var req resolveHostingAttributionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if strings.TrimSpace(req.EvidenceRef) == "" {
		response.BadRequest(c, "evidence_ref is required")
		return
	}
	res, err := h.adminService.ResolveHostingPendingAttribution(c.Request.Context(), service.ResolveHostingAttributionInput{
		UsageLogID:   usageLogID,
		CardID:       req.CardID,
		EvidenceRef:  req.EvidenceRef,
		ActorAdminID: getAdminIDFromContext(c),
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// ConvertGroupToHosting handles POST /api/v1/admin/groups/:id/convert-to-hosting.
func (h *HostingHandler) ConvertGroupToHosting(c *gin.Context) {
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || groupID <= 0 {
		response.BadRequest(c, "Invalid group ID")
		return
	}
	var req convertGroupToHostingRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	res, err := h.adminService.ConvertGroupToHosting(c.Request.Context(), groupID, service.ConvertGroupToHostingInput{
		UserID:       req.UserID,
		ActorAdminID: getAdminIDFromContext(c),
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{
		"group":                  dto.GroupFromServiceAdmin(res.Group),
		"user_id":                res.UserID,
		"subscription_preserved": res.SubscriptionPreserved,
	})
}

// Overview handles GET /api/v1/admin/hosting/overview?page=1&page_size=20&search=&include_expired=false.
func (h *HostingHandler) Overview(c *gin.Context) {
	page := 1
	if raw := strings.TrimSpace(c.Query("page")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			page = parsed
		}
	}
	pageSize := 20
	if raw := strings.TrimSpace(c.Query("page_size")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			pageSize = parsed
		}
	}
	search := strings.TrimSpace(c.Query("search"))
	rawIncludeExpired := strings.ToLower(strings.TrimSpace(c.Query("include_expired")))
	includeExpired := rawIncludeExpired == "true" || rawIncludeExpired == "1"
	res, err := h.adminService.ListHostingOverview(c.Request.Context(), page, pageSize, search, includeExpired)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// GetUserDetail handles GET /api/v1/admin/hosting/users/:user_id/detail.
func (h *HostingHandler) GetUserDetail(c *gin.Context) {
	userID, err := strconv.ParseInt(strings.TrimSpace(c.Param("user_id")), 10, 64)
	if err != nil || userID <= 0 {
		response.BadRequest(c, "Invalid user_id")
		return
	}
	res, err := h.adminService.GetHostingUserDetail(c.Request.Context(), userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// PreviewCalibration handles GET /api/v1/admin/hosting/calibration/preview?lookback_days=14&min_samples=3.
func (h *HostingHandler) PreviewCalibration(c *gin.Context) {
	input := hosting.CalibrationInput{Now: time.Now().UTC()}
	if raw := strings.TrimSpace(c.Query("lookback_days")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			input.LookbackDays = v
		}
	}
	if raw := strings.TrimSpace(c.Query("min_samples")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			input.MinSamples = v
		}
	}
	if raw := strings.TrimSpace(c.Query("min_delta")); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v > 0 && v < 1 {
			input.MinUtilizationDelta = v
		}
	}
	recs, err := h.adminService.PreviewHostingCalibration(c.Request.Context(), input)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"recommendations": recs})
}
