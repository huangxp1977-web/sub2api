package service

import (
	"context"
	"errors"
	"time"
)

// InitializeServiceTerm is explicit and one-shot: one calendar month from the
// verified OAuth organization anchor, never a recurring "next month from now".
// Existing payment records block initialization; subsequent renewals use the payment flow.
func (s *SubscriptionService) InitializeServiceTerm(ctx context.Context, subID, cardID int64) error {
	if s.entClient == nil {
		return errors.New("database unavailable")
	}
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	client := tx.Client()
	rows, err := client.QueryContext(ctx, `SELECT a.credentials->>'subscription_created_at',us.user_id,us.group_id FROM accounts a
 JOIN account_groups ag ON ag.account_id=a.id JOIN user_subscriptions us ON us.group_id=ag.group_id
 WHERE us.id=$1 AND a.id=$2 AND a.platform='anthropic' AND a.deleted_at IS NULL AND us.deleted_at IS NULL FOR UPDATE OF us`, subID, cardID)
	if err != nil {
		return err
	}
	var anchor string
	var userID, groupID int64
	if !rows.Next() {
		rows.Close()
		return errors.New("subscription/card association not found")
	}
	err = rows.Scan(&anchor, &userID, &groupID)
	rows.Close()
	if err != nil {
		return err
	}
	start, err := time.Parse(time.RFC3339, anchor)
	if err != nil {
		return errors.New("verified organization subscription_created_at missing")
	}
	end := calendarMonthEnd(start)
	result, err := client.ExecContext(ctx, `UPDATE user_subscriptions us SET starts_at=$1,expires_at=$2,service_term_initialized_at=now(),service_term_source_account_id=$3,updated_at=now()
 WHERE us.id=$4 AND us.deleted_at IS NULL AND us.service_term_initialized_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM payment_orders p WHERE p.user_id=us.user_id AND p.subscription_group_id=us.group_id AND p.status IN ('paid','completed','recharging'))`, start, end, cardID, subID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("term already initialized or paid renewal exists")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.InvalidateSubCacheSync(userID, groupID)
	if s.billingCacheService != nil {
		_ = s.billingCacheService.InvalidateSubscription(ctx, userID, groupID)
	}
	return nil
}
func calendarMonthEnd(start time.Time) time.Time {
	year, month, day := start.Date()
	next := time.Date(year, month+1, 1, start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), start.Location())
	last := next.AddDate(0, 1, -1).Day()
	if day > last {
		day = last
	}
	return time.Date(next.Year(), next.Month(), day, start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), start.Location())
}
