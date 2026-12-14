package service

import (
	"context"
	"database/sql"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
)

// One snapshot for cards, cycles, coverage and receipts; supplier health and
// physical execution never select business ownership. Authorization remains the
// existing endpoint's subject plus active entitlement ownership in this query.
var persistentFulfillmentQuery = `
SELECT c.user_id,c.subscription_id,c.group_id,c.card_account_id,c.ordinal,c.effective_at,c.service_expires_at,c.capacity::text,
 cy.starts_at,cy.ends_at,
 CASE WHEN s.cycle_start=cy.starts_at AND ` + fulfillment.VerifiedCoverageSQL("0") + ` AND s.coverage->>'status'='complete'
 AND (s.coverage->>'scope_start')::timestamptz=cy.starts_at
 AND (s.coverage->>'scope_end')::timestamptz=cy.ends_at
 AND s.state<>'pending'
 AND (SELECT count(*) FROM fulfillment_v1.receipts r WHERE r.user_id=s.user_id AND r.subscription_id=s.subscription_id AND r.cycle_start=s.cycle_start)=(s.coverage->>'receipt_count')::bigint+COALESCE((s.coverage->>'runtime_receipt_count')::bigint,0)
 AND (SELECT COALESCE(sum(r.actual_cost),0) FROM fulfillment_v1.receipts r WHERE r.user_id=s.user_id AND r.subscription_id=s.subscription_id AND r.cycle_start=s.cycle_start)=(s.coverage->>'receipt_actual')::numeric+COALESCE((s.coverage->>'runtime_receipt_actual')::numeric,0)
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.exceptions p WHERE (p.detail->>'user_id')::bigint=c.user_id AND (p.detail->>'subscription_id')::bigint=c.subscription_id AND (p.detail->>'at')::timestamptz>=cy.starts_at AND (p.detail->>'at')::timestamptz<cy.ends_at)
 THEN 'complete' ELSE 'pending' END,
 COALESCE((SELECT sum(r.actual_cost) FROM fulfillment_v1.receipts r WHERE r.user_id=c.user_id AND r.subscription_id=c.subscription_id AND r.card_account_id=c.card_account_id AND r.cycle_start=cy.starts_at),0)::text,
 (SELECT max(r.settled_at) FROM fulfillment_v1.receipts r WHERE r.user_id=c.user_id AND r.subscription_id=c.subscription_id AND r.card_account_id=c.card_account_id),
 COALESCE(c.evidence->>'capacity_source',''),COALESCE(c.evidence->>'service_expiry_source',''),
 COALESCE((c.evidence->'lifecycle')::text,'null'),
 (NOT EXISTS(SELECT 1 FROM fulfillment_v1.cycles x WHERE x.user_id=c.user_id AND x.subscription_id=c.subscription_id)
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.shared_state x WHERE x.user_id=c.user_id AND x.subscription_id=c.subscription_id)
 AND NOT EXISTS(SELECT 1 FROM public.usage_logs x WHERE x.user_id=c.user_id AND x.subscription_id=c.subscription_id)
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.receipts x WHERE x.user_id=c.user_id AND x.subscription_id=c.subscription_id)
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.exceptions x WHERE (x.detail->>'user_id')::bigint=c.user_id AND (x.detail->>'subscription_id')::bigint=c.subscription_id))
FROM fulfillment_v1.cards c
JOIN user_subscriptions us ON us.id=c.subscription_id AND us.user_id=c.user_id AND us.group_id=c.group_id
JOIN groups g ON g.id=c.group_id
JOIN users u ON u.id=c.user_id
LEFT JOIN LATERAL (SELECT user_id,subscription_id,group_id,starts_at,ends_at,evidence FROM fulfillment_v1.cycles x WHERE x.user_id=c.user_id AND x.subscription_id=c.subscription_id AND x.group_id=c.group_id AND x.starts_at<=$2 AND x.ends_at>$2 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.cycles y WHERE y.user_id=x.user_id AND y.subscription_id=x.subscription_id AND y.starts_at<>x.starts_at AND y.starts_at<=$2 AND y.ends_at>$2)) cy ON true
LEFT JOIN fulfillment_v1.shared_state s ON s.user_id=c.user_id AND s.subscription_id=c.subscription_id
WHERE c.user_id=$1 AND us.status='active' AND us.deleted_at IS NULL AND us.starts_at<=$2 AND us.expires_at>$2
 AND u.status='active' AND u.deleted_at IS NULL AND g.status='active' AND g.deleted_at IS NULL
 AND (` + subscriptionBillingGroupSQL + ` OR (g.subscription_type='standard' AND EXISTS(SELECT 1 FROM user_allowed_groups a WHERE a.user_id=c.user_id AND a.group_id=c.group_id)))
ORDER BY c.subscription_id,c.ordinal,c.card_account_id`

type fulfillmentDiagnosticsKey struct{}

func (s *SubscriptionService) attachPersistentFulfillment(ctx context.Context, userID int64, target *int64, result *AuthorizedAccountsUsageProjection, now time.Time) error {
	if !fulfillment.Enabled() || ctx.Value(fulfillmentDiagnosticsKey{}) == true {
		return nil
	}
	scopes, err := fulfillment.ScopesForUser(userID)
	if err != nil {
		return err
	}
	if len(scopes) == 0 {
		return nil
	}
	for _, id := range scopes {
		if _, err = fulfillment.RuntimeFor(id); err != nil {
			return err
		}
	}
	kept := make([]UserAuthorizedAccountUsage, 0, len(result.Accounts))
	for _, a := range result.Accounts {
		run, err := fulfillment.RuntimeFor(fulfillment.Identity{UserID: userID, SubscriptionID: a.SubscriptionID, GroupID: a.GroupID})
		if err != nil {
			return err
		}
		if run == nil {
			kept = append(kept, a)
		}
	}
	result.Accounts = kept
	summaries := result.SubscriptionSummaries[:0]
	for _, v := range result.SubscriptionSummaries {
		run, err := fulfillment.RuntimeFor(fulfillment.Identity{UserID: userID, SubscriptionID: v.SubscriptionID, GroupID: v.GroupID})
		if err != nil {
			return err
		}
		// Old heuristic attribution is not published as a parallel business truth.
		if run == nil {
			summaries = append(summaries, v)
		}
	}
	result.SubscriptionSummaries = summaries
	rows, err := s.entClient.QueryContext(ctx, persistentFulfillmentQuery, userID, now)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a fulfillment.Aggregate
		var start, end, expiry, updated sql.NullTime
		var lifecycleRaw string
		var pristine bool
		if err = rows.Scan(&a.Identity.UserID, &a.Identity.SubscriptionID, &a.Identity.GroupID, &a.Card.AccountID, &a.Card.Order, &a.Card.EffectiveAt, &expiry, &a.Card.Capacity, &start, &end, &a.Coverage, &a.ActualCost, &updated, &a.CapacitySource, &a.ServiceExpirySource, &lifecycleRaw, &pristine); err != nil {
			return err
		}
		run, e := fulfillment.RuntimeFor(a.Identity)
		if e != nil {
			return e
		}
		if run == nil || (target != nil && a.Card.AccountID != *target) {
			continue
		}
		if start.Valid && end.Valid {
			a.Period = &fulfillment.Period{ID: fulfillment.SQLPeriodID(a.Identity, start.Time), Start: start.Time, End: end.Time}
			a.PeriodSource = "db328-r1:proven_cycle"
		}
		if expiry.Valid {
			a.Card.ServiceExpiresAt = &expiry.Time
		}
		if updated.Valid {
			a.UpdatedAt = &updated.Time
		}
		// Coverage alone is not proof of the card's capacity or expiry provenance.
		a.Card.EvidenceComplete = a.Coverage == "complete" && a.CapacitySource != "" && a.ServiceExpirySource != ""
		if !a.Card.EvidenceComplete {
			a.Coverage = "pending"
		}
		// Current-cycle completeness does not certify lifetime retained coverage;
		// cumulative totals intentionally remain unknown.
		p, e := fulfillment.Project(a, now)
		if e != nil {
			return e
		}
		lifecycle := fulfillment.ProjectLifecycle(lifecycleRaw, pristine, a.Card.EffectiveAt, a.Card.ServiceExpiresAt, now)
		card := UserAuthorizedAccountUsage{FulfillmentLifecycle: &lifecycle, Fulfillment: &p, AccountID: p.AccountID, SubscriptionID: p.SubscriptionID, GroupID: p.GroupID, Name: "Business card", Status: p.Status, Source: p.Source, CumulativeScope: p.CumulativeScope}
		if p.ServiceExpiresAt != nil {
			stamp := p.ServiceExpiresAt.UTC().Format(time.RFC3339Nano)
			card.ServiceExpiresAt = &stamp
		}
		result.Accounts = append(result.Accounts, card)
	}
	return rows.Err()
}
