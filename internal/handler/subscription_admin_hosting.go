package handler

import (
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

func adminHostingPositiveInteger(raw string) (int64, bool) {
	if raw == "" || strings.IndexFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) != -1 {
		return 0, false
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	return value, err == nil && value > 0
}

func (h *SubscriptionHandler) ListAdminHostingUsers(c *gin.Context) {
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		response.BadRequest(c, "Invalid query")
		return
	}
	page, pageSize := int64(1), int64(20)
	for _, param := range []struct {
		name   string
		target *int64
	}{{"page", &page}, {"page_size", &pageSize}} {
		if values, present := query[param.name]; present {
			if len(values) != 1 {
				response.BadRequest(c, "Invalid "+param.name)
				return
			}
			value, valid := adminHostingPositiveInteger(values[0])
			if !valid {
				response.BadRequest(c, "Invalid "+param.name)
				return
			}
			*param.target = value
		}
	}
	if page > 1000000 {
		response.BadRequest(c, "Invalid page")
		return
	}
	if pageSize > 50 {
		pageSize = 50
	}
	result, err := h.subscriptionService.ListAdminHostingUsers(c.Request.Context(), query.Get("search"), int(page), int(pageSize))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *SubscriptionHandler) GetAdminHostingUser(c *gin.Context) {
	id, valid := adminHostingPositiveInteger(c.Param("id"))
	if !valid {
		response.BadRequest(c, "Invalid user id")
		return
	}
	result, err := h.subscriptionService.GetAdminHostingUser(c.Request.Context(), id)
	if errors.Is(err, service.ErrUserNotFound) {
		response.NotFound(c, "User not found")
		return
	}
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}
