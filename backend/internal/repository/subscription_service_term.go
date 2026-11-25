package repository

import "context"

// One verified native binding permits an unambiguous initial term. Paid orders
// and an existing initialization marker always win; failed OAuth remains retryable.
func (r *userSubscriptionRepository) InitializeServiceTermForUser(ctx context.Context, userID, groupID int64) error {
	_, err := clientFromContext(ctx, r.client).ExecContext(ctx, `UPDATE user_subscriptions us
 SET starts_at=c.anchor, expires_at=c.anchor+interval '1 month',
 service_term_initialized_at=now(),service_term_source_account_id=c.id,updated_at=now()
 FROM (SELECT min(a.id) AS id,min(NULLIF(a.credentials->>'subscription_created_at','')::timestamptz) AS anchor
 FROM accounts a JOIN account_groups ag ON ag.account_id=a.id
 WHERE ag.group_id=$2 AND a.platform='anthropic' AND a.deleted_at IS NULL
 HAVING count(*)=1 AND count(NULLIF(a.credentials->>'subscription_created_at',''))=1) c
 WHERE us.user_id=$1 AND us.group_id=$2 AND us.deleted_at IS NULL
 AND us.service_term_initialized_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM payment_orders p WHERE p.user_id=us.user_id AND p.subscription_group_id=us.group_id
 AND p.status IN ('paid','completed','recharging'))`, userID, groupID)
	return err
}
