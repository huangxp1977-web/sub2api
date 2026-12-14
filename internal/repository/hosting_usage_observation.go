package repository

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *usageBillingRepository) ReadHostingRecordCard(ctx context.Context, scope hosting.RequestWindowScope, keyID, accountID int64) (hosting.RequestAdmission, hosting.RecordIdentityStatus, error) {
	if r == nil || r.db == nil {
		return hosting.RequestAdmission{}, "", errors.New("hosting: record card database unavailable")
	}
	return hosting.CaptureRecordCard(ctx, r.db, scope, keyID, accountID)
}

// ObserveOrdinaryCommittedHostingUsage requires the caller to have established a
// newly committed subscription charge. The native row identifies the usage for
// hosting, but is not itself evidence that billing committed.
func (r *usageBillingRepository) ObserveOrdinaryCommittedHostingUsage(ctx context.Context, cmd *service.UsageBillingCommand) {
	if ctx == nil || cmd == nil {
		return
	}
	scope, _, _, ok := service.HostingObservationForSettlement(ctx, cmd)
	if !ok {
		return
	}
	gap := func(reason string) {
		slog.Warn("hosting.usage_observation", "outcome", "write_gap", "stage", "native_usage_lookup", "reason", reason)
	}
	if dbent.TxFromContext(ctx) != nil {
		gap("active_transaction")
		return
	}
	if r == nil || r.db == nil {
		gap("database_unavailable")
		return
	}
	log := cmd.UsageLog
	if log.CreatedAt.IsZero() || cmd.RequestID == "" || cmd.RequestID != log.RequestID ||
		cmd.APIKeyID <= 0 || cmd.APIKeyID != log.APIKeyID || cmd.AccountID <= 0 || cmd.AccountID != log.AccountID ||
		cmd.BillingType != service.BillingTypeSubscription || log.BillingType != cmd.BillingType ||
		!(cmd.SubscriptionCost > 0) || cmd.BalanceCost != 0 ||
		service.QuantizeUsageBillingAmount(log.ActualCost) != cmd.SubscriptionCost {
		gap("source_mismatch")
		return
	}

	// Use the writer's unique (request_id, api_key_id) index. Bind the original
	// time.Time as timestamptz just as the writer does: lib/pq sends fractional
	// seconds and PostgreSQL converts them to microseconds. Truncating in Go or
	// accepting both neighboring microseconds could match a different attempt.
	lookupCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	var nativeUsageID int64
	err := r.db.QueryRowContext(lookupCtx, `
		SELECT id FROM usage_logs
		WHERE request_id = $1 AND api_key_id = $2
		  AND user_id = $3 AND subscription_id = $4 AND group_id = $5 AND account_id = $6
		  AND created_at = $7::timestamptz AND billing_type = $8
		  AND actual_cost = $9::numeric(20,10) AND model = $10`,
		cmd.RequestID, cmd.APIKeyID, scope.UserID, scope.SubscriptionID, scope.GroupID, cmd.AccountID,
		log.CreatedAt, log.BillingType, log.ActualCost, cmd.Model,
	).Scan(&nativeUsageID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && nativeUsageID <= 0) {
		gap("exact_native_usage_missing")
		return
	}
	if err != nil {
		gap("lookup_failed")
		return
	}
	r.observeCommittedHostingUsage(ctx, cmd, nativeUsageID)
}

func (r *usageBillingRepository) observeCommittedHostingUsage(ctx context.Context, cmd *service.UsageBillingCommand, nativeUsageID int64) {
	const event = "hosting.usage_observation"
	stage := "checkpoint"
	gap := func(reason string) {
		slog.Warn(event, "native_usage_id", nativeUsageID, "outcome", "write_gap", "stage", stage, "reason", reason)
	}
	defer func() {
		if recover() != nil {
			gap("panic")
		}
	}()
	scope, frozen, issue, ok := service.HostingObservationForSettlement(ctx, cmd)
	if !ok {
		return
	}
	// The request may have ended after billing. Use a fresh, shared budget
	// for both hosting transactions, including their SQL and cleanup.
	observeCtx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	if issue != "" {
		slog.Warn(event, "native_usage_id", nativeUsageID, "outcome", "unattributed", "stage", "pre_dispatch", "reason", string(issue))
		return
	}
	status, err := hosting.CheckpointNativeRecordUsage(observeCtx, r.db, scope, nativeUsageID, cmd.APIKeyID, cmd.AccountID, frozen)
	if err != nil {
		gap("checkpoint_failed")
		return
	}

	if status != hosting.RecordMatched {
		slog.Warn(event, "native_usage_id", nativeUsageID, "outcome", "unattributed", "stage", "settled_identity", "reason", string(status))
		return
	}

	stage = "recovery"
	result, err := hosting.RecoverSettledUsage(observeCtx, r.db, scope, nativeUsageID)
	if err != nil {
		switch {
		case errors.Is(err, hosting.ErrRecordIntentMissing):
			gap("recording_intent_missing")
		case errors.Is(err, context.DeadlineExceeded):
			gap("timeout")
		default:
			gap("database_or_evidence_failure")
		}
		return
	}
	slog.Info(event, "native_usage_id", nativeUsageID, "outcome", string(result.Status), "pending_reason", result.PendingReason,
		"five_hour_pending", result.FiveHour.PendingReason != "", "seven_day_pending", result.SevenDay.PendingReason != "",
		"five_hour_reason", result.FiveHour.PendingReason, "seven_day_reason", result.SevenDay.PendingReason)
}
