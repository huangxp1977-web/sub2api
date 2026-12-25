package hosting

import (
	"errors"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

func strPtr(s string) *string { return &s }

func TestResolvePolicyForPlanWindow_ExactMatchOverDefault(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	versions := []PolicyVersion{
		{
			PolicyID:      1,
			PlanCode:      "default",
			Capacity5hUSD: 30,
			Capacity7dUSD: 200,
			EffectiveAt:   t0,
			PublishedAt:   t0,
			PublishedBy:   "admin",
			EvidenceRef:   "policy:default:v1",
		},
		{
			PolicyID:      2,
			PlanCode:      "claude-max",
			Capacity5hUSD: 60,
			Capacity7dUSD: 400,
			EffectiveAt:   t0,
			PublishedAt:   t0,
			PublishedBy:   "admin",
			EvidenceRef:   "policy:max:v1",
		},
	}

	startsAt := t0.Add(time.Hour)
	for _, tc := range []struct {
		name     string
		planCode *string
		wantID   int64
		want5h   float64
		want7d   float64
	}{
		{name: "exact match", planCode: strPtr("claude-max"), wantID: 2, want5h: 60, want7d: 400},
		{name: "exact match trimmed", planCode: strPtr("  claude-max  "), wantID: 2, want5h: 60, want7d: 400},
		{name: "unknown plan falls back to default", planCode: strPtr("claude-pro"), wantID: 1, want5h: 30, want7d: 200},
		{name: "nil plan falls back to default", planCode: nil, wantID: 1, want5h: 30, want7d: 200},
		{name: "empty plan falls back to default", planCode: strPtr(""), wantID: 1, want5h: 30, want7d: 200},
		{name: "whitespace plan falls back to default", planCode: strPtr("   "), wantID: 1, want5h: 30, want7d: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolvePolicyForPlanWindow(versions, tc.planCode, startsAt, startsAt)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got == nil || got.PolicyID != tc.wantID || got.Capacity5hUSD != tc.want5h || got.Capacity7dUSD != tc.want7d {
				t.Fatalf("got %+v, want id=%d 5h=%v 7d=%v", got, tc.wantID, tc.want5h, tc.want7d)
			}
		})
	}
}

func TestResolvePolicyForPlanWindow_FailsClosedWhenMissingOrAmbiguous(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	base := func(id int64, plan string, eff, pub time.Time, cap5h, cap7d float64) PolicyVersion {
		return PolicyVersion{
			PolicyID:      id,
			PlanCode:      plan,
			Capacity5hUSD: cap5h,
			Capacity7dUSD: cap7d,
			EffectiveAt:   eff,
			PublishedAt:   pub,
			PublishedBy:   "admin",
			EvidenceRef:   "policy:test",
		}
	}

	startsAt := t0.Add(2 * time.Hour)
	observedAt := t0.Add(3 * time.Hour)

	t.Run("no default and no exact match", func(t *testing.T) {
		versions := []PolicyVersion{base(1, "claude-pro", t0, t0, 30, 200)}
		for _, plan := range []*string{strPtr("claude-max"), nil} {
			if _, err := resolvePolicyForPlanWindow(versions, plan, startsAt, observedAt); !errors.Is(err, ErrNoPolicy) {
				t.Fatalf("plan=%v: got err=%v, want ErrNoPolicy", plan, err)
			}
		}
	})

	t.Run("conflicting exact plan versions at same effective_at fails closed even with default", func(t *testing.T) {
		versions := []PolicyVersion{
			base(1, "default", t0, t0, 30, 200),
			base(2, "claude-max", t0, t0, 60, 400),
			base(3, "claude-max", t0, t0.Add(time.Minute), 70, 500),
		}
		if _, err := resolvePolicyForPlanWindow(versions, strPtr("claude-max"), startsAt, observedAt); !errors.Is(err, ErrNoPolicy) {
			t.Fatalf("got err=%v, want ErrNoPolicy", err)
		}
	})

	t.Run("conflicting default versions at same effective_at fails closed", func(t *testing.T) {
		versions := []PolicyVersion{
			base(1, "default", t0, t0, 30, 200),
			base(2, "default", t0, t0.Add(time.Minute), 35, 220),
		}
		if _, err := resolvePolicyForPlanWindow(versions, nil, startsAt, observedAt); !errors.Is(err, ErrNoPolicy) {
			t.Fatalf("got err=%v, want ErrNoPolicy", err)
		}
	})

	t.Run("published_at after observedAt is filtered when observedAt is non-zero", func(t *testing.T) {
		versions := []PolicyVersion{
			base(1, "default", t0, observedAt.Add(time.Second), 30, 200),
		}
		if _, err := resolvePolicyForPlanWindow(versions, nil, startsAt, observedAt); !errors.Is(err, ErrNoPolicy) {
			t.Fatalf("non-zero observedAt: got err=%v, want ErrNoPolicy", err)
		}
		got, err := resolvePolicyForPlanWindow(versions, nil, startsAt, time.Time{})
		if err != nil || got == nil || got.PolicyID != 1 {
			t.Fatalf("zero observedAt should ignore published_at filter: got %+v, err=%v", got, err)
		}
	})

	t.Run("exact plan published after observedAt falls back to visible default", func(t *testing.T) {
		versions := []PolicyVersion{
			base(1, "default", t0, t0, 30, 200),
			base(2, "claude-max", t0, observedAt.Add(time.Second), 60, 400),
		}
		got, err := resolvePolicyForPlanWindow(versions, strPtr("claude-max"), startsAt, observedAt)
		if err != nil || got == nil || got.PolicyID != 1 {
			t.Fatalf("got %+v, err=%v; want default id=1", got, err)
		}
	})

	t.Run("effective_at after startsAt is filtered", func(t *testing.T) {
		versions := []PolicyVersion{
			base(1, "default", startsAt.Add(time.Second), t0, 30, 200),
		}
		if _, err := resolvePolicyForPlanWindow(versions, nil, startsAt, observedAt); !errors.Is(err, ErrNoPolicy) {
			t.Fatalf("got err=%v, want ErrNoPolicy", err)
		}
	})

	t.Run("latest effective_at wins without ambiguity", func(t *testing.T) {
		versions := []PolicyVersion{
			base(1, "default", t0, t0, 30, 200),
			base(2, "default", t0.Add(time.Hour), t0.Add(time.Hour), 35, 250),
		}
		got, err := resolvePolicyForPlanWindow(versions, nil, startsAt, observedAt)
		if err != nil || got == nil || got.PolicyID != 2 || got.Capacity5hUSD != 35 {
			t.Fatalf("got %+v, err=%v; want id=2", got, err)
		}
	})

	t.Run("invalid capacities fail closed without falling back", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			cap5h float64
			cap7d float64
		}{
			{name: "zero 5h", cap5h: 0, cap7d: 200},
			{name: "negative 5h", cap5h: -1, cap7d: 200},
			{name: "tiny 5h", cap5h: 0.00000000004, cap7d: 200},
			{name: "overflow 5h", cap5h: 1e10, cap7d: 200},
			{name: "nan 5h", cap5h: math.NaN(), cap7d: 200},
			{name: "inf 5h", cap5h: math.Inf(1), cap7d: 200},
			{name: "zero 7d", cap5h: 30, cap7d: 0},
			{name: "overflow 7d", cap5h: 30, cap7d: 1e10},
			{name: "nan 7d", cap5h: 30, cap7d: math.NaN()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				versions := []PolicyVersion{
					base(1, "default", t0, t0, 30, 200),
					base(2, "claude-max", t0, t0, tc.cap5h, tc.cap7d),
				}
				if _, err := resolvePolicyForPlanWindow(versions, strPtr("claude-max"), startsAt, observedAt); !errors.Is(err, ErrNoPolicy) {
					t.Fatalf("%s: got err=%v, want ErrNoPolicy", tc.name, err)
				}
			})
		}
	})

	t.Run("missing required metadata fails closed", func(t *testing.T) {
		cases := []struct {
			name string
			mod  func(*PolicyVersion)
		}{
			{name: "policy_id zero", mod: func(v *PolicyVersion) { v.PolicyID = 0 }},
			{name: "effective_at zero", mod: func(v *PolicyVersion) { v.EffectiveAt = time.Time{} }},
			{name: "published_at zero", mod: func(v *PolicyVersion) { v.PublishedAt = time.Time{} }},
			{name: "published_by blank", mod: func(v *PolicyVersion) { v.PublishedBy = "  " }},
			{name: "evidence_ref blank", mod: func(v *PolicyVersion) { v.EvidenceRef = "" }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				v := base(1, "default", t0, t0, 30, 200)
				tc.mod(&v)
				if _, err := resolvePolicyForPlanWindow([]PolicyVersion{v}, nil, startsAt, observedAt); !errors.Is(err, ErrNoPolicy) {
					t.Fatalf("%s: got err=%v, want ErrNoPolicy", tc.name, err)
				}
			})
		}
	})
}

func TestHostingRepoHasNoPolicyTraceEnv(t *testing.T) {
	data, err := os.ReadFile("repo.go")
	if err != nil {
		t.Fatalf("read repo.go: %v", err)
	}
	if strings.Contains(string(data), "HOSTING_POLICY_TRACE") {
		t.Fatal("repo.go must not contain HOSTING_POLICY_TRACE")
	}
}
