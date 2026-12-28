package hosting

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

// AuditCardTermIssue reports a card with a missing, inverted, or
// non-Beijing-calendar-month expiry.
type AuditCardTermIssue struct {
	CardID            int64      `json:"card_id"`
	UserID            int64      `json:"user_id"`
	Ordinal           int        `json:"ordinal"`
	Reason            string     `json:"reason"`
	EffectiveAt       time.Time  `json:"effective_at"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	ExpectedExpiresAt time.Time  `json:"expected_expires_at"`
	EvidenceRef       string     `json:"evidence_ref"`
}

// AuditNullPlanCodeCard reports a card whose plan_code is NULL or blank.
type AuditNullPlanCodeCard struct {
	CardID      int64  `json:"card_id"`
	UserID      int64  `json:"user_id"`
	Ordinal     int    `json:"ordinal"`
	PlanCode    string `json:"plan_code,omitempty"`
	EvidenceRef string `json:"evidence_ref"`
}

// AuditMultipleCurrentUser reports a user with more than one is_current=true card.
type AuditMultipleCurrentUser struct {
	UserID  int64   `json:"user_id"`
	CardIDs []int64 `json:"card_ids"`
}

// AuditWindowIssue reports an invalid hosting.card_window row or overlap.
type AuditWindowIssue struct {
	WindowID       int64          `json:"window_id"`
	OtherWindowID  int64          `json:"other_window_id,omitempty"`
	CardID         int64          `json:"card_id"`
	WindowKind     WindowKind     `json:"window_kind"`
	Reason         string         `json:"reason"`
	StartsAt       time.Time      `json:"starts_at"`
	EndsAt         time.Time      `json:"ends_at"`
	CapacityUSD    *float64       `json:"capacity_usd,omitempty"`
	CoverageStatus CoverageStatus `json:"coverage_status"`
	EvidenceRef    string         `json:"evidence_ref"`
}

// AuditAttributionIssue reports an invalid, orphaned, mismatched, or
// out-of-term hosting.usage_attribution row.
type AuditAttributionIssue struct {
	UsageLogID     int64      `json:"usage_log_id"`
	CardID         *int64     `json:"card_id,omitempty"`
	Status         string     `json:"status"`
	Reason         string     `json:"reason"`
	CardUserID     *int64     `json:"card_user_id,omitempty"`
	UsageUserID    *int64     `json:"usage_user_id,omitempty"`
	UsageCreatedAt *time.Time `json:"usage_created_at,omitempty"`
	PendingReason  string     `json:"pending_reason,omitempty"`
	EvidenceRef    string     `json:"evidence_ref"`
}

// AuditCardSummary summarizes windows, attributions, and native actual_cost per card.
type AuditCardSummary struct {
	CardID           int64      `json:"card_id"`
	UserID           int64      `json:"user_id"`
	Ordinal          int        `json:"ordinal"`
	PlanCode         *string    `json:"plan_code,omitempty"`
	EffectiveAt      time.Time  `json:"effective_at"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	IsCurrent        bool       `json:"is_current"`
	Active           bool       `json:"active"`
	Window5hCount    int        `json:"window_5h_count"`
	Window7dCount    int        `json:"window_7d_count"`
	AssignedCount    int        `json:"assigned_count"`
	LateSettledCount int        `json:"late_settled_count,omitempty"`
	PendingCount     int        `json:"pending_count"`
	ActualCostSum    float64    `json:"actual_cost_sum"`
}

// AuditReport is the read-only reconciliation snapshot of the three hosting
// tables (hosting.card, hosting.card_window, hosting.usage_attribution) against
// public.usage_logs.
type AuditReport struct {
	CheckedAt               time.Time                  `json:"checked_at"`
	CardCount               int                        `json:"card_count"`
	WindowCount             int                        `json:"window_count"`
	AttributionCount        int                        `json:"attribution_count"`
	PendingAttributionCount int                        `json:"pending_attribution_count"`
	LateSettledCount        int                        `json:"late_settled_count,omitempty"`
	CardTermIssues          []AuditCardTermIssue       `json:"card_term_issues,omitempty"`
	NullPlanCodeCards       []AuditNullPlanCodeCard    `json:"null_plan_code_cards,omitempty"`
	MultipleCurrentUsers    []AuditMultipleCurrentUser `json:"multiple_current_users,omitempty"`
	WindowIssues            []AuditWindowIssue         `json:"window_issues,omitempty"`
	AttributionIssues       []AuditAttributionIssue    `json:"attribution_issues,omitempty"`
	CardSummaries           []AuditCardSummary         `json:"card_summaries,omitempty"`
	BlockingErrorCount      int                        `json:"blocking_error_count"`
}

type auditAttributionRow struct {
	UsageLogID     int64
	Status         string
	CardID         sql.NullInt64
	PendingReason  sql.NullString
	EvidenceRef    sql.NullString
	AssignedAt     sql.NullTime
	UsageAt        sql.NullTime
	LogID          sql.NullInt64
	UsageUserID    sql.NullInt64
	UsageCreatedAt sql.NullTime
	ActualCost     sql.NullFloat64
}

func isNilQuerier(q Querier) bool {
	if q == nil {
		return true
	}
	v := reflect.ValueOf(q)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return v.IsNil()
	default:
		return false
	}
}

// validLateSettledEvidence validates cross-expiry late-settlement proofs
// against the exact hosting_record_v1/<usage_log_id>/<card_id>/<admitted_at>
// contract enforced by repo.go (recordEvidenceJoin/assignedUsageTime) and
// record_recovery.go (recordIntentEvidence/canSettleAcrossExpiry).
func validLateSettledEvidence(usageLogID int64, card Card, usageCreatedAt time.Time, evidence string) bool {
	if usageLogID <= 0 || card.CardID <= 0 || card.ExpiresAt == nil || usageCreatedAt.Before(*card.ExpiresAt) {
		return false
	}
	prefix := fmt.Sprintf("hosting_record_v1/%d/%d/", usageLogID, card.CardID)
	if !strings.HasPrefix(evidence, prefix) {
		return false
	}
	stamp := evidence[len(prefix):]
	admittedAt, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || admittedAt.Year() < 1 || admittedAt.Year() > 9999 || admittedAt.Nanosecond()%1000 != 0 {
		return false
	}
	if stamp != admittedAt.UTC().Format(time.RFC3339Nano) {
		return false
	}
	return admittedAt.Before(usageCreatedAt) && ValidateCardInterval(card, admittedAt) == nil
}

// AuditHostingData performs a strictly read-only inspection (SELECT only) of
// hosting.card, hosting.card_window, and hosting.usage_attribution against
// public.usage_logs (reading optional a.usage_at when present).
//
// Callers wanting a single cross-table snapshot should execute this inside
// BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY.
//
// Assigned rows whose usage_at falls inside the card interval, or whose
// usage_at is NULL with u.created_at >= card.ExpiresAt carrying a strictly
// valid hosting_record_v1/<usage_log_id>/<card_id>/<admitted_at> proof, are
// treated as valid, counted in LateSettledCount, and included in
// CardSummary.AssignedCount/ActualCostSum.
func (r *Runtime) AuditHostingData(ctx context.Context, now time.Time) (*AuditReport, error) {
	if r == nil || isNilQuerier(r.qu) {
		return nil, fmt.Errorf("hosting audit: nil runtime or querier")
	}

	cards, err := r.loadAuditCards(ctx)
	if err != nil {
		return nil, fmt.Errorf("hosting audit cards: %w", err)
	}
	windows, err := r.loadAuditWindows(ctx)
	if err != nil {
		return nil, fmt.Errorf("hosting audit windows: %w", err)
	}
	attrs, err := r.loadAuditAttributions(ctx)
	if err != nil {
		return nil, fmt.Errorf("hosting audit attributions: %w", err)
	}

	report := &AuditReport{
		CheckedAt:        now.UTC(),
		CardCount:        len(cards),
		WindowCount:      len(windows),
		AttributionCount: len(attrs),
		CardSummaries:    make([]AuditCardSummary, 0, len(cards)),
	}

	cardByID := make(map[int64]Card, len(cards))
	summaryByID := make(map[int64]*AuditCardSummary, len(cards))
	currentByUser := make(map[int64][]int64)

	for _, c := range cards {
		cardByID[c.CardID] = c
		expectedExp := BeijingCalendarMonthExpiry(c.EffectiveAt)
		switch {
		case c.ExpiresAt == nil:
			report.CardTermIssues = append(report.CardTermIssues, AuditCardTermIssue{
				CardID:            c.CardID,
				UserID:            c.UserID,
				Ordinal:           c.Ordinal,
				Reason:            "missing_expires_at",
				EffectiveAt:       c.EffectiveAt,
				ExpectedExpiresAt: expectedExp,
				EvidenceRef:       c.EvidenceRef,
			})
		case !c.ExpiresAt.After(c.EffectiveAt):
			exp := *c.ExpiresAt
			report.CardTermIssues = append(report.CardTermIssues, AuditCardTermIssue{
				CardID:            c.CardID,
				UserID:            c.UserID,
				Ordinal:           c.Ordinal,
				Reason:            "invalid_term_order",
				EffectiveAt:       c.EffectiveAt,
				ExpiresAt:         &exp,
				ExpectedExpiresAt: expectedExp,
				EvidenceRef:       c.EvidenceRef,
			})
		case !c.ExpiresAt.Equal(expectedExp):
			exp := *c.ExpiresAt
			report.CardTermIssues = append(report.CardTermIssues, AuditCardTermIssue{
				CardID:            c.CardID,
				UserID:            c.UserID,
				Ordinal:           c.Ordinal,
				Reason:            "non_calendar_month_expiry",
				EffectiveAt:       c.EffectiveAt,
				ExpiresAt:         &exp,
				ExpectedExpiresAt: expectedExp,
				EvidenceRef:       c.EvidenceRef,
			})
		}

		if c.PlanCode == nil || strings.TrimSpace(*c.PlanCode) == "" {
			rawPlan := ""
			if c.PlanCode != nil {
				rawPlan = *c.PlanCode
			}
			report.NullPlanCodeCards = append(report.NullPlanCodeCards, AuditNullPlanCodeCard{
				CardID:      c.CardID,
				UserID:      c.UserID,
				Ordinal:     c.Ordinal,
				PlanCode:    rawPlan,
				EvidenceRef: c.EvidenceRef,
			})
		}

		if c.IsCurrent {
			currentByUser[c.UserID] = append(currentByUser[c.UserID], c.CardID)
		}

		active := !now.IsZero() && ValidateCardInterval(c, now) == nil
		var expCopy *time.Time
		if c.ExpiresAt != nil {
			e := *c.ExpiresAt
			expCopy = &e
		}
		var planCopy *string
		if c.PlanCode != nil {
			p := *c.PlanCode
			planCopy = &p
		}
		report.CardSummaries = append(report.CardSummaries, AuditCardSummary{
			CardID:      c.CardID,
			UserID:      c.UserID,
			Ordinal:     c.Ordinal,
			PlanCode:    planCopy,
			EffectiveAt: c.EffectiveAt,
			ExpiresAt:   expCopy,
			IsCurrent:   c.IsCurrent,
			Active:      active,
		})
		summaryByID[c.CardID] = &report.CardSummaries[len(report.CardSummaries)-1]
	}

	userIDs := make([]int64, 0, len(currentByUser))
	for uid, ids := range currentByUser {
		if len(ids) > 1 {
			userIDs = append(userIDs, uid)
		}
	}
	sort.Slice(userIDs, func(i, j int) bool { return userIDs[i] < userIDs[j] })
	for _, uid := range userIDs {
		ids := append([]int64(nil), currentByUser[uid]...)
		report.MultipleCurrentUsers = append(report.MultipleCurrentUsers, AuditMultipleCurrentUser{
			UserID:  uid,
			CardIDs: ids,
		})
	}

	sort.Slice(windows, func(i, j int) bool {
		if windows[i].CardID != windows[j].CardID {
			return windows[i].CardID < windows[j].CardID
		}
		if windows[i].WindowKind != windows[j].WindowKind {
			return windows[i].WindowKind < windows[j].WindowKind
		}
		if !windows[i].StartsAt.Equal(windows[j].StartsAt) {
			return windows[i].StartsAt.Before(windows[j].StartsAt)
		}
		if !windows[i].EndsAt.Equal(windows[j].EndsAt) {
			return windows[i].EndsAt.Before(windows[j].EndsAt)
		}
		return windows[i].WindowID < windows[j].WindowID
	})

	type winGroupKey struct {
		cardID int64
		kind   WindowKind
	}
	type winHighWater struct {
		windowID int64
		endsAt   time.Time
	}
	highWater := make(map[winGroupKey]winHighWater)

	for _, w := range windows {
		card, cardExists := cardByID[w.CardID]
		if !cardExists {
			report.WindowIssues = append(report.WindowIssues, newWindowIssue(w, "orphan_window", 0))
		} else if s := summaryByID[w.CardID]; s != nil {
			switch w.WindowKind {
			case Window5h:
				s.Window5hCount++
			case Window7d:
				s.Window7dCount++
			}
			if w.StartsAt.Before(card.EffectiveAt) {
				report.WindowIssues = append(report.WindowIssues, newWindowIssue(w, "window_before_card_effective", 0))
			} else if card.ExpiresAt != nil && !w.StartsAt.Before(*card.ExpiresAt) {
				report.WindowIssues = append(report.WindowIssues, newWindowIssue(w, "window_starts_at_or_after_card_expiry", 0))
			}
		}

		expectedPeriod, periodErr := Period(w.WindowKind)
		if periodErr != nil {
			report.WindowIssues = append(report.WindowIssues, newWindowIssue(w, "invalid_window_kind", 0))
		} else if w.EndsAt.Sub(w.StartsAt) != expectedPeriod {
			report.WindowIssues = append(report.WindowIssues, newWindowIssue(w, "invalid_duration", 0))
		}

		if w.CapacityUSD != nil && (!finiteWindowAmount(*w.CapacityUSD) || *w.CapacityUSD <= 0) {
			report.WindowIssues = append(report.WindowIssues, newWindowIssue(w, "invalid_capacity", 0))
		} else if w.CoverageStatus == CoverageVerified && w.CapacityUSD == nil {
			report.WindowIssues = append(report.WindowIssues, newWindowIssue(w, "verified_missing_capacity", 0))
		}
		if w.CoverageStatus == CoverageVerified && strings.TrimSpace(w.EvidenceRef) == "" {
			report.WindowIssues = append(report.WindowIssues, newWindowIssue(w, "verified_missing_evidence", 0))
		}

		if periodErr == nil && w.EndsAt.After(w.StartsAt) {
			key := winGroupKey{cardID: w.CardID, kind: w.WindowKind}
			if prev, ok := highWater[key]; ok && w.StartsAt.Before(prev.endsAt) {
				report.WindowIssues = append(report.WindowIssues, newWindowIssue(w, "overlap", prev.windowID))
			}
			if prev, ok := highWater[key]; !ok || w.EndsAt.After(prev.endsAt) {
				highWater[key] = winHighWater{windowID: w.WindowID, endsAt: w.EndsAt}
			}
		}
	}

	for _, a := range attrs {
		switch AttributionStatus(a.Status) {
		case AttrPending:
			report.PendingAttributionCount++
			if a.CardID.Valid {
				if s := summaryByID[a.CardID.Int64]; s != nil {
					s.PendingCount++
				}
			}
		case AttrAssigned:
			if !a.CardID.Valid {
				report.AttributionIssues = append(report.AttributionIssues, newAttributionIssue(a, "missing_card_id", nil))
				continue
			}
			card, ok := cardByID[a.CardID.Int64]
			if !ok {
				report.AttributionIssues = append(report.AttributionIssues, newAttributionIssue(a, "card_not_found", nil))
				continue
			}
			if !a.LogID.Valid {
				report.AttributionIssues = append(report.AttributionIssues, newAttributionIssue(a, "missing_usage_log", &card.UserID))
				continue
			}
			if !a.UsageUserID.Valid || !a.UsageCreatedAt.Valid || !a.ActualCost.Valid {
				report.AttributionIssues = append(report.AttributionIssues, newAttributionIssue(a, "incomplete_usage_log", &card.UserID))
				continue
			}

			rowInvalid := false
			if a.UsageUserID.Int64 != card.UserID {
				report.AttributionIssues = append(report.AttributionIssues, newAttributionIssue(a, "user_mismatch", &card.UserID))
				rowInvalid = true
			}
			outsideTerm := func(ts time.Time) bool {
				return ts.Before(card.EffectiveAt) || (card.ExpiresAt != nil && !ts.Before(*card.ExpiresAt))
			}
			outsideCreated := outsideTerm(a.UsageCreatedAt.Time)
			lateSettled := false
			if a.UsageAt.Valid {
				if outsideTerm(a.UsageAt.Time) {
					report.AttributionIssues = append(report.AttributionIssues, newAttributionIssue(a, "usage_outside_card_term", &card.UserID))
					rowInvalid = true
				} else if outsideCreated {
					lateSettled = true
				}
			} else if outsideCreated {
				if a.EvidenceRef.Valid && validLateSettledEvidence(a.UsageLogID, card, a.UsageCreatedAt.Time, a.EvidenceRef.String) {
					lateSettled = true
				} else {
					report.AttributionIssues = append(report.AttributionIssues, newAttributionIssue(a, "usage_outside_card_term", &card.UserID))
					rowInvalid = true
				}
			}
			if !finiteWindowAmount(a.ActualCost.Float64) {
				report.AttributionIssues = append(report.AttributionIssues, newAttributionIssue(a, "invalid_actual_cost", &card.UserID))
				rowInvalid = true
			}
			if !rowInvalid {
				if lateSettled {
					report.LateSettledCount++
				}
				if s := summaryByID[card.CardID]; s != nil {
					s.AssignedCount++
					if lateSettled {
						s.LateSettledCount++
					}
					s.ActualCostSum += a.ActualCost.Float64
				}
			}
		default:
			var cardOwner *int64
			if a.CardID.Valid {
				if card, ok := cardByID[a.CardID.Int64]; ok {
					uid := card.UserID
					cardOwner = &uid
				}
			}
			report.AttributionIssues = append(report.AttributionIssues, newAttributionIssue(a, "invalid_status", cardOwner))
		}
	}

	report.BlockingErrorCount = len(report.CardTermIssues) +
		len(report.NullPlanCodeCards) +
		len(report.MultipleCurrentUsers) +
		len(report.WindowIssues) +
		len(report.AttributionIssues)

	return report, nil
}

func newWindowIssue(w CardWindow, reason string, otherWindowID int64) AuditWindowIssue {
	var capCopy *float64
	if w.CapacityUSD != nil {
		c := *w.CapacityUSD
		capCopy = &c
	}
	return AuditWindowIssue{
		WindowID:       w.WindowID,
		OtherWindowID:  otherWindowID,
		CardID:         w.CardID,
		WindowKind:     w.WindowKind,
		Reason:         reason,
		StartsAt:       w.StartsAt,
		EndsAt:         w.EndsAt,
		CapacityUSD:    capCopy,
		CoverageStatus: w.CoverageStatus,
		EvidenceRef:    w.EvidenceRef,
	}
}

func newAttributionIssue(a auditAttributionRow, reason string, cardUserID *int64) AuditAttributionIssue {
	issue := AuditAttributionIssue{
		UsageLogID:    a.UsageLogID,
		Status:        a.Status,
		Reason:        reason,
		PendingReason: a.PendingReason.String,
		EvidenceRef:   a.EvidenceRef.String,
	}
	if a.CardID.Valid {
		cid := a.CardID.Int64
		issue.CardID = &cid
	}
	if cardUserID != nil {
		uid := *cardUserID
		issue.CardUserID = &uid
	}
	if a.UsageUserID.Valid {
		uid := a.UsageUserID.Int64
		issue.UsageUserID = &uid
	}
	if a.UsageCreatedAt.Valid {
		ts := a.UsageCreatedAt.Time
		issue.UsageCreatedAt = &ts
	}
	return issue
}

func (r *Runtime) loadAuditCards(ctx context.Context) ([]Card, error) {
	rows, err := r.qu.QueryContext(ctx, `SELECT `+cardColumns+` FROM hosting.card ORDER BY user_id, ordinal, card_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Card
	for rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *Runtime) loadAuditWindows(ctx context.Context) ([]CardWindow, error) {
	rows, err := r.qu.QueryContext(ctx, `SELECT `+windowColumns+` FROM hosting.card_window ORDER BY card_id, window_kind, starts_at, ends_at, window_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CardWindow
	for rows.Next() {
		w, err := scanWindow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (r *Runtime) loadAuditAttributions(ctx context.Context) ([]auditAttributionRow, error) {
	rows, err := r.qu.QueryContext(ctx, `SELECT
			a.usage_log_id, a.status, a.card_id, a.pending_reason, a.evidence_ref, a.assigned_at,
			u.id, u.user_id, u.created_at, u.actual_cost, a.usage_at
		FROM hosting.usage_attribution a
		LEFT JOIN public.usage_logs u ON u.id = a.usage_log_id
		ORDER BY a.usage_log_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []auditAttributionRow
	for rows.Next() {
		var a auditAttributionRow
		if err := rows.Scan(
			&a.UsageLogID, &a.Status, &a.CardID, &a.PendingReason, &a.EvidenceRef, &a.AssignedAt,
			&a.LogID, &a.UsageUserID, &a.UsageCreatedAt, &a.ActualCost, &a.UsageAt,
		); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
