package fulfillment

import (
	"errors"
	"math/big"
	"time"
)

// Projection is an additive property of existing authorized-account DTOs. It
// exposes only business fulfillment; supply routing remains admin diagnostics.
type Projection struct {
	SchemaVersion           string     `json:"schema_version"`
	AccountID               int64      `json:"account_id"`
	UserID                  int64      `json:"user_id"`
	SubscriptionID          int64      `json:"subscription_id"`
	GroupID                 int64      `json:"group_id"`
	PeriodID                *string    `json:"period_id"`
	WindowStart             *time.Time `json:"window_start"`
	ResetsAt                *time.Time `json:"resets_at"`
	ActualCostUSD           *float64   `json:"actual_cost_usd"`
	CapacityUSD             *float64   `json:"capacity_usd"`
	Utilization             *float64   `json:"utilization"`
	Status                  string     `json:"status"`
	Source                  string     `json:"source"`
	Coverage                string     `json:"coverage"`
	CapacitySource          *string    `json:"capacity_source"`
	PeriodSource            *string    `json:"period_source"`
	ServiceExpiresAt        *time.Time `json:"service_expires_at"`
	ServiceExpirySource     *string    `json:"service_expiry_source"`
	CumulativeRequests      *int64     `json:"cumulative_requests"`
	CumulativeValueUSD      *float64   `json:"cumulative_value_usd"`
	CumulativeActualCostUSD *float64   `json:"cumulative_actual_cost_usd"`
	CumulativeScope         string     `json:"cumulative_scope"`
	UpdatedAt               *time.Time `json:"updated_at"`
}

// Aggregate must come from the persistent receipt repository, shared by customer
// and administrator callers after authorization. A complete zero must be proven
// by coverage, never inferred from a missing row in an unfinished backfill.
type Aggregate struct {
	Identity                                          Identity
	Card                                              Card
	Period                                            *Period
	PeriodSource, CapacitySource, ServiceExpirySource string
	Coverage                                          string
	ActualCost                                        string
	CumulativeRequests                                *int64
	CumulativeActualCost, CumulativeValue             *string
	UpdatedAt                                         *time.Time
}

func text(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
func number(s string) (*float64, error) {
	r, e := amount(s)
	if e != nil {
		return nil, e
	}
	f, _ := r.Float64()
	if new(big.Rat).SetFloat64(f) == nil {
		return nil, ErrInvalid
	}
	return &f, nil
}

// Project never invents a service term or capacity and never reads supplier
// counters. Decimal comparison occurs before converting amounts for legacy JSON
// numeric compatibility. Persistence and billing remain exact decimal.
func Project(a Aggregate, now time.Time) (Projection, error) {
	p := Projection{SchemaVersion: "fulfillment.v1", AccountID: a.Card.AccountID, UserID: a.Identity.UserID, SubscriptionID: a.Identity.SubscriptionID, GroupID: a.Identity.GroupID, Status: "unknown", Source: "persisted_fulfillment", Coverage: a.Coverage, CumulativeScope: "subscription_service_period", UpdatedAt: a.UpdatedAt}
	if a.Identity.UserID <= 0 || a.Identity.SubscriptionID <= 0 || a.Identity.GroupID <= 0 || a.Card.AccountID <= 0 || now.IsZero() {
		return Projection{}, ErrInvalid
	}
	if a.Coverage != "complete" && a.Coverage != "pending" && a.Coverage != "unknown" {
		return Projection{}, ErrInvalid
	}
	if a.Card.ServiceExpiresAt != nil && a.ServiceExpirySource != "" {
		p.ServiceExpiresAt = a.Card.ServiceExpiresAt
		p.ServiceExpirySource = text(a.ServiceExpirySource)
	}
	if a.Period != nil {
		if a.Period.ID == "" || !a.Period.Start.Before(a.Period.End) || a.PeriodSource == "" {
			return Projection{}, ErrInvalid
		}
		p.PeriodID = &a.Period.ID
		p.WindowStart = &a.Period.Start
		p.ResetsAt = &a.Period.End
		p.PeriodSource = text(a.PeriodSource)
	}
	if a.Card.Capacity != "" && a.CapacitySource != "" {
		var e error
		p.CapacityUSD, e = number(a.Card.Capacity)
		if e != nil {
			return Projection{}, e
		}
		p.CapacitySource = text(a.CapacitySource)
	}
	if a.Coverage != "complete" {
		p.Status = a.Coverage
		return p, nil
	}
	var e error
	if a.CumulativeRequests != nil {
		if *a.CumulativeRequests < 0 {
			return Projection{}, ErrInvalid
		}
		p.CumulativeRequests = a.CumulativeRequests
	}
	if a.CumulativeActualCost != nil {
		p.CumulativeActualCostUSD, e = number(*a.CumulativeActualCost)
		if e != nil {
			return Projection{}, e
		}
	}
	if a.CumulativeValue != nil {
		p.CumulativeValueUSD, e = number(*a.CumulativeValue)
		if e != nil {
			return Projection{}, e
		}
	}
	// db328-r1 has no certified not_started/ready lifecycle. Missing cycle or
	// amount is pending evidence, never proof that service has not started.
	if a.Period == nil || a.ActualCost == "" {
		p.Status = "pending"
		p.Coverage = "pending"
		return p, nil
	}
	p.ActualCostUSD, e = number(a.ActualCost)
	if e != nil {
		return Projection{}, e
	}
	if !a.Card.EvidenceComplete || p.CapacityUSD == nil || a.Card.EffectiveAt.IsZero() {
		return p, nil
	}
	used, _ := amount(a.ActualCost)
	cap, _ := amount(a.Card.Capacity)
	if cap.Sign() > 0 {
		v, _ := new(big.Rat).Mul(new(big.Rat).Quo(used, cap), big.NewRat(100, 1)).Float64()
		p.Utilization = &v
	}
	switch {
	case now.Before(a.Card.EffectiveAt):
		p.Status = "not_effective"
	case p.ServiceExpiresAt != nil && !now.Before(*p.ServiceExpiresAt):
		p.Status = "expired"
	case now.Before(a.Period.Start) || !now.Before(a.Period.End):
		p.Status = "pending"
		p.ActualCostUSD = nil
		p.Utilization = nil
	case used.Cmp(cap) >= 0:
		p.Status = "exhausted"
	case cap.Sign() > 0:
		p.Status = "known"
	default:
		return Projection{}, errors.New("invalid fulfillment capacity")
	}
	return p, nil
}
