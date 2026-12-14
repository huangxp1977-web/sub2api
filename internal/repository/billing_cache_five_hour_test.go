//go:build unit

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestBillingWithoutPrivateFiveHour(t *testing.T) {
	m := miniredis.RunT(t)
	r := redis.NewClient(&redis.Options{Addr: m.Addr()})
	t.Cleanup(func() { _ = r.Close() })
	cache := NewBillingCache(r)
	ctx := context.Background()
	require.NoError(t, cache.SetSubscriptionCache(ctx, 1, 2, &service.SubscriptionCacheData{Status: "active", DailyUsage: 10, WeeklyUsage: 20, MonthlyUsage: 30}))
	require.NoError(t, cache.UpdateSubscriptionUsage(ctx, 1, 2, 2))
	got, err := cache.GetSubscriptionCache(ctx, 1, 2)
	require.NoError(t, err)
	require.Equal(t, 12.0, got.DailyUsage)
	require.Equal(t, 22.0, got.WeeklyUsage)
	require.Equal(t, 32.0, got.MonthlyUsage)
	fields, err := r.HGetAll(ctx, billingSubKey(1, 2)).Result()
	require.NoError(t, err)
	require.NotContains(t, fields, "five_hour_usage")
	require.NotContains(t, fields, "five_hour_window_start")
}
