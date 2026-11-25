package service

import (
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestAcctonCalendarOrderSnapshot(t *testing.T) {
	start, _ := time.Parse(time.RFC3339, "2026-01-31T12:00:00Z")
	require.Equal(t, "2026-02-28T12:00:00Z", addCalendarMonths(start, 1).Format(time.RFC3339))
	require.Equal(t, "2026-03-31T12:00:00Z", addCalendarMonths(start, 2).Format(time.RFC3339))
	require.Equal(t, 2, paymentCalendarMonths(map[string]any{"subscription_calendar_months": float64(2)}))
	for _, v := range []any{nil, -1, 1.5, "1", 999} {
		require.Zero(t, paymentCalendarMonths(map[string]any{"subscription_calendar_months": v}))
	}
}

func TestAcctonBillingFreezesCard(t *testing.T) {
	card := int64(12)
	p := &postUsageBillingParams{Cost: &CostBreakdown{TotalCost: 5, ActualCost: 0}, User: &User{ID: 101}, APIKey: &APIKey{ID: 1}, Account: &Account{ID: 99}, Subscription: &UserSubscription{ID: 3, ServiceCardAccountID: &card}, IsSubscriptionBill: true}
	cmd := buildUsageBillingCommand("frozen", nil, p)
	require.Equal(t, int64(12), *cmd.ServiceCardAccountID)
	card = 11
	require.Equal(t, int64(12), *cmd.ServiceCardAccountID)
	require.Zero(t, cmd.SubscriptionCost)
	require.NotNil(t, cmd.SubscriptionID)

	// A truly zero-price request still carries admission-time ownership.
	p.Cost.TotalCost = 0
	cmd = buildUsageBillingCommand("zero-total", nil, p)
	require.Equal(t, int64(11), *cmd.ServiceCardAccountID)
	card = 10
	require.Equal(t, int64(11), *cmd.ServiceCardAccountID)
	require.NotNil(t, cmd.SubscriptionID)
	require.Zero(t, cmd.SubscriptionCost)
}
