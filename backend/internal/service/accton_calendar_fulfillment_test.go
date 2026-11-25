//go:build unit

package service

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

type acctonCalendarRepo struct{ *subscriptionUserSubRepoStub }

func (r *acctonCalendarRepo) ExtendExpiry(ctx context.Context, id int64, end time.Time) error {
	sub, err := r.GetByID(ctx, id)
	if err != nil {
		return err
	}
	sub.ExpiresAt = end
	return r.Update(ctx, sub)
}
func (r *acctonCalendarRepo) UpdateNotes(ctx context.Context, id int64, notes string) error {
	sub, err := r.GetByID(ctx, id)
	if err != nil {
		return err
	}
	sub.Notes = notes
	return r.Update(ctx, sub)
}

// Real order lease/audit/fulfillment path; subscription repository is an isolated stub.
func TestAcctonCalendarFulfillmentReplay(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	ensurePaymentAuditOrderActionUniqueIndex(t, ctx, client)
	order := createPaymentFulfillmentSubscriptionOrder(t, ctx, client, OrderStatusPaid, time.Now())
	order, err := client.PaymentOrder.UpdateOneID(order.ID).SetProviderSnapshot(map[string]any{"subscription_calendar_months": 2}).Save(ctx)
	require.NoError(t, err)
	start, _ := time.Parse(time.RFC3339, "2027-01-31T12:00:00Z")
	repo := newSubscriptionUserSubRepoStub()
	repo.seed(&UserSubscription{ID: 99, UserID: order.UserID, GroupID: 7, StartsAt: time.Now(), ExpiresAt: start, Status: SubscriptionStatusActive})
	groups := &subscriptionGroupRepoStub{group: &Group{ID: 7, Status: payment.EntityStatusActive, SubscriptionType: SubscriptionTypeSubscription}}
	svc := &PaymentService{entClient: client, groupRepo: groups, subscriptionSvc: NewSubscriptionService(groups, &acctonCalendarRepo{repo}, nil, nil, nil)}
	require.NoError(t, svc.ExecuteSubscriptionFulfillment(ctx, order.ID))
	want, _ := time.Parse(time.RFC3339, "2027-03-31T12:00:00Z")
	assertPaymentSubscriptionExpiry(t, repo, order, want)
	require.NoError(t, svc.ExecuteSubscriptionFulfillment(ctx, order.ID))
	assertPaymentSubscriptionExpiry(t, repo, order, want)
}
