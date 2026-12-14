//go:build unit

package service

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSubscriptionPrivateFiveHourRemoved(t *testing.T) {
	for _, value := range []any{Group{}, UserSubscription{}, SubscriptionCacheData{}, subscriptionCacheData{}, SubscriptionProgress{}} {
		typ := reflect.TypeOf(value)
		for _, name := range []string{"FiveHourLimitEnabled", "FiveHourLimitUSD", "FiveHourWindowStart", "FiveHourUsageUSD", "FiveHourUsage", "FiveHour"} {
			_, exists := typ.FieldByName(name)
			require.False(t, exists, "%s.%s", typ.Name(), name)
		}
	}
	now := time.Now()
	limit := 100.0
	group := &Group{DailyLimitUSD: &limit, WeeklyLimitUSD: &limit, MonthlyLimitUSD: &limit}
	sub := &UserSubscription{Status: SubscriptionStatusActive, StartsAt: now, ExpiresAt: now.Add(40*24*time.Hour), DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now, DailyUsageUSD: 10, WeeklyUsageUSD: 20, MonthlyUsageUSD: 30}
	svc := &SubscriptionService{now: func() time.Time { return now }}
	_, err := svc.ValidateAndCheckLimits(sub, group)
	require.NoError(t, err)
	progress := svc.calculateProgress(sub, group)
	require.Equal(t, 10.0, progress.Daily.UsedUSD)
	require.Equal(t, 20.0, progress.Weekly.UsedUSD)
	require.Equal(t, 30.0, progress.Monthly.UsedUSD)
	raw, err := json.Marshal(progress)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "five_hour")
	for _, tc := range []struct { daily, weekly, monthly float64; want error }{
		{101, 0, 0, ErrDailyLimitExceeded},
		{0, 101, 0, ErrWeeklyLimitExceeded},
		{0, 0, 101, ErrMonthlyLimitExceeded},
	} {
		sub.DailyUsageUSD, sub.WeeklyUsageUSD, sub.MonthlyUsageUSD = tc.daily, tc.weekly, tc.monthly
		require.ErrorIs(t, svc.CheckUsageLimits(context.Background(), sub, group, 0), tc.want)
	}
}
