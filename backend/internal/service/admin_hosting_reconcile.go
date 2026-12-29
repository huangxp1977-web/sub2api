package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const maxHostingOverviewCardWorkers = 6

// HostingOverviewItem is one tenant row on the admin hosting reconciliation view.
type HostingOverviewItem struct {
	UserID                        int64                `json:"user_id"`
	UserEmail                     string               `json:"user_email"`
	GroupID                       *int64               `json:"group_id"`
	GroupName                     string               `json:"group_name"`
	GroupStatus                   string               `json:"group_status"`
	PortalKeyHidden               bool                 `json:"portal_key_hidden"`
	UserAllowed                   bool                 `json:"user_allowed"`
	CardCount                     int                  `json:"card_count"`
	CurrentCardID                 *int64               `json:"current_card_id"`
	CurrentCardOrdinal            *int                 `json:"current_card_ordinal"`
	CurrentCardExpiresAt          *time.Time           `json:"current_card_expires_at"`
	PendingCount                  int                  `json:"pending_count"`
	PrimaryClaudeSchedulableCount int                  `json:"primary_claude_schedulable_count"`
	BackupSupplySchedulableCount  int                  `json:"backup_supply_schedulable_count"`
	Cards                         []hosting.PortalCard `json:"cards"`
}

// HostingOverviewPage is the paginated response for GET /api/v1/admin/hosting/overview.
type HostingOverviewPage struct {
	Items    []HostingOverviewItem `json:"items"`
	Total    int64                 `json:"total"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"page_size"`
}

// HostingGroupSummary describes the user's bound hosting group for admin reconciliation.
type HostingGroupSummary struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	PortalKeyHidden bool   `json:"portal_key_hidden"`
	UserAllowed     bool   `json:"user_allowed"`
}

// HostingSupplyAccount exposes strictly non-secret scheduling qualification metadata
// for an account bound to a user's hosting group.
type HostingSupplyAccount struct {
	AccountID       int64  `json:"account_id"`
	Name            string `json:"name"`
	Platform        string `json:"platform"`
	Type            string `json:"type"`
	Priority        int    `json:"priority"`
	Status          string `json:"status"`
	Schedulable     bool   `json:"schedulable"`
	IsPrimaryClaude bool   `json:"is_primary_claude"`
}

// HostingUserDetail is the single-tenant admin reconciliation payload.
type HostingUserDetail struct {
	UserID         int64                  `json:"user_id"`
	UserEmail      string                 `json:"user_email"`
	Group          *HostingGroupSummary   `json:"group"`
	SupplyAccounts []HostingSupplyAccount `json:"supply_accounts"`
	Cards          []hosting.CardState    `json:"cards"`
	Pending        []hosting.PendingEntry `json:"pending"`
}

const hostingTenantsCTE = `
WITH hosting_tenants AS (
	SELECT DISTINCT u.id AS user_id, u.email AS user_email
	FROM public.users u
	WHERE u.deleted_at IS NULL
		AND (
			(
				$1 = ''
				AND NOT $3
				AND EXISTS (
					SELECT 1 FROM hosting.card c
					WHERE c.user_id = u.id
						AND c.expires_at IS NOT NULL
						AND c.expires_at > NOW()
						AND c.bound_account_id IS NOT NULL
				)
			)
			OR (
				($1 <> '' OR $3)
				AND (
					EXISTS (SELECT 1 FROM hosting.card c WHERE c.user_id = u.id)
					OR EXISTS (
						SELECT 1
						FROM public.user_allowed_groups uag
						JOIN public.groups g ON g.id = uag.group_id
						WHERE uag.user_id = u.id
							AND g.subscription_type = 'hosting'
							AND g.deleted_at IS NULL
					)
				)
				AND ($1 = '' OR u.email ILIKE $2 ESCAPE '\' OR CAST(u.id AS TEXT) = $1)
			)
		)
)`

var hostingLikeReplacer = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeHostingLike(q string) string {
	return "%" + hostingLikeReplacer.Replace(q) + "%"
}

// ListHostingOverview returns a paginated read-only summary of all hosting tenants.
func (s *adminServiceImpl) ListHostingOverview(ctx context.Context, page, pageSize int, search string, includeExpired bool) (*HostingOverviewPage, error) {
	if s.primaryDB == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "hosting database is not configured")
	}
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	q := strings.TrimSpace(search)
	likePattern := escapeHostingLike(q)

	var total int64
	if err := s.primaryDB.QueryRowContext(ctx, hostingTenantsCTE+` SELECT COUNT(*) FROM hosting_tenants`, q, likePattern, includeExpired).Scan(&total); err != nil {
		return nil, fmt.Errorf("count hosting overview tenants: %w", err)
	}

	if total == 0 || (page > 1 && int64(page-1) > math.MaxInt64/int64(pageSize)) || int64(page-1)*int64(pageSize) >= total {
		return &HostingOverviewPage{
			Items:    []HostingOverviewItem{},
			Total:    total,
			Page:     page,
			PageSize: pageSize,
		}, nil
	}
	offset := int64(page-1) * int64(pageSize)
	rows, err := s.primaryDB.QueryContext(ctx, hostingTenantsCTE+`
SELECT
	ht.user_id,
	ht.user_email,
	hg.id AS group_id,
	COALESCE(hg.name, '') AS group_name,
	COALESCE(hg.status, '') AS group_status,
	COALESCE(hg.portal_key_hidden, false) AS portal_key_hidden,
	(hg.id IS NOT NULL) AS user_allowed,
	COALESCE(cs.card_count, 0) AS card_count,
	cc.card_id AS current_card_id,
	cc.ordinal AS current_card_ordinal,
	cc.expires_at AS current_card_expires_at,
	COALESCE(ps.pending_count, 0) AS pending_count,
	COALESCE(sc.primary_cnt, 0) AS primary_claude_schedulable_count,
	COALESCE(sc.backup_cnt, 0) AS backup_supply_schedulable_count
FROM hosting_tenants ht
LEFT JOIN LATERAL (
	SELECT g.id, g.name, g.status, g.portal_key_hidden
	FROM public.user_allowed_groups uag
	JOIN public.groups g ON g.id = uag.group_id
	WHERE uag.user_id = ht.user_id
		AND g.subscription_type = 'hosting'
		AND g.deleted_at IS NULL
	ORDER BY (g.status = 'active') DESC, g.id ASC
	LIMIT 1
) hg ON true
LEFT JOIN LATERAL (
	SELECT COUNT(*)::int AS card_count
	FROM hosting.card c
	WHERE c.user_id = ht.user_id
		AND c.expires_at IS NOT NULL
		AND c.expires_at > NOW()
) cs ON true
LEFT JOIN LATERAL (
	SELECT c.card_id, c.ordinal, c.expires_at
	FROM hosting.card c
	WHERE c.user_id = ht.user_id
		AND c.is_current = true
		AND c.expires_at IS NOT NULL
		AND c.expires_at > NOW()
	ORDER BY c.card_id ASC
	LIMIT 1
) cc ON true
LEFT JOIN LATERAL (
	SELECT COUNT(*)::int AS pending_count
	FROM hosting.usage_attribution a
	JOIN public.usage_logs ul ON ul.id = a.usage_log_id
	WHERE ul.user_id = ht.user_id AND a.status = 'pending'
) ps ON true
LEFT JOIN LATERAL (
	SELECT
		COUNT(*) FILTER (WHERE a.platform = 'anthropic' AND a.type IN ('oauth', 'setup-token'))::int AS primary_cnt,
		COUNT(*) FILTER (WHERE NOT (a.platform = 'anthropic' AND a.type IN ('oauth', 'setup-token')))::int AS backup_cnt
	FROM public.account_groups ag
	JOIN public.accounts a ON a.id = ag.account_id
	WHERE hg.id IS NOT NULL
		AND ag.group_id = hg.id
		AND a.deleted_at IS NULL
		AND a.status = 'active'
		AND a.schedulable = true
) sc ON true
ORDER BY ht.user_id ASC
LIMIT $4 OFFSET $5`, q, likePattern, includeExpired, pageSize, offset)
	if err != nil {
		return nil, fmt.Errorf("list hosting overview: %w", err)
	}
	defer func() { _ = rows.Close() }()
	items := make([]HostingOverviewItem, 0, pageSize)
	for rows.Next() {
		var (
			it         HostingOverviewItem
			gid        sql.NullInt64
			curCardID  sql.NullInt64
			curOrdinal sql.NullInt32
			curExpires sql.NullTime
		)
		if err := rows.Scan(
			&it.UserID,
			&it.UserEmail,
			&gid,
			&it.GroupName,
			&it.GroupStatus,
			&it.PortalKeyHidden,
			&it.UserAllowed,
			&it.CardCount,
			&curCardID,
			&curOrdinal,
			&curExpires,
			&it.PendingCount,
			&it.PrimaryClaudeSchedulableCount,
			&it.BackupSupplySchedulableCount,
		); err != nil {
			return nil, fmt.Errorf("scan hosting overview row: %w", err)
		}
		if gid.Valid {
			v := gid.Int64
			it.GroupID = &v
		}
		if curCardID.Valid {
			v := curCardID.Int64
			it.CurrentCardID = &v
		}
		if curOrdinal.Valid {
			v := int(curOrdinal.Int32)
			it.CurrentCardOrdinal = &v
		}
		if curExpires.Valid {
			t := curExpires.Time.UTC()
			it.CurrentCardExpiresAt = &t
		}
		it.Cards = []hosting.PortalCard{}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate hosting overview rows: %w", err)
	}

	if s.hostingRuntime != nil {
		now := time.Now().UTC()
		if err := populateHostingOverviewCards(ctx, items, func(runCtx context.Context, userID int64) ([]hosting.PortalCard, error) {
			return s.hostingRuntime.ReadAdminPortalCards(runCtx, userID, now)
		}); err != nil {
			return nil, err
		}
	}

	return &HostingOverviewPage{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

func populateHostingOverviewCards(
	ctx context.Context,
	items []HostingOverviewItem,
	readCards func(ctx context.Context, userID int64) ([]hosting.PortalCard, error),
) error {
	targets := make([]int, 0, len(items))
	for i := range items {
		if items[i].CardCount > 0 {
			targets = append(targets, i)
		}
	}
	if len(targets) == 0 {
		return nil
	}

	applyCards := func(idx int, cards []hosting.PortalCard) {
		if cards == nil {
			return
		}
		items[idx].Cards = cards
		items[idx].CardCount = len(cards)
		if len(cards) == 0 {
			items[idx].CurrentCardID = nil
			items[idx].CurrentCardOrdinal = nil
			items[idx].CurrentCardExpiresAt = nil
		}
	}

	if len(targets) == 1 {
		idx := targets[0]
		cards, err := readCards(ctx, items[idx].UserID)
		if err != nil {
			return fmt.Errorf("read hosting overview portal cards for user %d: %w", items[idx].UserID, err)
		}
		applyCards(idx, cards)
		return nil
	}

	workers := maxHostingOverviewCardWorkers
	if len(targets) < workers {
		workers = len(targets)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan int, len(targets))
	for _, idx := range targets {
		jobs <- idx
	}
	close(jobs)

	var (
		wg       sync.WaitGroup
		errOnce  sync.Once
		firstErr error
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if runCtx.Err() != nil {
					return
				}
				cards, err := readCards(runCtx, items[idx].UserID)
				if err != nil {
					errOnce.Do(func() {
						firstErr = fmt.Errorf("read hosting overview portal cards for user %d: %w", items[idx].UserID, err)
						cancel()
					})
					return
				}
				applyCards(idx, cards)
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := runCtx.Err(); err != nil {
		return err
	}
	return nil
}

// GetHostingUserDetail returns a read-only reconciliation view for one hosting user.
func (s *adminServiceImpl) GetHostingUserDetail(ctx context.Context, userID int64) (*HostingUserDetail, error) {
	if userID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_USER_ID", "user_id must be positive")
	}
	if s.primaryDB == nil || s.hostingRuntime == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "hosting runtime is not configured")
	}

	var email string
	if err := s.primaryDB.QueryRowContext(ctx,
		`SELECT email FROM public.users WHERE id = $1 AND deleted_at IS NULL`,
		userID,
	).Scan(&email); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("load hosting user: %w", err)
	}

	detail := &HostingUserDetail{
		UserID:         userID,
		UserEmail:      email,
		SupplyAccounts: []HostingSupplyAccount{},
		Cards:          []hosting.CardState{},
		Pending:        []hosting.PendingEntry{},
	}

	var grp HostingGroupSummary
	err := s.primaryDB.QueryRowContext(ctx, `SELECT g.id, g.name, g.status, g.portal_key_hidden
		FROM public.groups g
		JOIN public.user_allowed_groups uag ON uag.group_id = g.id
		WHERE uag.user_id = $1
			AND g.subscription_type = 'hosting'
			AND g.deleted_at IS NULL
		ORDER BY (g.status = 'active') DESC, g.id ASC
		LIMIT 1`, userID).Scan(&grp.ID, &grp.Name, &grp.Status, &grp.PortalKeyHidden)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("load hosting group: %w", err)
	}
	if err == nil {
		grp.UserAllowed = true
		detail.Group = &grp

		acctRows, err := s.primaryDB.QueryContext(ctx, `SELECT a.id, a.name, a.platform, a.type, a.priority, a.status, a.schedulable
			FROM public.account_groups ag
			JOIN public.accounts a ON a.id = ag.account_id
			WHERE ag.group_id = $1 AND a.deleted_at IS NULL
			ORDER BY a.priority ASC, a.id ASC`, grp.ID)
		if err != nil {
			return nil, fmt.Errorf("load hosting supply accounts: %w", err)
		}
		defer func() { _ = acctRows.Close() }()
		for acctRows.Next() {
			var sa HostingSupplyAccount
			if err := acctRows.Scan(&sa.AccountID, &sa.Name, &sa.Platform, &sa.Type, &sa.Priority, &sa.Status, &sa.Schedulable); err != nil {
				return nil, fmt.Errorf("scan hosting supply account: %w", err)
			}
			sa.IsPrimaryClaude = sa.Platform == PlatformAnthropic && (sa.Type == AccountTypeOAuth || sa.Type == AccountTypeSetupToken)
			detail.SupplyAccounts = append(detail.SupplyAccounts, sa)
		}
		if err := acctRows.Err(); err != nil {
			return nil, fmt.Errorf("iterate hosting supply accounts: %w", err)
		}
	}

	cards, err := s.hostingRuntime.ListUserCards(ctx, userID, time.Now().UTC())
	if err != nil {
		return nil, fmt.Errorf("list hosting user cards: %w", err)
	}
	for _, cs := range cards {
		if cs.Expired {
			continue
		}
		detail.Cards = append(detail.Cards, cs)
	}

	pending, err := s.hostingRuntime.PendingSummary(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list hosting user pending attributions: %w", err)
	}
	if pending != nil {
		detail.Pending = pending
	}
	return detail, nil
}

// PreviewHostingCalibration returns read-only dynamic 5h/7d quota recommendations
// without mutating any policy or window rows.
func (s *adminServiceImpl) PreviewHostingCalibration(ctx context.Context, input hosting.CalibrationInput) ([]hosting.CalibrationRecommendation, error) {
	if s.hostingRuntime == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "hosting runtime is not configured")
	}
	recs, err := s.hostingRuntime.EstimateDynamicPolicy(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("preview hosting calibration: %w", err)
	}
	if recs == nil {
		recs = []hosting.CalibrationRecommendation{}
	}
	return recs, nil
}
