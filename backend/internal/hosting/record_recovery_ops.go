package hosting

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"
)

// MaxRecordRecoveryIDs bounds an operator's exact recovery set.
const MaxRecordRecoveryIDs = 64

// RecordRecoveryStatus describes stored attribution, not a write or window outcome.
type RecordRecoveryStatus string

const (
	RecordRecoveryNotChecked              RecordRecoveryStatus = "not_checked"
	RecordRecoverySourceNotVisible        RecordRecoveryStatus = "source_not_visible"
	RecordRecoveryMissingIntent           RecordRecoveryStatus = "missing_intent"
	RecordRecoveryMissingOriginalCard     RecordRecoveryStatus = "missing_original_card"
	RecordRecoveryConflict                RecordRecoveryStatus = "conflict"
	RecordRecoveryOutsideOriginalCardTerm RecordRecoveryStatus = "outside_original_card_term"
	RecordRecoveryEligible                RecordRecoveryStatus = "eligible"
	RecordRecoveryAssigned                RecordRecoveryStatus = "assigned"
)

type RecordRecoveryItem struct {
	UsageLogID int64                `json:"usage_log_id"`
	Status     RecordRecoveryStatus `json:"status"`
	CardID     int64                `json:"card_id,omitempty"`

	evidenceRef string
}

func (item RecordRecoveryItem) matchesEvidence(original RecordRecoveryItem) bool {
	return item.UsageLogID == original.UsageLogID && item.CardID == original.CardID &&
		item.evidenceRef != "" && item.evidenceRef == original.evidenceRef
}

// ProvesAssignmentOf compares fresh stored attribution to the original eligible intent.
func (item RecordRecoveryItem) ProvesAssignmentOf(original RecordRecoveryItem) bool {
	return original.Status == RecordRecoveryEligible && item.Status == RecordRecoveryAssigned && item.matchesEvidence(original)
}

const (
	recordRecoveryTimeout  = 5 * time.Second
	recordRecoveryTimeouts = `SET LOCAL statement_timeout = '400ms'; SET LOCAL lock_timeout = '100ms'`
)

// InspectRecordRecovery checks an independently authorized tuple and exact set
// in request order. A missing or foreign native ID has the same result. The
// snapshot is advisory until ApplyRecordRecovery revalidates it under row locks.
func InspectRecordRecovery(ctx context.Context, db *sql.DB, scope RequestWindowScope, ids []int64) ([]RecordRecoveryItem, error) {
	if ctx == nil || db == nil || len(ids) == 0 || len(ids) > MaxRecordRecoveryIDs {
		return nil, ErrInvalidEvent
	}
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if !validRecordRecoveryScope(scope, id) || seen[id] {
			return nil, ErrInvalidEvent
		}
		seen[id] = true
	}

	ctx, cancel := context.WithTimeout(ctx, recordRecoveryTimeout)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, recordRecoveryTimeouts); err != nil {
		return nil, err
	}

	items := make([]RecordRecoveryItem, 0, len(ids))
	for _, id := range ids {
		item, err := inspectRecordRecoveryItem(ctx, tx, scope, id, false)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

// ApplyRecordRecovery takes the complete preflight result for the same scope.
// It never promotes a row that was not eligible in that result. The caller
// must read back the exact set, including on error, and must not retry an
// uncertain commit.
func ApplyRecordRecovery(ctx context.Context, db *sql.DB, scope RequestWindowScope, before []RecordRecoveryItem) error {
	if ctx == nil || db == nil || len(before) == 0 || len(before) > MaxRecordRecoveryIDs {
		return ErrInvalidEvent
	}
	ordered := append([]RecordRecoveryItem(nil), before...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].UsageLogID < ordered[j].UsageLogID })
	hasEligible := false
	for i, item := range ordered {
		if !validRecordRecoveryScope(scope, item.UsageLogID) || item.Status == RecordRecoverySourceNotVisible ||
			(i > 0 && ordered[i-1].UsageLogID == item.UsageLogID) {
			return ErrInvalidEvent
		}
		if item.Status == RecordRecoveryEligible {
			if item.evidenceRef == "" || item.CardID <= 0 {
				return ErrInvalidEvent
			}
			hasEligible = true
		}
	}
	if !hasEligible {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, recordRecoveryTimeout)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, recordRecoveryTimeouts); err != nil {
		return err
	}

	// Pin the entire native set before touching hosting state, including IDs
	// that will not be written. Match the row lock used by the existing writer.
	where, scopeArgs := usageLogScopeSQL("", scope)
	for _, item := range ordered {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM public.usage_logs
			WHERE id=$1 AND `+where+` FOR NO KEY UPDATE`,
			append([]any{item.UsageLogID}, scopeArgs...)...).Scan(&id); err != nil {
			return err
		}
	}

	var pending []RecordRecoveryItem
	for _, original := range ordered {
		if original.Status != RecordRecoveryEligible {
			continue
		}
		current, err := inspectRecordRecoveryItem(ctx, tx, scope, original.UsageLogID, true)
		if err != nil {
			return err
		}
		if current.ProvesAssignmentOf(original) {
			continue
		}
		if current.Status != RecordRecoveryEligible || !current.matchesEvidence(original) {
			return ErrAttributionConflict
		}
		pending = append(pending, original)
	}
	for _, item := range pending {
		result, err := recoverSettledUsage(ctx, tx, scope, item.UsageLogID)
		if err != nil {
			return err
		}
		if result.Status != AttrAssigned || result.CardID != item.CardID {
			return ErrAttributionConflict
		}
	}
	return tx.Commit()
}

func inspectRecordRecoveryItem(ctx context.Context, tx *sql.Tx, scope RequestWindowScope, id int64, lockAttribution bool) (RecordRecoveryItem, error) {
	item := RecordRecoveryItem{UsageLogID: id}
	var nativeAt time.Time
	var attributionID, cardID sql.NullInt64
	var status, reason, evidence sql.NullString
	var assignedAt sql.NullTime
	join, lock := "LEFT JOIN", ""
	if lockAttribution {
		// Apply already locked the native row; only a present attribution
		// can match the preflight intent. Lock it before reading its evidence.
		join, lock = "JOIN", " FOR UPDATE OF a"
	}
	joinWhere, joinScopeArgs := usageLogScopeSQL("u.", scope)
	err := tx.QueryRowContext(ctx, `SELECT u.created_at, a.usage_log_id, a.status, a.pending_reason, a.evidence_ref, a.card_id, a.assigned_at
		FROM public.usage_logs u `+join+` hosting.usage_attribution a ON a.usage_log_id=u.id
		WHERE u.id=$1 AND `+joinWhere+lock,
		append([]any{id}, joinScopeArgs...)...).
		Scan(&nativeAt, &attributionID, &status, &reason, &evidence, &cardID, &assignedAt)
	if errors.Is(err, sql.ErrNoRows) {
		item.Status = RecordRecoverySourceNotVisible
		if lockAttribution {
			item.Status = RecordRecoveryMissingIntent
		}
		return item, nil
	}
	if err != nil {
		return item, err
	}
	if !attributionID.Valid {
		item.Status = RecordRecoveryMissingIntent
		return item, nil
	}
	frozen, err := parseRecordIntent(scope, id, evidence.String)
	if !evidence.Valid || err != nil {
		item.Status = RecordRecoveryConflict
		return item, nil
	}

	var verifiedStatus RecordRecoveryStatus
	switch {
	case status.Valid && status.String == string(AttrPending) && !cardID.Valid && !assignedAt.Valid &&
		reason.Valid && reason.String == recordIntentReason:
		if !frozen.Valid() {
			item.Status = RecordRecoveryMissingOriginalCard
			return item, nil
		}
		verifiedStatus = RecordRecoveryEligible
	case status.Valid && status.String == string(AttrAssigned) && cardID.Valid && assignedAt.Valid &&
		!reason.Valid && frozen.Valid() && cardID.Int64 == frozen.CardID():
		verifiedStatus = RecordRecoveryAssigned
	default:
		item.Status = RecordRecoveryConflict
		return item, nil
	}

	card, err := scanCard(tx.QueryRowContext(ctx, `SELECT `+cardColumns+` FROM hosting.card
		WHERE user_id=$1 AND card_id=$2`, scope.UserID, frozen.CardID()))
	if errors.Is(err, sql.ErrNoRows) {
		item.Status = RecordRecoveryMissingOriginalCard
		return item, nil
	}
	if err != nil {
		return item, err
	}
	if ValidateCardInterval(card, frozen.AdmittedAt()) != nil ||
		(ValidateCardInterval(card, nativeAt) != nil && !canSettleAcrossExpiry(card, nativeAt, frozen)) {
		item.Status = RecordRecoveryOutsideOriginalCardTerm
		return item, nil
	}
	if verifiedStatus == RecordRecoveryAssigned && ValidateCardInterval(card, nativeAt) != nil {
		assignedCard, usageAt, err := NewRuntime(tx).AttributionForLog(ctx, id)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (assignedCard != card.CardID || !usageAt.Equal(frozen.AdmittedAt()))) {
			item.Status = RecordRecoveryConflict
			return item, nil
		}
		if err != nil {
			return item, err
		}
	}
	item.Status, item.CardID, item.evidenceRef = verifiedStatus, card.CardID, evidence.String
	return item, nil
}
