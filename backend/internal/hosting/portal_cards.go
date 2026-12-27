package hosting

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// PortalWindowStatus classifies the display truthfulness of one 5h or 7d
// business window on the customer portal.
type PortalWindowStatus string

const (
	PortalWindowVerified  PortalWindowStatus = "verified"
	PortalWindowIdleReady PortalWindowStatus = "idle_ready"
	PortalWindowUnknown   PortalWindowStatus = "unknown"
)

// PortalWindow is the strict customer-whitelist view of a single 5h or 7d window.
type PortalWindow struct {
	Status      PortalWindowStatus `json:"status"`
	UsedUSD     *float64           `json:"used_usd"`
	CapacityUSD *float64           `json:"capacity_usd"`
	UsedPercent *float64           `json:"used_percent"`
	StartsAt    *string            `json:"starts_at"`
	ResetsAt    *string            `json:"resets_at"`
}

// PortalCard is the strict customer-whitelist view of one hosting.card row.
// It never exposes raw card_id, group_id, account_id, backup providers, or raw emails.
type PortalCard struct {
	ID                      string       `json:"id"`
	Ordinal                 int          `json:"ordinal"`
	Label                   string       `json:"label"`
	MaskedClaudeID          *string      `json:"masked_claude_id"`
	PlanCode                *string      `json:"plan_code"`
	EffectiveAt             string       `json:"effective_at"`
	ExpiresAt               *string      `json:"expires_at"`
	Active                  bool         `json:"active"`
	Expired                 bool         `json:"expired"`
	IsCurrent               bool         `json:"is_current"`
	CumulativeRequests      *int64       `json:"cumulative_requests"`
	CumulativeActualCostUSD *float64     `json:"cumulative_actual_cost_usd"`
	FiveHour                PortalWindow `json:"five_hour"`
	SevenDay                PortalWindow `json:"seven_day"`
	HasPending              bool         `json:"has_pending"`
}

// MaskClaudeIdentifier masks a verified email address (e.g. "alice@example.com" ->
// "al***@example.com"). Returns nil for empty or non-email strings.
func MaskClaudeIdentifier(raw string) *string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	at := strings.IndexByte(trimmed, '@')
	if at <= 0 || at >= len(trimmed)-1 {
		return nil
	}
	local := trimmed[:at]
	domain := strings.ToLower(strings.TrimSpace(trimmed[at+1:]))
	if domain == "" {
		return nil
	}
	runes := []rune(local)
	prefixLen := 2
	if len(runes) <= 2 {
		prefixLen = 1
	}
	masked := string(runes[:prefixLen]) + "***@" + domain
	return &masked
}

// ReadUserPortalCards builds the strictly read-only, whitelist-filtered card view
// for the customer portal. It never writes to the database, never guesses a
// masked Claude identifier across multiple active cards or multiple accounts,
// and never presents incomplete coverage as 0% used or complete cumulative totals.
func (r *Runtime) ReadUserPortalCards(ctx context.Context, userID int64, now time.Time) ([]PortalCard, error) {
	if r == nil || r.qu == nil {
		return nil, fmt.Errorf("hosting portal cards: runtime is not configured")
	}
	if userID <= 0 {
		return nil, fmt.Errorf("hosting portal cards: invalid user_id %d", userID)
	}
	now = now.UTC().Truncate(time.Microsecond)

	if db, ok := r.qu.(requestAdmissionDB); ok && db != (*sql.DB)(nil) {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return nil, fmt.Errorf("hosting portal cards: begin read-only snapshot: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		out, err := NewRuntime(tx).readUserPortalCards(ctx, userID, now)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("hosting portal cards: finish read-only snapshot: %w", err)
		}
		return out, nil
	}
	return r.readUserPortalCards(ctx, userID, now)
}

func (r *Runtime) readUserPortalCards(ctx context.Context, userID int64, now time.Time) ([]PortalCard, error) {
	cards, err := r.ListCards(ctx, userID)
	if err != nil {
		return nil, err
	}

	activeCount := 0
	for _, c := range cards {
		expired, pending := cardTerm(c, now)
		if !expired && pending == "" {
			activeCount++
		}
	}

	var singleMaskedClaude *string
	if activeCount == 1 {
		email, err := r.singleExclusiveClaudeEmail(ctx, userID)
		if err != nil {
			return nil, err
		}
		singleMaskedClaude = MaskClaudeIdentifier(email)
	}

	out := make([]PortalCard, 0, activeCount)
	for _, c := range cards {
		expired, termPending := cardTerm(c, now)
		if expired {
			continue
		}
		active := termPending == ""

		pc := PortalCard{
			ID:          T3OpaqueCardID(c.CardID),
			Ordinal:     c.Ordinal,
			Label:       fmt.Sprintf("Claude 卡 %d", c.Ordinal),
			PlanCode:    normalizePortalPlanCode(c.PlanCode),
			EffectiveAt: c.EffectiveAt.UTC().Format(time.RFC3339),
			Active:      active,
			Expired:     expired,
			IsCurrent:   c.IsCurrent,
			FiveHour:    PortalWindow{Status: PortalWindowUnknown},
			SevenDay:    PortalWindow{Status: PortalWindowUnknown},
			HasPending:  termPending != "",
		}
		if c.ExpiresAt != nil {
			expStr := c.ExpiresAt.UTC().Format(time.RFC3339)
			pc.ExpiresAt = &expStr
		}
		if active && singleMaskedClaude != nil {
			m := *singleMaskedClaude
			pc.MaskedClaudeID = &m
		}

		if c.ExpiresAt != nil && !now.Before(c.EffectiveAt) {
			reqs, cost, complete, err := r.cardCumulativeEvidence(ctx, c)
			if err != nil {
				return nil, err
			}
			if complete && finiteWindowAmount(cost) {
				pc.CumulativeRequests = &reqs
				pc.CumulativeActualCostUSD = &cost
			} else {
				pc.HasPending = true
			}
		}

		if active {
			w5, pending5, err := r.portalWindowState(ctx, c, Window5h, now)
			if err != nil {
				return nil, err
			}
			pc.FiveHour = w5
			if pending5 {
				pc.HasPending = true
			}

			w7, pending7, err := r.portalWindowState(ctx, c, Window7d, now)
			if err != nil {
				return nil, err
			}
			pc.SevenDay = w7
			if pending7 {
				pc.HasPending = true
			}
		}

		out = append(out, pc)
	}
	return out, nil
}

func normalizePortalPlanCode(raw *string) *string {
	if raw == nil {
		return nil
	}
	trimmed := strings.ToLower(strings.TrimSpace(*raw))
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func (r *Runtime) singleExclusiveClaudeEmail(ctx context.Context, userID int64) (string, error) {
	rows, err := r.qu.QueryContext(ctx, `SELECT COALESCE(NULLIF(a.credentials->>'email_address',''), NULLIF(a.extra->>'email_address',''), '')
		FROM public.groups g
		JOIN public.user_allowed_groups uag ON uag.group_id = g.id AND uag.user_id = $1
		JOIN public.account_groups ag ON ag.group_id = g.id
		JOIN public.accounts a ON a.id = ag.account_id
		WHERE g.subscription_type = 'hosting'
			AND g.status = 'active'
			AND g.deleted_at IS NULL
			AND a.deleted_at IS NULL
			AND a.platform = 'anthropic'
			AND a.type IN ('oauth', 'setup-token')
			AND (SELECT COUNT(*) FROM public.account_groups ag2 WHERE ag2.account_id = a.id) = 1
			AND (SELECT COUNT(*) FROM public.user_allowed_groups uag2 WHERE uag2.group_id = g.id) = 1
		LIMIT 2`, userID)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	var emails []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return "", err
		}
		emails = append(emails, email)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(emails) != 1 {
		return "", nil
	}
	return strings.TrimSpace(emails[0]), nil
}

func (r *Runtime) cardCumulativeEvidence(ctx context.Context, card Card) (int64, float64, bool, error) {
	if card.ExpiresAt == nil {
		return 0, 0, false, nil
	}
	var reqs int64
	var used float64
	var complete bool
	err := queryRow(ctx, r.qu, `SELECT COUNT(*) FILTER (WHERE w.card_id=$1::bigint AND w.assigned),
		COALESCE(SUM(w.amount) FILTER (WHERE w.card_id=$1::bigint AND w.assigned), 0),
		COALESCE(bool_and(w.assigned), true)
		FROM (`+windowUsageRows(AmountField, false, false)+`) AS w`,
		[]any{&reqs, &used, &complete}, card.CardID, card.UserID, card.EffectiveAt, *card.ExpiresAt)
	return reqs, used, complete, err
}

func (r *Runtime) portalWindowState(ctx context.Context, card Card, kind WindowKind, now time.Time) (PortalWindow, bool, error) {
	st, err := r.windowState(ctx, card, kind, now)
	if err != nil {
		return PortalWindow{Status: PortalWindowUnknown}, true, err
	}
	if st != nil {
		if st.Pending || st.Coverage != CoverageVerified ||
			st.CapacityUSD == nil || *st.CapacityUSD <= 0 ||
			!finiteWindowAmount(*st.CapacityUSD) || !finiteWindowAmount(st.UsedUSD) {
			return PortalWindow{Status: PortalWindowUnknown}, true, nil
		}
		used := st.UsedUSD
		capUSD := *st.CapacityUSD
		pct := t3UsedPercent(used, capUSD)
		starts := st.StartsAt.UTC().Format(time.RFC3339)
		pw := PortalWindow{
			Status:      PortalWindowVerified,
			UsedUSD:     &used,
			CapacityUSD: &capUSD,
			UsedPercent: &pct,
			StartsAt:    &starts,
		}
		if st.EndsAt.After(now) {
			resets := st.EndsAt.UTC().Format(time.RFC3339)
			pw.ResetsAt = &resets
		}
		return pw, false, nil
	}

	vst, pendingReason, err := r.virtualWindowState(ctx, card, kind, now)
	if err != nil {
		return PortalWindow{Status: PortalWindowUnknown}, true, err
	}
	if pendingReason != "" || vst == nil || vst.Pending || vst.CapacityUSD == nil || *vst.CapacityUSD <= 0 {
		return PortalWindow{Status: PortalWindowUnknown}, true, nil
	}
	zero := 0.0
	capUSD := *vst.CapacityUSD
	pct := 0.0
	return PortalWindow{
		Status:      PortalWindowIdleReady,
		UsedUSD:     &zero,
		CapacityUSD: &capUSD,
		UsedPercent: &pct,
	}, false, nil
}
