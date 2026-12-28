package hosting

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// OfficialUsageSample captures one observed native Claude 5h or 7d utilization
// reading anchored by its official window reset timestamp.
type OfficialUsageSample struct {
	AccountID     int64      `json:"account_id"`
	PlanCode      string     `json:"plan_code"`
	WindowKind    WindowKind `json:"window_kind"`
	WindowResetAt time.Time  `json:"window_reset_at"`
	Utilization   float64    `json:"utilization"`
	SampledAt     time.Time  `json:"sampled_at"`
	Source        string     `json:"source"`
}

// CalibrationInput controls the dynamic 5h/7d quota estimator parameters.
type CalibrationInput struct {
	Now                 time.Time
	LookbackDays        int
	MinUtilizationDelta float64
	MinSamples          int
	Min5hUSD            float64
	Max5hUSD            float64
	Min7dUSD            float64
	Max7dUSD            float64
}

// CalibrationRecommendation is the read-only dynamic calibration output for one
// (plan_code, window_kind) bucket.
type CalibrationRecommendation struct {
	PlanCode          string         `json:"plan_code"`
	WindowKind        WindowKind     `json:"window_kind"`
	SampleCount       int            `json:"sample_count"`
	SufficientSamples bool           `json:"sufficient_samples"`
	MedianUSD         *float64       `json:"median_usd"`
	P25USD            *float64       `json:"p25_usd"`
	P75USD            *float64       `json:"p75_usd"`
	RecommendedUSD    *float64       `json:"recommended_usd"`
	Clamped           bool           `json:"clamped"`
	CurrentPolicyUSD  *float64       `json:"current_policy_usd"`
	ExcludedCounts    map[string]int `json:"excluded_counts"`
}

func (in CalibrationInput) normalized() CalibrationInput {
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	in.Now = in.Now.UTC().Truncate(time.Microsecond)
	if in.LookbackDays <= 0 {
		in.LookbackDays = 14
	}
	if in.LookbackDays > 90 {
		in.LookbackDays = 90
	}
	if !finiteWindowAmount(in.MinUtilizationDelta) || in.MinUtilizationDelta <= 0 || in.MinUtilizationDelta >= 1 {
		in.MinUtilizationDelta = 0.15
	}
	if in.MinSamples <= 0 {
		in.MinSamples = 3
	}
	if !finiteWindowAmount(in.Min5hUSD) || in.Min5hUSD <= 0 {
		in.Min5hUSD = 10
	}
	if !finiteWindowAmount(in.Max5hUSD) || in.Max5hUSD <= 0 {
		in.Max5hUSD = 150
	}
	if in.Min5hUSD > in.Max5hUSD {
		in.Min5hUSD, in.Max5hUSD = 10, 150
	}
	if !finiteWindowAmount(in.Min7dUSD) || in.Min7dUSD <= 0 {
		in.Min7dUSD = 60
	}
	if !finiteWindowAmount(in.Max7dUSD) || in.Max7dUSD <= 0 {
		in.Max7dUSD = 1000
	}
	if in.Min7dUSD > in.Max7dUSD {
		in.Min7dUSD, in.Max7dUSD = 60, 1000
	}
	return in
}

// RecordOfficialUsageSample appends one native Claude utilization observation.
func (r *Runtime) RecordOfficialUsageSample(ctx context.Context, s OfficialUsageSample) error {
	if r == nil || r.qu == nil {
		return fmt.Errorf("hosting record official sample: runtime is not configured")
	}
	if s.AccountID <= 0 {
		return fmt.Errorf("hosting record official sample: invalid account_id %d", s.AccountID)
	}
	if s.WindowKind != Window5h && s.WindowKind != Window7d {
		return fmt.Errorf("hosting record official sample: invalid window_kind %q", s.WindowKind)
	}
	if s.WindowResetAt.IsZero() {
		return fmt.Errorf("hosting record official sample: window_reset_at required")
	}
	if !finiteWindowAmount(s.Utilization) || s.Utilization < 0 || s.Utilization > 2 {
		return fmt.Errorf("hosting record official sample: invalid utilization %v", s.Utilization)
	}
	plan := strings.ToLower(strings.TrimSpace(s.PlanCode))
	if plan == "" {
		plan = "default"
	}
	source := strings.TrimSpace(s.Source)
	if source == "" {
		source = "passive_header"
	}
	sampledAt := s.SampledAt
	if sampledAt.IsZero() {
		sampledAt = time.Now().UTC()
	}

	_, err := r.qu.ExecContext(ctx,
		`INSERT INTO hosting.official_usage_sample
			(account_id, plan_code, window_kind, window_reset_at, utilization, sampled_at, source)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		s.AccountID, plan, string(s.WindowKind), s.WindowResetAt.UTC(), s.Utilization, sampledAt.UTC(), source,
	)
	return err
}

// EstimateDynamicPolicy computes read-only median 5h/7d USD capacity
// recommendations from official Claude utilization deltas and native usage_logs.actual_cost.
func (r *Runtime) EstimateDynamicPolicy(ctx context.Context, in CalibrationInput) ([]CalibrationRecommendation, error) {
	if r == nil || r.qu == nil {
		return nil, fmt.Errorf("hosting calibration: runtime is not configured")
	}
	in = in.normalized()
	cutoff := in.Now.Add(-time.Duration(in.LookbackDays) * 24 * time.Hour)

	rows, err := r.qu.QueryContext(ctx, `WITH bounds AS (
		SELECT
			s.plan_code,
			s.window_kind,
			s.account_id,
			s.window_reset_at,
			(ARRAY_AGG(s.utilization ORDER BY s.sampled_at ASC, s.sample_id ASC))[1] AS u0,
			(ARRAY_AGG(s.utilization ORDER BY s.sampled_at DESC, s.sample_id DESC))[1] AS u1,
			MIN(s.sampled_at) AS t0,
			MAX(s.sampled_at) AS t1
		FROM hosting.official_usage_sample s
		WHERE s.sampled_at >= $1
		GROUP BY s.plan_code, s.window_kind, s.account_id, s.window_reset_at
		HAVING COUNT(*) >= 2
	)
	SELECT
		b.plan_code,
		b.window_kind,
		b.account_id,
		b.window_reset_at,
		b.u0,
		b.u1,
		b.t0,
		b.t1,
		COALESCE(SUM(u.actual_cost), 0) AS actual_cost_usd,
		COUNT(DISTINCT u.user_id)::int AS distinct_users
	FROM bounds b
	LEFT JOIN public.usage_logs u
		ON u.account_id = b.account_id
		AND u.created_at >= b.t0
		AND u.created_at <= b.t1
	GROUP BY b.plan_code, b.window_kind, b.account_id, b.window_reset_at, b.u0, b.u1, b.t0, b.t1`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("hosting calibration query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	type bucketKey struct {
		plan string
		kind WindowKind
	}
	type bucket struct {
		values   []float64
		excluded map[string]int
	}
	buckets := make(map[bucketKey]*bucket)
	getBucket := func(plan string, kind WindowKind) *bucket {
		k := bucketKey{plan: plan, kind: kind}
		b := buckets[k]
		if b == nil {
			b = &bucket{excluded: make(map[string]int)}
			buckets[k] = b
		}
		return b
	}

	for rows.Next() {
		var (
			plan          string
			kindStr       string
			accountID     int64
			resetAt       time.Time
			u0, u1        float64
			t0, t1        time.Time
			actualCostUSD float64
			distinctUsers int
		)
		if err := rows.Scan(&plan, &kindStr, &accountID, &resetAt, &u0, &u1, &t0, &t1, &actualCostUSD, &distinctUsers); err != nil {
			return nil, fmt.Errorf("hosting calibration scan: %w", err)
		}
		kind := WindowKind(kindStr)
		if kind != Window5h && kind != Window7d {
			continue
		}
		plan = strings.ToLower(strings.TrimSpace(plan))
		if plan == "" {
			plan = "default"
		}
		b := getBucket(plan, kind)

		if u1 >= 1.0 {
			b.excluded["capped_utilization"]++
			continue
		}
		delta := u1 - u0
		if !finiteWindowAmount(delta) || delta < in.MinUtilizationDelta {
			b.excluded["small_delta"]++
			continue
		}
		if distinctUsers > 1 {
			b.excluded["multi_user_account"]++
			continue
		}
		if !finiteWindowAmount(actualCostUSD) || actualCostUSD <= 0 {
			b.excluded["non_positive_cost"]++
			continue
		}
		implied := actualCostUSD / delta
		if !finiteWindowAmount(implied) || implied <= 0 {
			b.excluded["non_positive_cost"]++
			continue
		}
		b.values = append(b.values, implied)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hosting calibration rows: %w", err)
	}

	keys := make([]bucketKey, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].plan != keys[j].plan {
			return keys[i].plan < keys[j].plan
		}
		return keys[i].kind < keys[j].kind
	})

	out := make([]CalibrationRecommendation, 0, len(keys))
	for _, k := range keys {
		b := buckets[k]
		sort.Float64s(b.values)

		rec := CalibrationRecommendation{
			PlanCode:       k.plan,
			WindowKind:     k.kind,
			SampleCount:    len(b.values),
			ExcludedCounts: b.excluded,
		}

		planCopy := k.plan
		if curCap, err := r.CapacityForPlanWindow(ctx, &planCopy, in.Now, k.kind); err == nil && curCap != nil {
			v := *curCap
			rec.CurrentPolicyUSD = &v
		} else if err != nil && !errors.Is(err, ErrNoPolicy) {
			return nil, err
		}

		if len(b.values) > 0 {
			med := percentileSorted(b.values, 0.50)
			p25 := percentileSorted(b.values, 0.25)
			p75 := percentileSorted(b.values, 0.75)
			rec.MedianUSD = &med
			rec.P25USD = &p25
			rec.P75USD = &p75

			if len(b.values) >= in.MinSamples {
				rec.SufficientSamples = true
				minCap, maxCap := in.Min5hUSD, in.Max5hUSD
				if k.kind == Window7d {
					minCap, maxCap = in.Min7dUSD, in.Max7dUSD
				}
				rounded := math.Round(med)
				clampedVal := rounded
				if clampedVal < minCap {
					clampedVal = minCap
					rec.Clamped = true
				} else if clampedVal > maxCap {
					clampedVal = maxCap
					rec.Clamped = true
				}
				rec.RecommendedUSD = &clampedVal
			}
		}
		out = append(out, rec)
	}
	return out, nil
}

func percentileSorted(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := p * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return math.Round(sorted[lo]*100) / 100
	}
	val := sorted[lo] + (pos-float64(lo))*(sorted[hi]-sorted[lo])
	return math.Round(val*100) / 100
}
