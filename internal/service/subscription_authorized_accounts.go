package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
)

// UsageWindowInfo is a retained-ledger projection, not an upstream probe or a
// mutation of the admission counters. Unknown is represented by null, never zero.
type UsageWindowInfo struct {
	UsageUSD         *float64 `json:"usage_usd"`
	ActualCostUSD    *float64 `json:"actual_cost_usd"`
	TotalCostUSD     *float64 `json:"total_cost_usd"`
	Requests         *int64   `json:"requests"`
	LimitUSD         *float64 `json:"limit_usd"`
	Utilization      *float64 `json:"utilization"`
	WindowStart      *string  `json:"window_start"`
	ResetsAt         *string  `json:"resets_at"`
	RemainingSeconds int64    `json:"remaining_seconds"`
	Scope            string   `json:"scope"`
	Status           string   `json:"status"`
	UsageCostField   string   `json:"usage_cost_field"`
	Source           string   `json:"source"`
}

type SubscriptionWeeklyQuota struct {
	Source         string   `json:"source"`
	Scope          string   `json:"scope"`
	PoolID         string   `json:"pool_id"`
	SubscriptionID int64    `json:"subscription_id"`
	GroupID        int64    `json:"group_id"`
	UsageUSD       *float64 `json:"usage_usd"`
	LimitUSD       *float64 `json:"limit_usd"`
	WindowStart    *string  `json:"window_start"`
	AccountCount   *int64   `json:"account_count"`
}

// AuthorizedUpstreamUsage contains only observed upstream windows, never ledger estimates.
type AuthorizedUpstreamUsage struct {
	FiveHour  *UsageWindowInfo `json:"five_hour"`
	SevenDay  *UsageWindowInfo `json:"seven_day"`
	Source    string           `json:"source"`
	UpdatedAt *string          `json:"updated_at"`
}

type UserAuthorizedAccountUsage struct {
	FulfillmentLifecycle    *fulfillment.Lifecycle   `json:"fulfillment_lifecycle,omitempty"`
	Fulfillment             *fulfillment.Projection  `json:"fulfillment,omitempty"`
	UpstreamUsage           *AuthorizedUpstreamUsage `json:"upstream_usage"`
	AccountID               int64                    `json:"account_id"`
	SubscriptionID          int64                    `json:"subscription_id"`
	GroupID                 int64                    `json:"group_id"`
	Name                    string                   `json:"name"`
	Platform                string                   `json:"platform"`
	Status                  string                   `json:"status"`
	PlanType                *string                  `json:"plan_type"`
	SubscriptionCreatedAt   *string                  `json:"subscription_created_at"`
	CumulativeRequests      *int64                   `json:"cumulative_requests"`
	CumulativeValueUSD      *float64                 `json:"cumulative_value_usd"`
	CumulativeActualCostUSD *float64                 `json:"cumulative_actual_cost_usd"`
	CumulativeScope         string                   `json:"cumulative_scope"`
	SubscriptionWeeklyQuota *SubscriptionWeeklyQuota `json:"subscription_weekly_quota"`
	FiveHour                *UsageWindowInfo         `json:"five_hour"`
	SevenDay                *UsageWindowInfo         `json:"seven_day"`
	ServiceExpiresAt        *string                  `json:"service_expires_at"`
	UpdatedAt               *string                  `json:"updated_at"`
	Source                  string                   `json:"source"`
	IsStale                 bool                     `json:"is_stale"`
}

type LedgerPeriodUsage struct {
	Requests      int64   `json:"requests"`
	TotalCostUSD  float64 `json:"total_cost_usd"`
	ActualCostUSD float64 `json:"actual_cost_usd"`
}

type LedgerUnassignedUsage struct {
	Reason        string            `json:"reason"`
	ServicePeriod LedgerPeriodUsage `json:"service_period"`
	SevenDay      *UsageWindowInfo  `json:"seven_day"`
}

type LedgerCounterComparison struct {
	CounterUSD          float64  `json:"counter_usd"`
	LedgerActualCostUSD *float64 `json:"ledger_actual_cost_usd"`
	DeltaUSD            *float64 `json:"delta_usd"`
	Discrepancy         *bool    `json:"discrepancy"`
	// Expired counters are retained as evidence, not compared with a new zero window.
	Status string `json:"status"`
}

type AuthorizedSubscriptionSummary struct {
	SubscriptionID          int64                              `json:"subscription_id"`
	GroupID                 int64                              `json:"group_id"`
	StartsAt                string                             `json:"starts_at"`
	ExpiresAt               string                             `json:"expires_at"`
	AccountCount            int64                              `json:"account_count"`
	CumulativeRequests      int64                              `json:"cumulative_requests"`
	CumulativeValueUSD      float64                            `json:"cumulative_value_usd"`
	CumulativeActualCostUSD float64                            `json:"cumulative_actual_cost_usd"`
	CumulativeScope         string                             `json:"cumulative_scope"`
	LedgerCoverage          string                             `json:"ledger_coverage"`
	AttributionComplete     bool                               `json:"attribution_complete"`
	SevenDay                *UsageWindowInfo                   `json:"seven_day"`
	UnassignedUsage         LedgerUnassignedUsage              `json:"unassigned_usage"`
	CounterComparison       map[string]LedgerCounterComparison `json:"counter_comparison"`
}

type AuthorizedAccountsUsageProjection struct {
	Accounts              []UserAuthorizedAccountUsage    `json:"accounts"`
	SubscriptionSummaries []AuthorizedSubscriptionSummary `json:"subscription_summaries"`
}

// Keep the three retained subscription readers aligned with the native
// subscription billing modes. Each query still applies its own eligibility rules.
const subscriptionBillingGroupSQL = `g.subscription_type IN ('` + SubscriptionTypeSubscription + `','` + SubscriptionTypeHosting + `')`

// All entitlements and ledger aggregates come from one PostgreSQL statement and
// therefore one MVCC snapshot. No status/schedulable filter is applied to cards.
// NULL subscription IDs are admitted only when the user/group/time identifies a
// unique historical subscription (including soft-deleted historical records).
const authorizedAccountsLedgerQuery = `
WITH entitled AS (
 SELECT us.id, us.user_id, us.group_id, us.starts_at, us.expires_at,
        us.weekly_window_start, us.weekly_usage_usd, g.weekly_limit_usd AS week_limit
 FROM user_subscriptions us JOIN groups g ON g.id=us.group_id
 WHERE us.user_id=$1 AND us.status='active' AND us.deleted_at IS NULL
   AND us.starts_at <= $2 AND us.expires_at > $2
   AND g.deleted_at IS NULL AND g.status='active'
   AND EXISTS (SELECT 1 FROM users u WHERE u.id=$1 AND u.status='active' AND u.deleted_at IS NULL)
   AND (` + subscriptionBillingGroupSQL + ` OR (g.subscription_type='standard' AND EXISTS (SELECT 1 FROM user_allowed_groups uag WHERE uag.user_id=$1 AND uag.group_id=g.id)))
), cards AS (
 SELECT e.id AS sub_id, a.id, a.platform, a.status,
 COALESCE(NULLIF(a.credentials->>'email_address',''),NULLIF(a.extra->>'email_address',''),a.name) AS name,
 NULLIF(a.credentials->>'plan_type','') AS plan_type,
 NULLIF(a.credentials->>'subscription_created_at','') AS subscription_created_at,
 a.extra, a.session_window_end, a.expires_at
 FROM entitled e JOIN account_groups ag ON ag.group_id=e.group_id
 JOIN accounts a ON a.id=ag.account_id
 WHERE a.deleted_at IS NULL AND lower(a.platform) IN ('anthropic','claude') AND a.type='oauth'
), scoped AS (
 SELECT e.id AS sub_id, l.account_id, l.created_at, l.total_cost, l.actual_cost, e.group_id
 FROM entitled e JOIN usage_logs l ON l.user_id=e.user_id AND l.group_id=e.group_id
   AND l.created_at>=e.starts_at AND l.created_at<e.expires_at AND l.created_at<=$2
 WHERE l.subscription_id=e.id OR (l.subscription_id IS NULL AND NOT EXISTS (
   SELECT 1 FROM user_subscriptions other WHERE other.user_id=e.user_id AND other.group_id=e.group_id
     AND other.id<>e.id AND other.starts_at<=l.created_at AND other.expires_at>l.created_at
 ))
), attributed AS (
 SELECT l.*, COALESCE(
   (SELECT c.id FROM cards c WHERE c.sub_id=l.sub_id AND c.id=l.account_id),
   (SELECT c.id FROM cards c
    JOIN account_groups ag ON ag.account_id = c.id AND ag.group_id = l.group_id
    WHERE c.sub_id = l.sub_id
    ORDER BY (ag.created_at <= l.created_at) DESC, ag.created_at ASC, c.id ASC
    LIMIT 1)
 ) AS card_id FROM scoped l
), buckets AS (
 SELECT l.sub_id, l.card_id,
 count(*) AS requests, COALESCE(sum(l.total_cost),0) AS total, COALESCE(sum(l.actual_cost),0) AS actual,
 count(*) FILTER (WHERE l.created_at>=e.weekly_window_start AND l.created_at<e.weekly_window_start+interval '7 days') AS week_requests,
 COALESCE(sum(l.total_cost) FILTER (WHERE l.created_at>=e.weekly_window_start AND l.created_at<e.weekly_window_start+interval '7 days'),0) AS week_total,
 COALESCE(sum(l.actual_cost) FILTER (WHERE l.created_at>=e.weekly_window_start AND l.created_at<e.weekly_window_start+interval '7 days'),0) AS week_actual
 FROM attributed l JOIN entitled e ON e.id=l.sub_id GROUP BY l.sub_id,l.card_id
)
SELECT e.id,e.group_id,e.starts_at,e.expires_at,e.weekly_window_start,
 e.week_limit,e.weekly_usage_usd,
 COALESCE((SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id) FROM cards c WHERE c.sub_id=e.id),'[]'::jsonb),
 COALESCE((SELECT jsonb_agg(to_jsonb(b)) FROM buckets b WHERE b.sub_id=e.id),'[]'::jsonb)
FROM entitled e ORDER BY e.id`

// Standard inventory query for explicit allowed standard groups without subscription:
// Returns card identities and upstream snapshots, never synthetic subscription ledgers.
const authorizedStandardInventoryQuery = `
SELECT a.id, g.id AS group_id, a.platform, a.status,
 COALESCE(NULLIF(a.credentials->>'email_address',''),NULLIF(a.extra->>'email_address',''),a.name) AS name,
 NULLIF(a.credentials->>'plan_type','') AS plan_type,
 NULLIF(a.credentials->>'subscription_created_at','') AS subscription_created_at,
 to_jsonb(a.extra) AS extra, a.session_window_end
FROM user_allowed_groups uag
JOIN groups g ON g.id = uag.group_id
JOIN account_groups ag ON ag.group_id = g.id
JOIN accounts a ON a.id = ag.account_id
WHERE uag.user_id = $1
  AND g.subscription_type = 'standard' AND g.status = 'active' AND g.deleted_at IS NULL
  AND a.deleted_at IS NULL AND lower(a.platform) IN ('anthropic','claude') AND a.type='oauth'
  AND EXISTS (SELECT 1 FROM users u WHERE u.id = $1 AND u.status = 'active' AND u.deleted_at IS NULL)
ORDER BY a.id ASC`

type authorizedLedgerCard struct {
	Extra                 map[string]any `json:"extra"`
	SessionWindowEnd      *time.Time     `json:"session_window_end"`
	ExpiresAt             *time.Time     `json:"expires_at"`
	ID                    int64          `json:"id"`
	Name                  string         `json:"name"`
	Platform              string         `json:"platform"`
	Status                string         `json:"status"`
	PlanType              *string        `json:"plan_type"`
	SubscriptionCreatedAt *string        `json:"subscription_created_at"`
}

type authorizedLedgerBucket struct {
	CardID       *int64  `json:"card_id"`
	Requests     int64   `json:"requests"`
	Total        float64 `json:"total"`
	Actual       float64 `json:"actual"`
	WeekRequests int64   `json:"week_requests"`
	WeekTotal    float64 `json:"week_total"`
	WeekActual   float64 `json:"week_actual"`
}

type authorizedLedgerSubscription struct {
	ID, GroupID         int64
	StartsAt, ExpiresAt time.Time
	WeekStart           *time.Time
	WeekLimit           *float64
	WeekCounter         float64
	Cards               []authorizedLedgerCard
	Buckets             []authorizedLedgerBucket
}

// Compatibility wrapper: callers wanting the mother-card ledger must use the
// projection method rather than reconstructing it by summing filtered accounts.
func (s *SubscriptionService) ListAuthorizedAccountsUsage(ctx context.Context, userID int64, targetAccountID *int64) ([]UserAuthorizedAccountUsage, error) {
	result, err := s.ListAuthorizedAccountsUsageProjection(ctx, userID, targetAccountID)
	if err != nil {
		return nil, err
	}
	return result.Accounts, nil
}

func (s *SubscriptionService) ListAuthorizedAccountsUsageProjection(ctx context.Context, userID int64, targetAccountID *int64) (*AuthorizedAccountsUsageProjection, error) {
	if s.entClient == nil {
		return nil, fmt.Errorf("database client unavailable")
	}
	if userID <= 0 || (targetAccountID != nil && *targetAccountID <= 0) {
		return nil, fmt.Errorf("invalid authorized account scope")
	}
	now := time.Now().UTC()
	rows, err := s.entClient.QueryContext(ctx, authorizedAccountsLedgerQuery, userID, now)
	if err != nil {
		return nil, fmt.Errorf("query authorized ledger: %w", err)
	}
	defer rows.Close()
	subs := []authorizedLedgerSubscription{}
	for rows.Next() {
		var sub authorizedLedgerSubscription
		var cards, buckets []byte
		if err := rows.Scan(&sub.ID, &sub.GroupID, &sub.StartsAt, &sub.ExpiresAt, &sub.WeekStart, &sub.WeekLimit, &sub.WeekCounter, &cards, &buckets); err != nil {
			return nil, fmt.Errorf("scan authorized ledger: %w", err)
		}
		if err := json.Unmarshal(cards, &sub.Cards); err != nil {
			return nil, fmt.Errorf("decode ledger cards: %w", err)
		}
		if err := json.Unmarshal(buckets, &sub.Buckets); err != nil {
			return nil, fmt.Errorf("decode ledger buckets: %w", err)
		}
		subs = append(subs, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read authorized ledger: %w", err)
	}
	result := projectAuthorizedLedger(subs, targetAccountID, now)

	// In addition, query standard inventory for explicit allowed groups without subscription:
	stdRows, err := s.entClient.QueryContext(ctx, authorizedStandardInventoryQuery, userID)
	if err != nil {
		return nil, fmt.Errorf("query authorized standard inventory: %w", err)
	}
	defer stdRows.Close()

	existingAccounts := make(map[int64]bool)
	for _, acc := range result.Accounts {
		existingAccounts[acc.AccountID] = true
	}

	for stdRows.Next() {
		var (
			card     authorizedLedgerCard
			groupID  int64
			extraRaw []byte
		)
		if err := stdRows.Scan(&card.ID, &groupID, &card.Platform, &card.Status, &card.Name, &card.PlanType, &card.SubscriptionCreatedAt, &extraRaw, &card.SessionWindowEnd); err != nil {
			return nil, fmt.Errorf("scan authorized standard inventory: %w", err)
		}
		if len(extraRaw) > 0 {
			_ = json.Unmarshal(extraRaw, &card.Extra)
		}
		if targetAccountID != nil && card.ID != *targetAccountID {
			continue
		}
		if existingAccounts[card.ID] {
			continue
		}
		existingAccounts[card.ID] = true

		result.Accounts = append(result.Accounts, UserAuthorizedAccountUsage{
			UpstreamUsage:         authorizedUpstreamSnapshot(card, now),
			AccountID:             card.ID,
			SubscriptionID:        0,
			GroupID:               groupID,
			Name:                  strings.TrimSpace(card.Name),
			Platform:              card.Platform,
			Status:                card.Status,
			PlanType:              card.PlanType,
			SubscriptionCreatedAt: card.SubscriptionCreatedAt,
			Source:                "retained_standard_inventory",
			IsStale:               false,
		})
	}
	if err := stdRows.Err(); err != nil {
		return nil, fmt.Errorf("read authorized standard inventory: %w", err)
	}

	if err := s.attachPersistentFulfillment(ctx, userID, targetAccountID, &result, now); err != nil {
		return nil, err
	}
	return &result, nil
}

// Reuse AccountUsageService's passive parser, but require an actual numeric
// observation and an unexpired reset. Session status and creation time are not usage.
func authorizedUpstreamSnapshot(card authorizedLedgerCard, now time.Time) *AuthorizedUpstreamUsage {
	window := func(progress *UsageProgress) *UsageWindowInfo {
		if progress == nil || progress.ResetsAt == nil || !now.Before(*progress.ResetsAt) || math.IsNaN(progress.Utilization) || math.IsInf(progress.Utilization, 0) || progress.Utilization < 0 {
			return nil
		}
		return &UsageWindowInfo{Utilization: ledgerFloat(progress.Utilization), ResetsAt: ledgerString(progress.ResetsAt.UTC().Format(time.RFC3339Nano)), RemainingSeconds: int64(progress.ResetsAt.Sub(now) / time.Second), Source: "upstream_passive", Scope: "upstream_account", Status: "observed"}
	}
	var five *UsageWindowInfo
	if utilization, ok := card.Extra["session_window_utilization"].(float64); ok && card.SessionWindowEnd != nil {
		five = window(&UsageProgress{Utilization: utilization * 100, ResetsAt: card.SessionWindowEnd})
	}
	var seven *UsageWindowInfo
	if _, ok := card.Extra["passive_usage_7d_utilization"].(float64); ok {
		seven = window(buildPassiveUsageWindow(card.Extra, "passive_usage_7d_utilization", "passive_usage_7d_reset"))
	}
	if five == nil && seven == nil {
		return nil
	}
	out := &AuthorizedUpstreamUsage{FiveHour: five, SevenDay: seven, Source: "upstream_passive"}
	if sampled, ok := card.Extra["passive_usage_sampled_at"].(string); ok {
		if stamp, err := time.Parse(time.RFC3339, sampled); err == nil && !stamp.After(now) {
			out.UpdatedAt = ledgerString(stamp.UTC().Format(time.RFC3339Nano))
		}
	}
	return out
}

func ledgerFloat(v float64) *float64 { return &v }
func ledgerString(v string) *string  { return &v }
func ledgerInt(v int64) *int64       { return &v }

func ledgerWindow(anchor *time.Time, duration time.Duration, now time.Time, limit *float64, periodRequests int64, counter float64, usage LedgerPeriodUsage, scope string) *UsageWindowInfo {
	w := &UsageWindowInfo{LimitUSD: limit, Scope: scope, Status: "unknown_anchor", UsageCostField: "actual_cost", Source: "retained_subscription_ledger"}
	if anchor == nil {
		// An absent anchor with retained usage or a counter is not an authoritative zero.
		if periodRequests > 0 || counter != 0 {
			return w
		}
		w.Status = "not_started"
	} else {
		w.WindowStart = ledgerString(anchor.UTC().Format(time.RFC3339Nano))
		reset := anchor.Add(duration)
		w.ResetsAt = ledgerString(reset.UTC().Format(time.RFC3339Nano))
		if now.Before(*anchor) {
			w.Status = "invalid_future_anchor"
			return w
		}
		if !now.Before(reset) {
			w.Status = "expired"
			usage = LedgerPeriodUsage{}
		} else {
			w.Status = "active"
			w.RemainingSeconds = int64(reset.Sub(now) / time.Second)
		}
	}
	w.UsageUSD = ledgerFloat(usage.ActualCostUSD)
	w.ActualCostUSD = ledgerFloat(usage.ActualCostUSD)
	w.TotalCostUSD = ledgerFloat(usage.TotalCostUSD)
	w.Requests = ledgerInt(usage.Requests)
	if limit != nil && *limit > 0 {
		w.Utilization = ledgerFloat(usage.ActualCostUSD / *limit * 100)
	}
	return w
}

func ledgerCounter(counter float64, w *UsageWindowInfo) LedgerCounterComparison {
	c := LedgerCounterComparison{CounterUSD: counter, Status: "not_comparable_" + w.Status}
	if w.Status != "active" && w.Status != "not_started" {
		return c
	}
	c.Status = "compared"
	c.LedgerActualCostUSD = w.ActualCostUSD
	delta := counter - *w.ActualCostUSD
	c.DeltaUSD = &delta
	discrepancy := math.Abs(delta) > 0.00000001
	c.Discrepancy = &discrepancy
	return c
}

func addLedgerBucket(a *authorizedLedgerBucket, b authorizedLedgerBucket) {
	a.Requests += b.Requests
	a.Total += b.Total
	a.Actual += b.Actual
	a.WeekRequests += b.WeekRequests
	a.WeekTotal += b.WeekTotal
	a.WeekActual += b.WeekActual
}
func bucketPeriod(b authorizedLedgerBucket) LedgerPeriodUsage {
	return LedgerPeriodUsage{b.Requests, b.Total, b.Actual}
}
func bucketWeek(b authorizedLedgerBucket) LedgerPeriodUsage {
	return LedgerPeriodUsage{b.WeekRequests, b.WeekTotal, b.WeekActual}
}
func cardLedgerLimit(c authorizedLedgerCard) *float64 {
	limit := 140.0
	if c.PlanType != nil && *c.PlanType == "max" {
		limit = 700.0
	}
	return &limit
}

func cardServiceExpires(c authorizedLedgerCard) *string {
	if c.ExpiresAt != nil {
		s := c.ExpiresAt.UTC().Format(time.RFC3339Nano)
		return &s
	}
	return nil
}

func cardSevenDayWindow(anchor *time.Time, duration time.Duration, now time.Time, limit *float64, totalRequests int64, counter float64, usage LedgerPeriodUsage) *UsageWindowInfo {
	w := ledgerWindow(anchor, duration, now, limit, totalRequests, counter, usage, "card_attributed")
	if w != nil && usage.Requests == 0 {
		w.ResetsAt = nil
		w.RemainingSeconds = 0
		w.Utilization = ledgerFloat(0)
		w.UsageUSD = ledgerFloat(0)
	}
	return w
}

func projectAuthorizedLedger(subs []authorizedLedgerSubscription, target *int64, now time.Time) AuthorizedAccountsUsageProjection {
	out := AuthorizedAccountsUsageProjection{Accounts: []UserAuthorizedAccountUsage{}, SubscriptionSummaries: []AuthorizedSubscriptionSummary{}}
	for _, sub := range subs {
		// Target filtering affects card output only, not attribution or denominators.
		if target != nil {
			found := false
			for _, c := range sub.Cards {
				if c.ID == *target {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		total, unassigned := authorizedLedgerBucket{}, authorizedLedgerBucket{}
		byCard := map[int64]authorizedLedgerBucket{}
		for _, b := range sub.Buckets {
			addLedgerBucket(&total, b)
			if b.CardID == nil {
				addLedgerBucket(&unassigned, b)
			} else {
				v := byCard[*b.CardID]
				addLedgerBucket(&v, b)
				byCard[*b.CardID] = v
			}
		}
		count := int64(len(sub.Cards))
		week := ledgerWindow(sub.WeekStart, 7*24*time.Hour, now, sub.WeekLimit, total.Requests, sub.WeekCounter, bucketWeek(total), "subscription")
		summary := AuthorizedSubscriptionSummary{SubscriptionID: sub.ID, GroupID: sub.GroupID, StartsAt: sub.StartsAt.UTC().Format(time.RFC3339Nano), ExpiresAt: sub.ExpiresAt.UTC().Format(time.RFC3339Nano), AccountCount: count, CumulativeRequests: total.Requests, CumulativeValueUSD: total.Total, CumulativeActualCostUSD: total.Actual, CumulativeScope: "service_period", LedgerCoverage: "retained_ledger_only", AttributionComplete: unassigned.Requests == 0, SevenDay: week,
			UnassignedUsage:   LedgerUnassignedUsage{Reason: "historical_card_ownership_unavailable", ServicePeriod: bucketPeriod(unassigned), SevenDay: ledgerWindow(sub.WeekStart, 7*24*time.Hour, now, nil, total.Requests, sub.WeekCounter, bucketWeek(unassigned), "unassigned")},
			CounterComparison: map[string]LedgerCounterComparison{"seven_day": ledgerCounter(sub.WeekCounter, week)}}
		out.SubscriptionSummaries = append(out.SubscriptionSummaries, summary)
		for _, c := range sub.Cards {
			if target != nil && c.ID != *target {
				continue
			}
			b := byCard[c.ID]
			var cardExpires *string
			if c.ExpiresAt != nil {
				s := c.ExpiresAt.UTC().Format(time.RFC3339Nano)
				cardExpires = &s
			} else if b.Requests > 0 {
				s := sub.ExpiresAt.UTC().Format(time.RFC3339Nano)
				cardExpires = &s
			}

			cardLimit := cardLedgerLimit(c)
			five := &UsageWindowInfo{UsageUSD: ledgerFloat(0), ActualCostUSD: ledgerFloat(0), TotalCostUSD: ledgerFloat(0), Requests: ledgerInt(0), Utilization: ledgerFloat(0), Scope: "card_attributed", Status: "active", UsageCostField: "actual_cost", Source: "retained_subscription_ledger"}
			seven := cardSevenDayWindow(sub.WeekStart, 7*24*time.Hour, now, cardLimit, total.Requests, sub.WeekCounter, bucketWeek(b))
			var quota *SubscriptionWeeklyQuota
			if count == 1 {
				quota = &SubscriptionWeeklyQuota{
					Source:         "subscription_ledger",
					Scope:          "subscription_shared",
					PoolID:         fmt.Sprintf("subscription:%d", sub.ID),
					SubscriptionID: sub.ID,
					GroupID:        sub.GroupID,
					UsageUSD:       ledgerFloat(sub.WeekCounter),
					LimitUSD:       sub.WeekLimit,
					AccountCount:   ledgerInt(count),
					WindowStart:    nil,
				}
				if sub.WeekStart != nil {
					windowStart := sub.WeekStart.UTC().Format(time.RFC3339Nano)
					quota.WindowStart = &windowStart
				}
			}

			out.Accounts = append(out.Accounts, UserAuthorizedAccountUsage{
				UpstreamUsage:           authorizedUpstreamSnapshot(c, now),
				AccountID:               c.ID,
				SubscriptionID:          sub.ID,
				GroupID:                 sub.GroupID,
				Name:                    strings.TrimSpace(c.Name),
				Platform:                c.Platform,
				Status:                  c.Status,
				PlanType:                c.PlanType,
				SubscriptionCreatedAt:   c.SubscriptionCreatedAt,
				ServiceExpiresAt:        cardExpires,
				CumulativeRequests:      ledgerInt(b.Requests),
				CumulativeValueUSD:      ledgerFloat(b.Total),
				CumulativeActualCostUSD: ledgerFloat(b.Actual),
				CumulativeScope:         "service_period",
				FiveHour:                five,
				SevenDay:                seven,
				SubscriptionWeeklyQuota: quota,
				Source:                  "retained_subscription_ledger",
			})
		}
	}
	return out
}
