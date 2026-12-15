package service

import (
	"context"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
)

func fulfillmentUsageManaged(log *UsageLog, contexts ...context.Context) (bool, error) {
	for _, ctx := range contexts {
		if _, trusted := fulfillment.AdmissionFromContext(ctx).ManagedIdentity(); trusted {
			return true, nil
		}
	}
	if log == nil || log.SubscriptionID == nil {
		return false, nil
	}
	scopes, err := fulfillment.ScopesForUser(log.UserID)
	if err != nil {
		return false, err
	}
	for _, scope := range scopes {
		if scope.SubscriptionID == *log.SubscriptionID {
			if log.GroupID == nil {
				return false, fmt.Errorf("fulfillment usage group required")
			}
			// A different group is a managed conflict for the repository, not
			// permission to write an uncharged legacy usage on billing failure.
			return true, nil
		}
	}
	return false, nil
}
