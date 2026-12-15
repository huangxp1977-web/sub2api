package service

import (
	"context"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
)

// AdmitFulfillment records proof only for explicitly enabled managed scopes.
// It runs after native checks, using fresh DB ownership rather than cache IDs.
func (s *SubscriptionService) AdmitFulfillment(ctx context.Context, sub *UserSubscription, key *APIKey) (context.Context, error) {
	if sub == nil || key == nil {
		return ctx, nil
	}
	scopes, err := fulfillment.ScopesForUser(key.UserID)
	if err != nil {
		return ctx, err
	}
	managed := false
	for _, scope := range scopes {
		if scope.SubscriptionID == sub.ID {
			managed = true
		}
	}
	if !managed {
		return ctx, nil
	}
	if sub.UserID != key.UserID || key.GroupID == nil || *key.GroupID != sub.GroupID {
		return ctx, fulfillment.ErrConflict
	}
	id := fulfillment.Identity{UserID: sub.UserID, SubscriptionID: sub.ID, GroupID: sub.GroupID}
	run, err := fulfillment.RuntimeFor(id)
	if err != nil {
		return ctx, err
	}
	if run == nil {
		return ctx, fulfillment.ErrConflict
	}
	if s.entClient == nil {
		return ctx, fmt.Errorf("fulfillment admission database unavailable")
	}
	a, err := fulfillment.CaptureAdmission(ctx, s.entClient, id, key.ID)
	if err == fulfillment.ErrAdmissionExhausted {
		return ctx, ErrWeeklyLimitExceeded
	}
	if err != nil {
		return ctx, err
	}
	return fulfillment.WithAdmission(ctx, a), nil
}

// CheckFulfillmentAdmission is additive to all native subscription/Key checks.
// Pending, missing and old-window state MUST NOT change native admission.
// Only publisher-initialized complete scopes can reject for card exhaustion.
func (s *SubscriptionService) CheckFulfillmentAdmission(ctx context.Context, sub *UserSubscription) error {
	if sub == nil {
		return nil
	}
	run, err := fulfillment.RuntimeFor(fulfillment.Identity{UserID: sub.UserID, SubscriptionID: sub.ID, GroupID: sub.GroupID})
	if err != nil {
		return err
	}
	if run == nil {
		return nil
	}
	if s.entClient == nil {
		return fmt.Errorf("fulfillment admission database unavailable")
	}
	rows, err := s.entClient.QueryContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM fulfillment_v1.cards c WHERE c.user_id=s.user_id AND c.subscription_id=s.subscription_id AND c.group_id=$3 AND c.effective_at<=clock_timestamp() AND (c.service_expires_at IS NULL OR c.service_expires_at>clock_timestamp()) AND COALESCE((SELECT sum(r.actual_cost) FROM fulfillment_v1.receipts r WHERE r.user_id=c.user_id AND r.subscription_id=c.subscription_id AND r.card_account_id=c.card_account_id AND r.cycle_start=s.cycle_start),0)<c.capacity)
 FROM fulfillment_v1.shared_state s JOIN fulfillment_v1.cycles cy ON cy.user_id=s.user_id AND cy.subscription_id=s.subscription_id AND cy.starts_at=s.cycle_start
 WHERE s.user_id=$1 AND s.subscription_id=$2 AND `+fulfillment.VerifiedCoverageSQL("0")+` AND s.coverage->>'status'='complete' AND s.state<>'pending' AND cy.group_id=$3 AND cy.starts_at<=clock_timestamp() AND cy.ends_at>clock_timestamp() AND (s.coverage->>'scope_start')::timestamptz=cy.starts_at AND (s.coverage->>'scope_end')::timestamptz=cy.ends_at
 AND (SELECT count(*) FROM fulfillment_v1.receipts r WHERE r.user_id=s.user_id AND r.subscription_id=s.subscription_id AND r.cycle_start=s.cycle_start)=(s.coverage->>'receipt_count')::bigint+COALESCE((s.coverage->>'runtime_receipt_count')::bigint,0)
 AND (SELECT COALESCE(sum(r.actual_cost),0) FROM fulfillment_v1.receipts r WHERE r.user_id=s.user_id AND r.subscription_id=s.subscription_id AND r.cycle_start=s.cycle_start)=(s.coverage->>'receipt_actual')::numeric+COALESCE((s.coverage->>'runtime_receipt_actual')::numeric,0)
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.exceptions p WHERE (p.detail->>'user_id')::bigint=$1 AND (p.detail->>'subscription_id')::bigint=$2 AND (p.detail->>'at')::timestamptz>=cy.starts_at AND (p.detail->>'at')::timestamptz<cy.ends_at)`, sub.UserID, sub.ID, sub.GroupID)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var exhausted bool
		if err = rows.Scan(&exhausted); err != nil {
			return err
		}
		if exhausted {
			return ErrWeeklyLimitExceeded
		}
	}
	return rows.Err()
}
