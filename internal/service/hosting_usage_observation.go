package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
)

// This optional read is independent of the original admission and billing repo contract.
type hostingRecordCardReader interface {
	ReadHostingRecordCard(context.Context, hosting.RequestWindowScope, int64, int64) (hosting.RequestAdmission, hosting.RecordIdentityStatus, error)
}

// HostingUsageObservation is a request-local snapshot; its zero value is off.
// A nonzero scope with no card token can record exact pending attribution.
type HostingUsageObservation struct {
	scope  hosting.RequestWindowScope
	frozen hosting.RequestAdmission
	keyID  int64
	issue  hosting.RecordIdentityStatus
}

func (o HostingUsageObservation) matches(userID, subscriptionID, groupID int64) bool {
	return o.scope.UserID > 0 && o.scope.UserID == userID &&
		o.scope.SubscriptionID == subscriptionID && o.scope.GroupID == groupID
}

func hostingRecordScope(userID int64, key *APIKey, sub *UserSubscription) hosting.RequestWindowScope {
	if userID <= 0 || key == nil || key.ID <= 0 || key.UserID != userID || key.User == nil || key.User.ID != userID ||
		key.GroupID == nil || key.Group == nil || *key.GroupID <= 0 || key.Group.ID != *key.GroupID ||
		sub == nil || sub.ID <= 0 || sub.UserID != userID || sub.GroupID != *key.GroupID {
		return hosting.RequestWindowScope{}
	}
	return hosting.RequestWindowScope{UserID: userID, SubscriptionID: sub.ID, GroupID: sub.GroupID}
}

// FreezeHostingUsageObservation is called only at the first Claude Messages
// dispatch. A read error disables observation without blocking dispatch; a
// successful read of a bound scope without a provable card keeps only the exact scope.
func (s *GatewayService) FreezeHostingUsageObservation(ctx context.Context, userID int64, key *APIKey, sub *UserSubscription, accountID int64) HostingUsageObservation {
	scope := hostingRecordScope(userID, key, sub)
	if scope.UserID == 0 {
		return HostingUsageObservation{}
	}
	reader, ok := s.usageBillingRepo.(hostingRecordCardReader)
	if !ok {
		return HostingUsageObservation{}
	}
	readCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	frozen, status, err := reader.ReadHostingRecordCard(readCtx, scope, key.ID, accountID)
	if err != nil {
		slog.Warn("hosting.usage_observation", "outcome", "read_gap", "stage", "pre_dispatch", "reason", "card_lookup_failed")
		return HostingUsageObservation{scope: scope, keyID: key.ID, issue: "card_read_failed"}
	}
	if status == hosting.RecordNoCard || (frozen != (hosting.RequestAdmission{}) && (!frozen.Valid() || frozen.UserID() != scope.UserID)) {
		return HostingUsageObservation{}
	}
	if status != hosting.RecordMatched {
		return HostingUsageObservation{scope: scope, keyID: key.ID, issue: status}
	}
	return HostingUsageObservation{scope: scope, frozen: frozen, keyID: key.ID}
}

// ForDispatch drops the snapshot on tuple drift. The caller retains this result
// across retries and never freezes a replacement.
func (o HostingUsageObservation) ForDispatch(userID int64, key *APIKey, sub *UserSubscription) HostingUsageObservation {
	if o.scope.UserID == 0 {
		return o
	}
	scope := hostingRecordScope(userID, key, sub)
	if !o.matches(scope.UserID, scope.SubscriptionID, scope.GroupID) || key == nil || key.ID != o.keyID {
		slog.Warn("hosting.usage_observation", "outcome", "dispatch_tuple_drift")
		return HostingUsageObservation{}
	}
	return o
}

type hostingUsageObservationKey struct{}

// WithContext carries only record evidence, never an admission capability.
func (o HostingUsageObservation) WithContext(ctx context.Context) context.Context {
	if o.scope.UserID == 0 {
		return ctx
	}
	return context.WithValue(ctx, hostingUsageObservationKey{}, o)
}

// BindHostingUsageObservation copies only the observation into this task,
// without retaining the request parent or changing shared worker context rules.
func BindHostingUsageObservation(parent context.Context, task UsageRecordTask) UsageRecordTask {
	o, ok := parent.Value(hostingUsageObservationKey{}).(HostingUsageObservation)
	if !ok {
		return task
	}
	return func(ctx context.Context) { task(o.WithContext(ctx)) }
}

// HostingObservationForSettlement checks the actual native command and log,
// never the old fulfillment scope configuration as record authorization.
func HostingObservationForSettlement(ctx context.Context, cmd *UsageBillingCommand) (hosting.RequestWindowScope, hosting.RequestAdmission, hosting.RecordIdentityStatus, bool) {
	o, ok := ctx.Value(hostingUsageObservationKey{}).(HostingUsageObservation)
	if !ok || cmd == nil || cmd.ManagedRecovery || cmd.UsageLog == nil {
		return hosting.RequestWindowScope{}, hosting.RequestAdmission{}, "", false
	}
	log := cmd.UsageLog
	if cmd.APIKeyID != o.keyID || log.APIKeyID != o.keyID || !o.matches(cmd.UserID, valueOrZero(cmd.SubscriptionID), valueOrZero(log.GroupID)) ||
		!o.matches(log.UserID, valueOrZero(log.SubscriptionID), valueOrZero(log.GroupID)) {
		return hosting.RequestWindowScope{}, hosting.RequestAdmission{}, "", false
	}
	return o.scope, o.frozen, o.issue, true
}
