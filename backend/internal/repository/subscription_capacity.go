package repository

import (
	"context"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Persisted group limits are subscription totals, not per-account amounts.
// Keep the repository hook for compatibility without scaling or changing them.
func hydrateSubscriptionCapacity(_ context.Context, _ *dbent.Client, _ *service.UserSubscription) error {
	return nil
}
