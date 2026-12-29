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
// It never exposes raw card_id, group_id, account_id, or backup providers.
// BoundAccountName is populated ONLY by ReadAdminPortalCards and is always nil on customer endpoints.
type PortalCard struct {
	ID                      string       `json:"id"`
	Ordinal                 int          `json:"ordinal"`
	Label                   string       `json:"label"`
	MaskedClaudeID          *string      `json:"masked_claude_id"`
	BoundAccountName        *string      `json:"bound_account_name,omitempty"`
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
// for the customer portal. It never writes to the database, hides cards whose
// bound Claude account is deleted or removed from the user's active hosting group,
// and never exposes raw bound_account_name.
func (r *Runtime) ReadUserPortalCards(ctx context.Context, userID int64, now time.Time) ([]PortalCard, error) {
	return r.readPortalCardsTx(ctx, userID, now, false)
}

// ReadAdminPortalCards builds the read-only hosting card view for admins,
// including raw bound_account_name for each active bound Claude account.
func (r *Runtime) ReadAdminPortalCards(ctx context.Context, userID int64, now time.Time) ([]PortalCard, error) {
	return r.readPortalCardsTx(ctx, userID, now, true)
}

func (r *Runtime) readPortalCardsTx(ctx context.Context, userID int64, now time.Time, includeRawAccount bool) ([]PortalCard, error) {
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
		out, err := NewRuntime(tx).readUserPortalCards(ctx, userID, now, includeRawAccount)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("hosting portal cards: finish read-only snapshot: %w", err)
		}
		return out, nil
	}
	return r.readUserPortalCards(ctx, userID, now, includeRawAccount)
}

type portalCardReadCache struct {
	policiesLoaded bool
	policies       []PolicyVersion
}

func (c *portalCardReadCache) capacityForPlanWindow(ctx context.Context, r *Runtime, planCode *string, startsAt time.Time, kind WindowKind) (*float64, error) {
	if !c.policiesLoaded {
		list, err := r.ListPolicyVersions(ctx)
		if err != nil {
			return nil, err
		}
		c.policies = list
		c.policiesLoaded = true
	}
	v, err := resolvePolicyForPlanWindow(c.policies, planCode, startsAt, time.Time{})
	if err != nil {
		return nil, err
	}
	var capUSD float64
	switch kind {
	case Window5h:
		capUSD = v.Capacity5hUSD
	case Window7d:
		capUSD = v.Capacity7dUSD
	default:
		return nil, fmt.Errorf("%w: unknown window kind", ErrInvalidEvent)
	}
	return &capUSD, nil
}

func (r *Runtime) readUserPortalCards(ctx context.Context, userID int64, now time.Time, includeRawAccount bool) ([]PortalCard, error) {
	cards, err := r.ListCards(ctx, userID)
	if err != nil {
		return nil, err
	}

	nonExpired := make([]Card, 0, len(cards))
	for _, c := range cards {
		expired, _ := cardTerm(c, now)
		if !expired {
			nonExpired = append(nonExpired, c)
		}
	}
	if len(nonExpired) == 0 {
		return []PortalCard{}, nil
	}

	activeEmails, err := r.ActiveBoundAccountEmails(ctx, userID)
	if err != nil {
		return nil, err
	}

	var cache portalCardReadCache
	resolveCap := func(ctx context.Context, planCode *string, startsAt time.Time, kind WindowKind) (*float64, error) {
		return cache.capacityForPlanWindow(ctx, r, planCode, startsAt, kind)
	}

	out := make([]PortalCard, 0, len(nonExpired))
	for _, c := range nonExpired {
		if c.BoundAccountID == nil {
			continue
		}
		email, ok := activeEmails[*c.BoundAccountID]
		if !ok {
			continue
		}
		expired, termPending := cardTerm(c, now)
		active := termPending == ""

		pc := PortalCard{
			ID:             T3OpaqueCardID(c.CardID),
			Ordinal:        c.Ordinal,
			Label:          fmt.Sprintf("Claude 卡 %d", len(out)+1),
			MaskedClaudeID: MaskClaudeIdentifier(email),
			PlanCode:       normalizePortalPlanCode(c.PlanCode),
			EffectiveAt:    c.EffectiveAt.UTC().Format(time.RFC3339),
			Active:         active,
			Expired:        expired,
			IsCurrent:      c.IsCurrent,
			FiveHour:       PortalWindow{Status: PortalWindowUnknown},
			SevenDay:       PortalWindow{Status: PortalWindowUnknown},
			HasPending:     termPending != "",
		}
		if includeRawAccount && email != "" {
			raw := email
			pc.BoundAccountName = &raw
		}
		if c.ExpiresAt != nil {
			expStr := c.ExpiresAt.UTC().Format(time.RFC3339)
			pc.ExpiresAt = &expStr
		}

		var cum knownCardCumulative
		if c.ExpiresAt != nil && !now.Before(c.EffectiveAt) {
			reqs, cost, complete, err := r.cardCumulativeEvidence(ctx, c)
			if err != nil {
				return nil, err
			}
			cum = knownCardCumulative{valid: true, reqs: reqs, complete: complete}
			if complete && finiteWindowAmount(cost) {
				pc.CumulativeRequests = &reqs
				pc.CumulativeActualCostUSD = &cost
			} else {
				pc.HasPending = true
			}
		}

		if active {
			w5, pending5, err := r.portalWindowStateWithHints(ctx, c, Window5h, now, cum, resolveCap)
			if err != nil {
				return nil, err
			}
			pc.FiveHour = w5
			if pending5 {
				pc.HasPending = true
			}

			w7, pending7, err := r.portalWindowStateWithHints(ctx, c, Window7d, now, cum, resolveCap)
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

// ActiveBoundAccountEmails returns a map of account_id -> email/name for all
// active, non-deleted native Claude accounts currently assigned to the user's
// active hosting group(s). Prefers an email-shaped a.name, falling back to
// credentials/extra email_address before a non-email a.name.
func (r *Runtime) ActiveBoundAccountEmails(ctx context.Context, userID int64) (map[int64]string, error) {
	rows, err := r.qu.QueryContext(ctx, `SELECT DISTINCT a.id,
		COALESCE(
			CASE WHEN position('@' in COALESCE(a.name,'')) > 1 THEN a.name END,
			NULLIF(a.credentials->>'email_address',''),
			NULLIF(a.extra->>'email_address',''),
			NULLIF(a.name,''),
			''
		)
		FROM public.groups g
		JOIN public.user_allowed_groups uag ON uag.group_id = g.id AND uag.user_id = $1
		JOIN public.account_groups ag ON ag.group_id = g.id
		JOIN public.accounts a ON a.id = ag.account_id
		WHERE g.subscription_type = 'hosting'
			AND g.status = 'active'
			AND g.deleted_at IS NULL
			AND a.deleted_at IS NULL
			AND a.platform = 'anthropic'
			AND a.type IN ('oauth', 'setup-token')`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int64]string)
	for rows.Next() {
		var id int64
		var email string
		if err := rows.Scan(&id, &email); err != nil {
			return nil, err
		}
		out[id] = strings.TrimSpace(email)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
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
	return r.portalWindowStateWithHints(ctx, card, kind, now, knownCardCumulative{}, nil)
}

func (r *Runtime) portalWindowStateWithHints(
	ctx context.Context,
	card Card,
	kind WindowKind,
	now time.Time,
	cum knownCardCumulative,
	resolveCap policyCapacityResolver,
) (PortalWindow, bool, error) {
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
		if used > capUSD {
			used = capUSD
		}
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

	vst, pendingReason, err := r.virtualWindowStateWithHints(ctx, card, kind, now, cum, resolveCap)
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
