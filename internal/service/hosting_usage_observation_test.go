package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
)

func TestHostingObservationDispatchScope(t *testing.T) {
	ctx := context.Background()
	scope := hosting.RequestWindowScope{UserID: 11, SubscriptionID: 22, GroupID: 33}
	key, sub := hostingObservationTestTuple(scope)
	off := HostingUsageObservation{}
	want := HostingUsageObservation{scope: scope, keyID: key.ID}
	svc := &GatewayService{usageBillingRepo: hostingObservationTestRepo{bound: true, scope: scope}}

	if got := (&GatewayService{}).FreezeHostingUsageObservation(ctx, scope.UserID, key, sub, 44); got != off {
		t.Fatalf("recorder without a verified reader: %+v", got)
	}
	if got := svc.FreezeHostingUsageObservation(ctx, scope.UserID, key, sub, 44); got != want {
		t.Fatalf("exact bound scope: got %+v, want %+v", got, want)
	}
	retryKey, retrySub := hostingObservationTestTuple(scope)
	if got := want.ForDispatch(scope.UserID, retryKey, retrySub); got != want {
		t.Fatalf("same tuple dropped observation: %+v", got)
	}
	otherScope := hosting.RequestWindowScope{UserID: 11, SubscriptionID: 24, GroupID: 34}
	otherKey, otherSub := hostingObservationTestTuple(otherScope)
	drifted := want.ForDispatch(otherScope.UserID, otherKey, otherSub)
	if drifted != off || drifted.ForDispatch(scope.UserID, key, sub) != off {
		t.Fatal("observation survived tuple drift or returned on a subsequent retry")
	}
	if got := want.ForDispatch(scope.UserID, otherKey, nil); got != off {
		t.Fatalf("fallback without subscription retained observation: %+v", got)
	}
	if got := svc.FreezeHostingUsageObservation(want.WithContext(ctx), otherScope.UserID, otherKey, otherSub, 44); got != off {
		t.Fatalf("unbound tuple inherited observation: %+v", got)
	}
	for _, mode := range []string{SubscriptionTypeStandard, SubscriptionTypeSubscription, ""} {
		key.Group.SubscriptionType = mode
		if got := svc.FreezeHostingUsageObservation(ctx, scope.UserID, key, sub, 44); got != want {
			t.Fatalf("mode %q modified observation: %+v", mode, got)
		}
	}
}

func TestHostingObservationNativeBillingCompatibility(t *testing.T) {
	for _, tc := range []struct {
		mode         string
		subscription bool
	}{
		{SubscriptionTypeStandard, false}, {SubscriptionTypeSubscription, true}, {SubscriptionTypeHosting, true}, {"", false},
	} {
		g := Group{SubscriptionType: tc.mode}
		if g.IsSubscriptionType() != tc.subscription {
			t.Fatalf("unexpected billing mode for %q", tc.mode)
		}
		if on, start, end, multiplier := NormalizePeakRateConfig(tc.mode, true, "09:00", "18:00", 1.5); on != tc.subscription ||
			(tc.subscription && (start != "09:00" || end != "18:00" || multiplier != 1.5)) {
			t.Fatalf("unexpected peak pricing normalization for %q", tc.mode)
		}
	}
}

func TestHostingObservationCardReadGap(t *testing.T) {

	ctx := context.Background()
	scope := hosting.RequestWindowScope{UserID: 11, SubscriptionID: 22, GroupID: 33}
	key, sub := hostingObservationTestTuple(scope)
	cmd := &UsageBillingCommand{UserID: scope.UserID, APIKeyID: 101, SubscriptionID: &scope.SubscriptionID, UsageLog: &UsageLog{
		UserID: scope.UserID, APIKeyID: 101, SubscriptionID: &scope.SubscriptionID, GroupID: &scope.GroupID,
	}}

	for _, tc := range []struct {
		name  string
		err   error
		bound bool
		want  HostingUsageObservation
	}{
		{"reader error", errors.New("card lookup failed"), false, HostingUsageObservation{scope: scope, keyID: key.ID, issue: "card_read_failed"}},
		{"unbound subscription", nil, false, HostingUsageObservation{}},
		{"successful bound read without proof", nil, true, HostingUsageObservation{scope: scope, keyID: key.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &GatewayService{usageBillingRepo: hostingObservationTestRepo{err: tc.err, bound: tc.bound, scope: scope}}
			got := svc.FreezeHostingUsageObservation(ctx, scope.UserID, key, sub, 44)
			if got != tc.want {
				t.Fatalf("frozen observation: got %+v, want %+v", got, tc.want)
			}
			gotScope, gotToken, issue, ok := HostingObservationForSettlement(got.WithContext(ctx), cmd)
			if gotScope != tc.want.scope || gotToken != tc.want.frozen || ok != (tc.bound || tc.err != nil) || issue != tc.want.issue {
				t.Fatalf("unexpected settlement evidence: %+v, %+v, %t", gotScope, gotToken, ok)
			}
		})
	}
}

type hostingObservationTestRepo struct {
	UsageBillingRepository
	err   error
	bound bool
	scope hosting.RequestWindowScope
}

func (r hostingObservationTestRepo) ReadHostingRecordCard(_ context.Context, scope hosting.RequestWindowScope, _, _ int64) (hosting.RequestAdmission, hosting.RecordIdentityStatus, error) {
	if r.bound && scope == r.scope {
		return hosting.RequestAdmission{}, hosting.RecordMatched, r.err
	}
	return hosting.RequestAdmission{}, hosting.RecordNoCard, r.err
}

func TestHostingObservationDetachedTaskSettlement(t *testing.T) {
	scope := hosting.RequestWindowScope{UserID: 11, SubscriptionID: 22, GroupID: 33}
	// Freeze transport and tuple rejection are independent of the card payload.
	// PG tests exercise a nonzero card token across native settlement.
	frozen := hosting.RequestAdmission{}
	o := HostingUsageObservation{scope: scope, frozen: frozen, keyID: 101}

	type contextKey string
	const requestKey, workerKey contextKey = "request", "worker"
	parent, cancelParent := context.WithCancel(context.WithValue(context.Background(), requestKey, "request-only"))
	defer cancelParent()
	workerDeadline := time.Now().Add(time.Hour)
	worker, cancelWorker := context.WithDeadline(context.WithValue(context.Background(), workerKey, "worker-only"), workerDeadline)
	defer cancelWorker()

	command := func() *UsageBillingCommand {
		return &UsageBillingCommand{UserID: scope.UserID, APIKeyID: 101, SubscriptionID: &scope.SubscriptionID, UsageLog: &UsageLog{
			UserID: scope.UserID, APIKeyID: 101, SubscriptionID: &scope.SubscriptionID, GroupID: &scope.GroupID,
		}}
	}
	mustReject := func(t *testing.T, ctx context.Context, cmd *UsageBillingCommand) {
		t.Helper()
		if gotScope, gotToken, issue, ok := HostingObservationForSettlement(ctx, cmd); ok ||
			gotScope != (hosting.RequestWindowScope{}) || gotToken != (hosting.RequestAdmission{}) || issue != "" {
			t.Fatalf("settlement returned evidence: %+v, %+v, %t", gotScope, gotToken, ok)
		}
	}

	called := false
	task := BindHostingUsageObservation(o.WithContext(parent), func(ctx context.Context) {
		called = true
		deadline, hasDeadline := ctx.Deadline()
		if ctx.Err() != nil || !hasDeadline || !deadline.Equal(workerDeadline) ||
			ctx.Value(requestKey) != nil || ctx.Value(workerKey) != "worker-only" {
			t.Fatal("bound task did not retain only the worker context and observation")
		}
		if gotScope, gotToken, issue, ok := HostingObservationForSettlement(ctx, command()); !ok || gotScope != scope || gotToken != frozen || issue != "" {
			t.Fatalf("exact settlement lost its observation: %+v, %+v, %t", gotScope, gotToken, ok)
		}

		otherSub, otherGroup := scope.SubscriptionID+1, scope.GroupID+1
		for _, tc := range []struct {
			name   string
			mutate func(*UsageBillingCommand)
		}{
			{"other scope", func(c *UsageBillingCommand) { c.SubscriptionID, c.UsageLog.SubscriptionID = &otherSub, &otherSub }},
			{"command key drift", func(c *UsageBillingCommand) { c.APIKeyID++ }},
			{"ledger key drift", func(c *UsageBillingCommand) { c.UsageLog.APIKeyID++ }},
			{"command user drift", func(c *UsageBillingCommand) { c.UserID++ }},
			{"command subscription missing", func(c *UsageBillingCommand) { c.SubscriptionID = nil }},
			{"ledger user drift", func(c *UsageBillingCommand) { c.UsageLog.UserID++ }},
			{"ledger subscription drift", func(c *UsageBillingCommand) { c.UsageLog.SubscriptionID = &otherSub }},
			{"ledger group drift", func(c *UsageBillingCommand) { c.UsageLog.GroupID = &otherGroup }},
			{"ledger missing", func(c *UsageBillingCommand) { c.UsageLog = nil }},
			{"managed recovery", func(c *UsageBillingCommand) { c.ManagedRecovery = true }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cmd := command()
				tc.mutate(cmd)
				mustReject(t, ctx, cmd)
			})
		}
	})
	cancelParent()
	task(worker)
	if !called {
		t.Fatal("bound task did not run")
	}
	mustReject(t, worker, command())
}

func hostingObservationTestTuple(scope hosting.RequestWindowScope) (*APIKey, *UserSubscription) {
	return &APIKey{
		ID: 101, UserID: scope.UserID, User: &User{ID: scope.UserID},
		GroupID: &scope.GroupID, Group: &Group{ID: scope.GroupID, SubscriptionType: SubscriptionTypeHosting},
	}, &UserSubscription{ID: scope.SubscriptionID, UserID: scope.UserID, GroupID: scope.GroupID}
}
