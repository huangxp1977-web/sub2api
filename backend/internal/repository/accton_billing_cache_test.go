package repository

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestAcctonFiveHourRedisAtomicWindow(t *testing.T) {
	server := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer redisClient.Close()
	cache := &billingCache{rdb: redisClient}
	ctx := context.Background()
	start := time.Now().Add(-time.Hour)
	require.NoError(t, cache.SetSubscriptionCache(ctx, 101, 7, &service.SubscriptionCacheData{Status: "active", ExpiresAt: time.Now().Add(24 * time.Hour), FiveHourUsage: 3, FiveHourWindowStart: &start}))
	require.NoError(t, cache.UpdateSubscriptionUsage(ctx, 101, 7, 4))
	data, err := cache.GetSubscriptionCache(ctx, 101, 7)
	require.NoError(t, err)
	require.Equal(t, 7.0, data.FiveHourUsage)
	expired := time.Now().Add(-6 * time.Hour)
	require.NoError(t, cache.SetSubscriptionCache(ctx, 101, 7, &service.SubscriptionCacheData{Status: "active", ExpiresAt: time.Now().Add(24 * time.Hour), FiveHourUsage: 99, FiveHourWindowStart: &expired}))
	require.NoError(t, cache.UpdateSubscriptionUsage(ctx, 101, 7, 2))
	data, err = cache.GetSubscriptionCache(ctx, 101, 7)
	require.NoError(t, err)
	require.Equal(t, 2.0, data.FiveHourUsage)
	require.WithinDuration(t, time.Now(), *data.FiveHourWindowStart, 3*time.Second)
	_, err = cache.GetSubscriptionCache(ctx, 202, 7)
	require.ErrorIs(t, err, redis.Nil)
}
