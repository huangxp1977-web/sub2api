package fulfillment

import (
	"encoding/json"
	"time"
)

// Lifecycle is a separately versioned sibling of fulfillment.v1. It describes
// explicit operator-certified pre-window state only; it never authorizes usage,
// initializes shared_state, or derives readiness from missing/zero counters.
type Lifecycle struct {
	SchemaVersion string     `json:"schema_version"`
	Status        string     `json:"status"`
	Source        string     `json:"source"`
	Reference     *string    `json:"reference"`
	ObservedAt    *time.Time `json:"observed_at"`
}

// ProjectLifecycle accepts only explicit persistent evidence, corroborated by
// absence of any cycle/state/source/canonical history in this entitlement. A
// future initializer owns activation; a declaration cannot bypass its checks.
func ProjectLifecycle(raw string, pristine bool, effective time.Time, expires *time.Time, now time.Time) Lifecycle {
	p := Lifecycle{SchemaVersion: "fulfillment.lifecycle.v1", Status: "unknown", Source: "persisted_card_evidence"}
	var proof struct {
		Version    string    `json:"version"`
		Status     string    `json:"status"`
		Reference  string    `json:"reference"`
		ObservedAt time.Time `json:"observed_at"`
	}
	if !pristine || json.Unmarshal([]byte(raw), &proof) != nil || proof.Version != "1" || proof.Reference == "" || proof.ObservedAt.IsZero() || proof.ObservedAt.After(now) {
		return p
	}
	if proof.Status != "not_started" && proof.Status != "ready" {
		return p
	}
	if proof.Status == "ready" && (effective.IsZero() || now.Before(effective) || (expires != nil && !now.Before(*expires))) {
		return p
	}
	p.Status = proof.Status
	p.Reference = &proof.Reference
	p.ObservedAt = &proof.ObservedAt
	return p
}
