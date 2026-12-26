package hosting

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestEstimateDynamicPolicy_FiltersNoisyCappedAndMultiUserSamples(t *testing.T) {
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	policyRaw, _ := json.Marshal([]PolicyVersion{{
		PolicyID: 1, PlanCode: "pro", Capacity5hUSD: 30, Capacity7dUSD: 200,
		EffectiveAt: now.Add(-30 * 24 * time.Hour), PublishedAt: now.Add(-30 * 24 * time.Hour),
		PublishedBy: "admin", EvidenceRef: "policy:pro:v1",
	}})

	t.Run("median_and_exclusions", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer db.Close()

		rows := sqlmock.NewRows([]string{
			"plan_code", "window_kind", "account_id", "window_reset_at",
			"u0", "u1", "t0", "t1", "actual_cost_usd", "distinct_users",
		}).
			// 3 clean samples: 12/0.40=30, 16/0.50=32, 10.20/0.30=34 -> median 32
			AddRow("pro", "5h", int64(1), now.Add(2*time.Hour), 0.10, 0.50, now.Add(-3*time.Hour), now.Add(-1*time.Hour), 12.0, 1).
			AddRow("pro", "5h", int64(2), now.Add(2*time.Hour), 0.10, 0.60, now.Add(-3*time.Hour), now.Add(-1*time.Hour), 16.0, 1).
			AddRow("pro", "5h", int64(3), now.Add(2*time.Hour), 0.20, 0.50, now.Add(-3*time.Hour), now.Add(-1*time.Hour), 10.20, 1).
			// tiny delta (0.05 < 0.15) -> small_delta
			AddRow("pro", "5h", int64(4), now.Add(2*time.Hour), 0.10, 0.15, now.Add(-3*time.Hour), now.Add(-1*time.Hour), 25.0, 1).
			// capped u1 >= 1.0 -> capped_utilization
			AddRow("pro", "5h", int64(5), now.Add(2*time.Hour), 0.20, 1.00, now.Add(-3*time.Hour), now.Add(-1*time.Hour), 40.0, 1).
			// multi-user account -> multi_user_account
			AddRow("pro", "5h", int64(6), now.Add(2*time.Hour), 0.10, 0.60, now.Add(-3*time.Hour), now.Add(-1*time.Hour), 50.0, 2)

		mock.ExpectQuery(`(?s)FROM hosting\.official_usage_sample`).
			WithArgs(now.Add(-14 * 24 * time.Hour)).
			WillReturnRows(rows)
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs(settingsKey).
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))

		recs, err := NewRuntime(db).EstimateDynamicPolicy(context.Background(), CalibrationInput{Now: now})
		if err != nil {
			t.Fatalf("EstimateDynamicPolicy error: %v", err)
		}
		if len(recs) != 1 {
			t.Fatalf("len(recs) = %d, want 1: %+v", len(recs), recs)
		}
		rec := recs[0]
		if rec.PlanCode != "pro" || rec.WindowKind != Window5h || rec.SampleCount != 3 || !rec.SufficientSamples || rec.Clamped {
			t.Fatalf("unexpected rec: %+v", rec)
		}
		if rec.MedianUSD == nil || *rec.MedianUSD != 32 || rec.RecommendedUSD == nil || *rec.RecommendedUSD != 32 {
			t.Fatalf("want median=32 recommended=32, got %+v", rec)
		}
		if rec.CurrentPolicyUSD == nil || *rec.CurrentPolicyUSD != 30 {
			t.Fatalf("want current_policy_usd=30, got %+v", rec.CurrentPolicyUSD)
		}
		if rec.ExcludedCounts["small_delta"] != 1 || rec.ExcludedCounts["capped_utilization"] != 1 || rec.ExcludedCounts["multi_user_account"] != 1 {
			t.Fatalf("unexpected excluded counts: %+v", rec.ExcludedCounts)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
	})

	t.Run("safety_clamping_upper_and_lower", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer db.Close()

		rows := sqlmock.NewRows([]string{
			"plan_code", "window_kind", "account_id", "window_reset_at",
			"u0", "u1", "t0", "t1", "actual_cost_usd", "distinct_users",
		}).
			// 3 samples for max/5h with implied 250 -> clamped to 150
			AddRow("max", "5h", int64(1), now, 0.10, 0.50, now.Add(-2*time.Hour), now.Add(-time.Hour), 100.0, 1).
			AddRow("max", "5h", int64(2), now, 0.10, 0.50, now.Add(-2*time.Hour), now.Add(-time.Hour), 100.0, 1).
			AddRow("max", "5h", int64(3), now, 0.10, 0.50, now.Add(-2*time.Hour), now.Add(-time.Hour), 100.0, 1).
			// 3 samples for pro/5h with implied 5 -> clamped to 10
			AddRow("pro", "5h", int64(4), now, 0.10, 0.50, now.Add(-2*time.Hour), now.Add(-time.Hour), 2.0, 1).
			AddRow("pro", "5h", int64(5), now, 0.10, 0.50, now.Add(-2*time.Hour), now.Add(-time.Hour), 2.0, 1).
			AddRow("pro", "5h", int64(6), now, 0.10, 0.50, now.Add(-2*time.Hour), now.Add(-time.Hour), 2.0, 1)

		mock.ExpectQuery(`(?s)FROM hosting\.official_usage_sample`).
			WithArgs(now.Add(-14 * 24 * time.Hour)).
			WillReturnRows(rows)
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs(settingsKey).
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs(settingsKey).
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))

		recs, err := NewRuntime(db).EstimateDynamicPolicy(context.Background(), CalibrationInput{Now: now})
		if err != nil {
			t.Fatalf("EstimateDynamicPolicy error: %v", err)
		}
		if len(recs) != 2 {
			t.Fatalf("len(recs) = %d, want 2", len(recs))
		}
		// Sorted by (plan_code, window_kind): max/5h then pro/5h
		if recs[0].PlanCode != "max" || !recs[0].Clamped || recs[0].RecommendedUSD == nil || *recs[0].RecommendedUSD != 150 {
			t.Fatalf("max/5h should clamp to 150: %+v", recs[0])
		}
		if recs[1].PlanCode != "pro" || !recs[1].Clamped || recs[1].RecommendedUSD == nil || *recs[1].RecommendedUSD != 10 {
			t.Fatalf("pro/5h should clamp to 10: %+v", recs[1])
		}
	})

	t.Run("insufficient_samples", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock.New: %v", err)
		}
		defer db.Close()

		rows := sqlmock.NewRows([]string{
			"plan_code", "window_kind", "account_id", "window_reset_at",
			"u0", "u1", "t0", "t1", "actual_cost_usd", "distinct_users",
		}).
			AddRow("pro", "7d", int64(1), now, 0.10, 0.40, now.Add(-24*time.Hour), now, 60.0, 1).
			AddRow("pro", "7d", int64(2), now, 0.10, 0.40, now.Add(-24*time.Hour), now, 60.0, 1)

		mock.ExpectQuery(`(?s)FROM hosting\.official_usage_sample`).
			WithArgs(now.Add(-14 * 24 * time.Hour)).
			WillReturnRows(rows)
		mock.ExpectQuery(`SELECT value FROM public\.settings WHERE key=\$1`).
			WithArgs(settingsKey).
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(string(policyRaw)))

		recs, err := NewRuntime(db).EstimateDynamicPolicy(context.Background(), CalibrationInput{Now: now})
		if err != nil {
			t.Fatalf("EstimateDynamicPolicy error: %v", err)
		}
		if len(recs) != 1 || recs[0].SufficientSamples || recs[0].RecommendedUSD != nil || recs[0].SampleCount != 2 {
			t.Fatalf("expected insufficient samples with nil recommendation, got %+v", recs)
		}
	})
}
