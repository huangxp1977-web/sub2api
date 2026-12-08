package fulfillment

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func aggregateFixture() (Aggregate, time.Time) {
	s, r := fixture()
	n := int64(0)
	v := "0"
	return Aggregate{Identity: r.Identity, Card: s.cards[0], Period: &r.Period, PeriodSource: "persisted_capacity_period", CapacitySource: "approved_card_entitlement", Coverage: "complete", ActualCost: "0", CumulativeRequests: &n, CumulativeActualCost: &v, CumulativeValue: &v}, r.BusinessAt
}
func TestProjectionZeroAndOverflow(t *testing.T) {
	a, now := aggregateFixture()
	p, e := Project(a, now)
	if e != nil || p.ActualCostUSD == nil || *p.ActualCostUSD != 0 || p.Utilization == nil || *p.Utilization != 0 || p.ServiceExpiresAt != nil || p.Status != "known" {
		t.Fatal(p, e)
	}
	a.ActualCost = "140.2696732"
	p, e = Project(a, now)
	if e != nil || p.Status != "exhausted" || *p.Utilization <= 100 {
		t.Fatal(p, e)
	}
}
func TestProjectionCoverageMissingAndExpired(t *testing.T) {
	for _, kind := range []string{"pending", "unknown", "no-period", "no-capacity", "expired", "future", "stale-period", "expiry-no-source"} {
		t.Run(kind, func(t *testing.T) {
			a, now := aggregateFixture()
			switch kind {
			case "pending", "unknown":
				a.Coverage = kind
			case "no-period":
				a.Period = nil
			case "no-capacity":
				a.CapacitySource = ""
			case "expired":
				exp := now.Add(-time.Second)
				a.Card.ServiceExpiresAt = &exp
				a.ServiceExpirySource = "independent"
			case "future":
				a.Card.EffectiveAt = now.Add(time.Hour)
			case "stale-period":
				now = a.Period.End
			case "expiry-no-source":
				a.Card.ServiceExpiresAt = &now
			}
			p, e := Project(a, now)
			if e != nil {
				t.Fatal(e)
			}
			switch kind {
			case "pending", "unknown", "no-period", "stale-period":
				if p.ActualCostUSD != nil || p.Utilization != nil {
					t.Fatal(p)
				}
			case "no-capacity":
				if p.CapacityUSD != nil || p.Utilization != nil || p.Status != "unknown" {
					t.Fatal(p)
				}
			case "expired":
				if p.Status != "expired" {
					t.Fatal(p)
				}
			case "future":
				if p.Status != "not_effective" {
					t.Fatal(p)
				}
			case "expiry-no-source":
				if p.ServiceExpiresAt != nil {
					t.Fatal(p)
				}
			}
		})
	}
}
func TestProjectionJSONNoSupplyLeak(t *testing.T) {
	a, now := aggregateFixture()
	p, e := Project(a, now)
	if e != nil {
		t.Fatal(e)
	}
	b, e := json.Marshal(p)
	if e != nil {
		t.Fatal(e)
	}
	for _, forbidden := range []string{"routed_account", "executed_account", "api_key", "Antigravity", "counter_comparison", "retained"} {
		if strings.Contains(string(b), forbidden) {
			t.Fatal(string(b))
		}
	}
	var obj map[string]any
	if e = json.Unmarshal(b, &obj); e != nil || len(obj) != 23 {
		t.Fatal(len(obj), e)
	}
}
