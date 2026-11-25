package service

import (
	"math"
	"time"
)

// Month entitlement is frozen on the order; edits to the live plan cannot change it.
// Historical orders without a month snapshot retain their recorded day entitlement.
func paymentCalendarMonths(snapshot map[string]any) int {
	value, ok := snapshot["subscription_calendar_months"]
	if !ok {
		return 0
	}
	var n float64
	switch v := value.(type) {
	case int:
		n = float64(v)
	case float64:
		n = v
	default:
		return 0
	}
	if n < 1 || n > 120 || math.Trunc(n) != n {
		return 0
	}
	return int(n)
}

func addCalendarMonths(start time.Time, months int) time.Time {
	y, m, d := start.Date()
	next := time.Date(y, m+time.Month(months), 1, start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), start.Location())
	last := next.AddDate(0, 1, -1).Day()
	if d > last {
		d = last
	}
	return time.Date(next.Year(), next.Month(), d, start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), start.Location())
}
