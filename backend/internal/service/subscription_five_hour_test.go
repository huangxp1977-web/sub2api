package service

import (
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestFiveHourIndependentWindow(t *testing.T) {
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	start := now.Add(-4 * time.Hour)
	daily := now.Add(-23 * time.Hour)
	limit := 20.0
	group := &Group{FiveHourLimitEnabled: true, FiveHourLimitUSD: &limit}
	sub := &UserSubscription{FiveHourWindowStart: &start, FiveHourUsageUSD: 19, DailyWindowStart: &daily, DailyUsageUSD: 999}
	require.Equal(t, 19.0, sub.FiveHourUsageAt(now))
	require.True(t, sub.CheckFiveHourLimitAt(group, 1, now))
	require.False(t, sub.CheckFiveHourLimitAt(group, 1.01, now))
	require.Equal(t, 0.0, sub.FiveHourUsageAt(start.Add(5*time.Hour)))
	require.True(t, sub.CheckFiveHourLimitAt(group, 20, start.Add(5*time.Hour)))
	sub.FiveHourWindowStart = nil
	require.Equal(t, 0.0, sub.FiveHourUsageAt(now))
	group.FiveHourLimitEnabled = false
	require.True(t, sub.CheckFiveHourLimitAt(group, 100, now))
	group.FiveHourLimitEnabled = true
	limit = 0
	require.True(t, group.HasFiveHourLimit())
	require.False(t, sub.CheckFiveHourLimitAt(group, 0.01, now))
}
func TestFiveHourCacheRoundTrip(t *testing.T) {
	now := time.Now()
	s := &BillingCacheService{}
	input := &SubscriptionCacheData{FiveHourUsage: 12, FiveHourWindowStart: &now}
	data := s.convertFromPortsData(input)
	output := s.convertToPortsData(data)
	require.Equal(t, input, output)
	require.Equal(t, 12.0, data.fiveHourUsageAt(now))
	require.Equal(t, 0.0, data.fiveHourUsageAt(now.Add(5*time.Hour)))
}
func TestFiveHourAdmissionAndDTOProgress(t *testing.T) {
	now := time.Now()
	limit := 20.0
	start := now.Add(-time.Hour)
	group := &Group{FiveHourLimitEnabled: true, FiveHourLimitUSD: &limit}
	sub := &UserSubscription{FiveHourWindowStart: &start, FiveHourUsageUSD: 20, ExpiresAt: now.Add(24 * time.Hour), Status: SubscriptionStatusActive}
	svc := &SubscriptionService{now: time.Now}
	_, err := svc.ValidateAndCheckLimits(sub, group)
	require.ErrorIs(t, err, ErrFiveHourLimitExceeded)
	p := svc.calculateProgress(sub, group)
	require.Equal(t, 20.0, p.FiveHour.UsedUSD)
	require.Equal(t, 100.0, p.FiveHour.Percentage)
	start = now.Add(-5 * time.Hour)
	_, err = svc.ValidateAndCheckLimits(sub, group)
	require.NoError(t, err)
	require.Zero(t, svc.calculateProgress(sub, group).FiveHour.UsedUSD)
}
