package repository

import "context"

func (r *userSubscriptionRepository) ResolveServiceCardKey(ctx context.Context, subscriptionID, apiKeyID int64) (*int64, error) {
	return nil, nil
}
