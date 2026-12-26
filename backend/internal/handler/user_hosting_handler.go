package handler

import (
	"errors"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// UserHostingHandler exposes read-only hosting card views for the authenticated customer.
type UserHostingHandler struct {
	userHostingService *service.UserHostingService
}

// NewUserHostingHandler constructs a UserHostingHandler.
func NewUserHostingHandler(userHostingService *service.UserHostingService) *UserHostingHandler {
	return &UserHostingHandler{userHostingService: userHostingService}
}

// GetMyCards handles GET /api/v1/user/hosting/cards.
// Strictly isolated by JWT AuthSubject.UserID; ignores any user/group query params.
func (h *UserHostingHandler) GetMyCards(c *gin.Context) {
	c.Header("Cache-Control", "no-store")

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not found in context")
		return
	}
	if h == nil || h.userHostingService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Service temporarily unavailable")
		return
	}

	cards, err := h.userHostingService.ListMyCards(c.Request.Context(), subject.UserID)
	if err != nil {
		if errors.Is(err, service.ErrHostingUnavailable) {
			response.Error(c, http.StatusServiceUnavailable, "Service temporarily unavailable")
			return
		}
		logger.FromContext(c.Request.Context()).Error("user hosting cards read failed",
			zap.Int64("user_id", subject.UserID),
			zap.Error(err),
		)
		response.Error(c, http.StatusInternalServerError, "Unable to load hosting cards")
		return
	}
	if cards == nil {
		cards = []hosting.PortalCard{}
	}
	response.Success(c, gin.H{"cards": cards})
}
