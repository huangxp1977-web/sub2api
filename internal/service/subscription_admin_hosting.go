package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
)

type AdminHostingUser struct {
	ID                       int64  `json:"id"`
	Email                    string `json:"email"`
	Status                   string `json:"status"`
	SubscriptionCount        int64  `json:"subscription_count"`
	ExpiredSubscriptionCount int64  `json:"expired_subscription_count"`
}

type AdminHostingUsersPage struct {
	Items    []AdminHostingUser `json:"items"`
	Total    int64              `json:"total"`
	Page     int                `json:"page"`
	PageSize int                `json:"page_size"`
	Pages    int64              `json:"pages"`
}

type AdminHostingAdmissionWindow struct {
	UsageUSD    float64    `json:"usage_usd"`
	LimitUSD    *float64   `json:"limit_usd"`
	WindowStart *time.Time `json:"window_start"`
	ResetsAt    *time.Time `json:"resets_at"`
}

type AdminHostingServiceStatus struct {
	ID          int64                       `json:"id"`
	GroupID     int64                       `json:"group_id"`
	GroupName   *string                     `json:"group_name"`
	GroupStatus *string                     `json:"group_status"`
	Platform    *string                     `json:"platform"`
	Status      string                      `json:"status"`
	StartsAt    time.Time                   `json:"starts_at"`
	ExpiresAt   time.Time                   `json:"expires_at"`
	Daily       AdminHostingAdmissionWindow `json:"daily"`
	Weekly      AdminHostingAdmissionWindow `json:"weekly"`
	Monthly     AdminHostingAdmissionWindow `json:"monthly"`
}

type AdminHostingAccount struct {
	UserAuthorizedAccountUsage
	CardLimitSource  string `json:"card_limit_source"`
	PlanVerification string `json:"plan_verification"`
}

type AdminHostingUserDetail struct {
	AdminHostingUser
	Accounts              []AdminHostingAccount           `json:"accounts"`
	SubscriptionSummaries []AuthorizedSubscriptionSummary `json:"subscription_summaries"`
	ServiceStatuses       []AdminHostingServiceStatus     `json:"service_statuses"`
	ProjectionScope       string                          `json:"projection_scope"`
	ExecutionDiagnostics  []UserAuthorizedAccountUsage    `json:"execution_diagnostics,omitempty"`
}

const adminHostingIdentityColumns = `u.id,u.email,u.status,
 (SELECT count(*) FROM user_subscriptions us JOIN groups g ON g.id=us.group_id AND g.deleted_at IS NULL WHERE us.user_id=u.id AND us.deleted_at IS NULL) AS subscription_count,
 (SELECT count(*) FROM user_subscriptions us JOIN groups g ON g.id=us.group_id AND g.deleted_at IS NULL WHERE us.user_id=u.id AND us.deleted_at IS NULL AND us.expires_at <= $1) AS expired_subscription_count`

// Identity-only pagination never invokes the account/ledger projection.
func (s *SubscriptionService) ListAdminHostingUsers(ctx context.Context, search string, page, pageSize int) (*AdminHostingUsersPage, error) {
	if page < 1 || page > 1000000 || pageSize < 1 {
		return nil, fmt.Errorf("invalid hosting pagination")
	}
	if pageSize > 50 {
		pageSize = 50
	}
	var searchID int64
	if search != "" && strings.IndexFunc(search, func(r rune) bool { return r < '0' || r > '9' }) == -1 {
		if id, err := strconv.ParseInt(search, 10, 64); err == nil {
			searchID = id
		}
	}
	rows, err := s.entClient.QueryContext(ctx, `WITH identities AS (
 SELECT `+adminHostingIdentityColumns+`
 FROM users u WHERE u.deleted_at IS NULL
 AND EXISTS (SELECT 1 FROM user_subscriptions us JOIN groups g ON g.id=us.group_id WHERE us.user_id=u.id AND us.deleted_at IS NULL AND g.deleted_at IS NULL AND g.platform='anthropic' AND `+subscriptionBillingGroupSQL+`)
 AND ($2='' OR strpos(lower(u.email),lower($2))>0 OR u.id=$3)
), paged AS (SELECT * FROM identities ORDER BY id ASC LIMIT $4 OFFSET $5)
 SELECT (SELECT count(*) FROM identities), COALESCE((SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM paged p),'[]'::jsonb)`, time.Now().UTC(), search, searchID, pageSize, int64(page-1)*int64(pageSize))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &AdminHostingUsersPage{Items: []AdminHostingUser{}, Page: page, PageSize: pageSize, Pages: 1}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("hosting identity count unavailable")
	}
	var raw []byte
	if err := rows.Scan(&out.Total, &raw); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out.Items); err != nil {
		return nil, err
	}
	if out.Total > 0 {
		out.Pages = (out.Total-1)/int64(pageSize) + 1
	}
	return out, rows.Err()
}

func (s *SubscriptionService) GetAdminHostingUser(ctx context.Context, userID int64) (*AdminHostingUserDetail, error) {
	rows, err := s.entClient.QueryContext(ctx, `SELECT `+adminHostingIdentityColumns+` FROM users u WHERE u.id=$2 AND u.deleted_at IS NULL`, time.Now().UTC(), userID)
	if err != nil {
		return nil, err
	}
	out := &AdminHostingUserDetail{Accounts: []AdminHostingAccount{}, ServiceStatuses: []AdminHostingServiceStatus{}, ProjectionScope: "current_active_entitlements_only"}
	if !rows.Next() {
		err := rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		return nil, ErrUserNotFound
	}
	err = rows.Scan(&out.ID, &out.Email, &out.Status, &out.SubscriptionCount, &out.ExpiredSubscriptionCount)
	rows.Close()
	if err != nil {
		return nil, err
	}
	// Retain all nondeleted subscription states, even when no active entitlement
	// is projected. Deleted group metadata is not exposed.
	rows, err = s.entClient.QueryContext(ctx, `SELECT us.id,us.group_id,g.name,g.status,g.platform,us.status,us.starts_at,us.expires_at,
 us.daily_usage_usd,g.daily_limit_usd,us.daily_window_start,
 us.weekly_usage_usd,g.weekly_limit_usd,us.weekly_window_start,
 us.monthly_usage_usd,g.monthly_limit_usd,us.monthly_window_start
 FROM user_subscriptions us LEFT JOIN groups g ON g.id=us.group_id AND g.deleted_at IS NULL
 WHERE us.user_id=$1 AND us.deleted_at IS NULL ORDER BY us.id`, userID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v AdminHostingServiceStatus
		err = rows.Scan(&v.ID, &v.GroupID, &v.GroupName, &v.GroupStatus, &v.Platform, &v.Status, &v.StartsAt, &v.ExpiresAt,
			&v.Daily.UsageUSD, &v.Daily.LimitUSD, &v.Daily.WindowStart,
			&v.Weekly.UsageUSD, &v.Weekly.LimitUSD, &v.Weekly.WindowStart,
			&v.Monthly.UsageUSD, &v.Monthly.LimitUSD, &v.Monthly.WindowStart)
		if err != nil {
			rows.Close()
			return nil, err
		}
		// Share admission reset semantics without normalizing stored counters or anchors.
		subscription := UserSubscription{
			StartsAt:           v.StartsAt,
			ExpiresAt:          v.ExpiresAt,
			DailyWindowStart:   v.Daily.WindowStart,
			WeeklyWindowStart:  v.Weekly.WindowStart,
			MonthlyWindowStart: v.Monthly.WindowStart,
		}
		v.Daily.ResetsAt = subscription.DailyResetTime()
		v.Weekly.ResetsAt = subscription.WeeklyResetTime()
		v.Monthly.ResetsAt = subscription.MonthlyResetTime()
		out.ServiceStatuses = append(out.ServiceStatuses, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	projection, err := s.ListAuthorizedAccountsUsageProjection(ctx, userID, nil)
	if err != nil {
		return nil, err
	}
	if fulfillment.Enabled() {
		diagnostics, err := s.ListAuthorizedAccountsUsageProjection(context.WithValue(ctx, fulfillmentDiagnosticsKey{}, true), userID, nil)
		if err != nil {
			return nil, err
		}
		out.ExecutionDiagnostics = diagnostics.Accounts
	}
	out.SubscriptionSummaries = projection.SubscriptionSummaries
	// A non-null own expiry may refine the authorized projection; null must
	// preserve its approved retained-service term (zero-request new cards stay unset).
	expiries := map[int64]*string{}
	if len(projection.Accounts) > 0 {
		args := make([]any, 0, len(projection.Accounts))
		placeholders := make([]string, 0, len(projection.Accounts))
		for _, card := range projection.Accounts {
			args = append(args, card.AccountID)
			placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
		}
		rows, err = s.entClient.QueryContext(ctx, `SELECT id,expires_at FROM accounts WHERE deleted_at IS NULL AND id IN (`+strings.Join(placeholders, ",")+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var expiry *time.Time
			if err := rows.Scan(&id, &expiry); err != nil {
				rows.Close()
				return nil, err
			}
			var stamp *string
			if expiry != nil {
				stamp = ledgerString(expiry.UTC().Format(time.RFC3339Nano))
			}
			expiries[id] = stamp
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	for _, card := range projection.Accounts {
		if expiry := expiries[card.AccountID]; expiry != nil && card.Fulfillment == nil {
			card.ServiceExpiresAt = expiry
		}
		card.FiveHour = nil
		if card.UpstreamUsage != nil {
			card.FiveHour = card.UpstreamUsage.FiveHour
		}
		out.Accounts = append(out.Accounts, AdminHostingAccount{UserAuthorizedAccountUsage: card, CardLimitSource: "legacy_plan_estimate_not_upstream_verified", PlanVerification: "not_verified_by_this_endpoint"})
	}
	return out, nil
}
