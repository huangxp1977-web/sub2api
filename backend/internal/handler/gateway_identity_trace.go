package handler

import (
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// identityIntakeTrace only observes identity admission and dispatch. Ordinary
// execution after handback is joined via the existing client request ID.
type identityIntakeTrace struct {
	reason, supply        string
	attempted, handedBack bool
	platform, model       string
	accountID             int64
	classification        service.IdentityClassificationObservation
}

func (t *identityIntakeTrace) observeSupply(result service.ClaudeSupplyResult, err error) {
	if t == nil {
		return
	}
	t.attempted = result.Attempted
	switch {
	case result.Attempted:
		// Confirm separately, only at a validated terminal response.
		t.supply = "attempt_outcome_unknown"
	case errors.Is(err, service.ErrClaudeSupplyConfirmedEmpty):
		t.supply = "confirmed_empty"
	case errors.Is(err, service.ErrClaudeSupplyCustomerDenied):
		t.supply = "pre_send_denied"
	default:
		t.supply = "supply_unknown"
	}
}

func (t *identityIntakeTrace) confirm(result service.ClaudeSupplyResult) {
	if t == nil || !t.attempted {
		return
	}
	t.supply = "execution_confirmed"
	t.platform, t.model, t.accountID = result.Platform, result.ActualModel, result.AccountID
}

func (t *identityIntakeTrace) log(c *gin.Context) {
	ctx := c.Request.Context()
	id, _ := ctx.Value(ctxkey.ClientRequestID).(string)
	terminal := "not_observed"
	if t.supply == "execution_confirmed" {
		terminal = "confirmed"
	}
	fields := []zap.Field{
		zap.String("client_request_id", id),
		zap.String("identity_reason", t.reason),
		zap.String("supply_outcome", t.supply),
		zap.Bool("send_attempted", t.attempted),
		zap.Bool("handed_back", t.handedBack),
		zap.String("response_terminal", terminal),
	}
	if t.classification.Attempted {
		fields = append(fields, zap.Int64("classification_duration_ns", t.classification.Duration.Nanoseconds()), zap.String("classification_cost", "unknown"))
		if t.classification.Codex {
			fields = append(fields, zap.Bool("classification_timed_out", t.classification.TimedOut),
				zap.Bool("classification_valid_codex_terminal", t.classification.ValidCodexTerminal))
			if t.classification.HTTPStatus != 0 {
				fields = append(fields, zap.Int("classification_http_status", t.classification.HTTPStatus))
			}
			if t.classification.FirstByte > 0 {
				fields = append(fields, zap.Int64("classification_first_byte_ns", t.classification.FirstByte.Nanoseconds()))
			}
		}
		if usage := t.classification.Usage; usage != nil {
			fields = append(fields, zap.String("classification_usage", "reported"),
				zap.Int("classification_input_tokens", *usage.InputTokens), zap.Int("classification_output_tokens", *usage.OutputTokens))
			if usage.CacheCreationInputTokens != nil {
				fields = append(fields, zap.Int("classification_cache_creation_input_tokens", *usage.CacheCreationInputTokens))
			}
			if usage.CacheReadInputTokens != nil {
				fields = append(fields, zap.Int("classification_cache_read_input_tokens", *usage.CacheReadInputTokens))
			}
		} else {
			fields = append(fields, zap.String("classification_usage", "unknown"))
		}
	}
	if t.supply == "execution_confirmed" {
		fields = append(fields, zap.Int64("executed_account_id", t.accountID))
		if t.platform == service.PlatformAnthropic || t.platform == service.PlatformAntigravity {
			fields = append(fields, zap.String("executed_platform", t.platform))
		}
		if claudeRouteModelSlug.MatchString(t.model) {
			fields = append(fields, zap.String("executed_model", t.model))
		}
	}
	logger.FromContext(ctx).Info("gateway.identity_intake_decision", fields...)
}
