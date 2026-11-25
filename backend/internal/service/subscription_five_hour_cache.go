package service

import "time"

func (s *subscriptionCacheData) fiveHourUsageAt(now time.Time) float64 {
	if s.FiveHourWindowStart == nil || !now.Before(s.FiveHourWindowStart.Add(5*time.Hour)) {
		return 0
	}
	return s.FiveHourUsage
}
