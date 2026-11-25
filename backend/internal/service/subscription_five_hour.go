package service

import "time"

// FiveHourUsageAt uses a separate first-settled-request window, never the daily window.
func (s *UserSubscription) FiveHourUsageAt(now time.Time) float64 {
	if s.FiveHourWindowStart == nil || !now.Before(s.FiveHourWindowStart.Add(5*time.Hour)) {
		return 0
	}
	return s.FiveHourUsageUSD
}

// Use the repository's subscription-scoped capacity, never the API-key group snapshot.
func subscriptionQuotaGroup(sub *UserSubscription, group *Group) *Group {
	if sub != nil && sub.Group != nil && group != nil && sub.Group.ID == group.ID && sub.Group.HasFiveHourLimit() {
		return sub.Group
	}
	return group
}
func (s *UserSubscription) CheckFiveHourLimitAt(group *Group, cost float64, now time.Time) bool {
	return !group.HasFiveHourLimit() || s.FiveHourUsageAt(now)+cost <= *group.FiveHourLimitUSD
}
