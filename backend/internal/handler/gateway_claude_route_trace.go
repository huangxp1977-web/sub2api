package handler

import (
	"errors"
	"regexp"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// A request-local observation only: never used for eligibility, forwarding or billing.
type claudeRouteTrace struct {
	route, reason, upstreamModel string

	accountID int64
}

var claudeRouteModelSlug = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}$`)

func (t *claudeRouteTrace) note(route, reason string) {
	if t != nil {
		t.route, t.reason = route, reason
	}
}

func (t *claudeRouteTrace) skip(reason string) {
	if t == nil || t.reason == "supply_confirmed_empty" {
		return
	}
	t.note("ordinary", reason)
}

func (t *claudeRouteTrace) observeForward(model string) {
	if t != nil {
		t.upstreamModel = model
	}
}

func (t *claudeRouteTrace) observeSupply(result service.ClaudeSupplyResult, err error) {
	if t == nil {
		return
	}
	t.accountID = result.AccountID
	if result.Attempted {
		t.observeForward(result.ActualModel)
	}
	switch {
	case result.Attempted && err == nil:
		t.reason = "supply_dispatch_completed"
	case result.Attempted:
		t.reason = "supply_attempt_failed"
	case errors.Is(err, service.ErrClaudeSupplyConfirmedEmpty):
		t.reason = "supply_empty_without_handback"
	case errors.Is(err, service.ErrClaudeSupplyCustomerDenied):
		t.reason = "supply_customer_denied"
	default:
		t.reason = "supply_not_dispatched"
	}
}

func (t *claudeRouteTrace) log(c *gin.Context, log *zap.Logger, requestedModel string) {
	accountID, model := t.accountID, t.upstreamModel
	if t.route == "ordinary" {
		accountID = c.GetInt64(opsAccountIDKey)
		if model == "" {
			model = c.GetString(service.OpsUpstreamModelKey)
		}
	}
	fields := []zap.Field{
		zap.String("route", t.route), zap.String("reason_code", t.reason),
		zap.String("requested_model", requestedModel), zap.Int("status_code", c.Writer.Status()),
	}

	if accountID > 0 {
		fields = append(fields, zap.Int64("account_id", accountID))
	}
	if claudeRouteModelSlug.MatchString(model) {
		fields = append(fields, zap.String("upstream_model", model))
	}
	log.Info("gateway.claude_route_decision", fields...)
}
