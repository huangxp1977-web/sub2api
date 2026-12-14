package fulfillment

import (
	"fmt"
	"testing"
	"time"
)

func TestExplicitLifecycleNeverInfersReadiness(t *testing.T) {
	now := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	proof := func(status string) string {
		return fmt.Sprintf(`{"version":"1","status":%q,"reference":"fixture:approval","observed_at":%q}`, status, now.Add(-time.Second).Format(time.RFC3339Nano))
	}
	for _, tc := range []struct {
		name, raw string
		pristine  bool
		effective time.Time
		expires   *time.Time
		want      string
	}{
		{"missing", "null", true, now, nil, "unknown"},
		{"zero", "{}", true, now, nil, "unknown"},
		{"explicit not started", proof("not_started"), true, now, nil, "not_started"},
		{"explicit ready", proof("ready"), true, now, nil, "ready"},
		{"history exists", proof("ready"), false, now, nil, "unknown"},
		{"future effective", proof("ready"), true, now.Add(time.Second), nil, "unknown"},
		{"expired", proof("ready"), true, now, &now, "unknown"},
		{"unsupported", proof("active"), true, now, nil, "unknown"},
		{"no reference", `{"version":"1","status":"ready","observed_at":"2026-11-16T00:00:00Z"}`, true, now, nil, "unknown"},
		{"future observation", `{"version":"1","status":"ready","reference":"x","observed_at":"2026-11-18T00:00:00Z"}`, true, now, nil, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := ProjectLifecycle(tc.raw, tc.pristine, tc.effective, tc.expires, now)
			if p.Status != tc.want {
				t.Fatalf("%+v", p)
			}
			if p.Status == "unknown" && (p.Reference != nil || p.ObservedAt != nil) {
				t.Fatal("untrusted evidence leaked")
			}
		})
	}
}
