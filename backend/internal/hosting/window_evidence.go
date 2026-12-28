package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type windowEvidenceStatus string

const (
	windowEvidenceMissing windowEvidenceStatus = "missing"
	windowEvidencePending windowEvidenceStatus = "pending"
	windowEvidenceTrusted windowEvidenceStatus = "trusted"
)

type windowBoundaryStatus string

const (
	windowBoundaryUnknown  windowBoundaryStatus = "unknown"
	windowBoundaryMatch    windowBoundaryStatus = "match"
	windowBoundaryConflict windowBoundaryStatus = "conflict"
)

// windowEvidenceBounds must come from independent, already proven evidence.
// Stored bounds alone cannot supply this input.
type windowEvidenceBounds struct {
	StartsAt time.Time
	EndsAt   time.Time
}

// windowEvidenceReport contains diagnostics only, not amounts, source records,
// or an admission or settlement decision. WindowStateTrusted mirrors the live
// reader; Status additionally flags an explicit external boundary conflict as
// pending. For a missing row, the stored-window dimensions do not apply.
type windowEvidenceReport struct {
	Status               windowEvidenceStatus
	BoundaryProvided     bool
	Boundary             windowBoundaryStatus
	CoverageVerified     bool
	EvidenceRefPresent   bool
	StartWithinCardTerm  bool
	StoredCapacityUsable bool
	AttributionComplete  bool
	WindowStateTrusted   bool
}

// reconcileWindowEvidence inspects one window at observedAt using business IDs
// supplied by trusted server code. observedAt selects the window and card term;
// attribution is live at the transaction snapshot, not an as-of reconstruction.
func reconcileWindowEvidence(ctx context.Context, db *sql.DB, userID, cardID int64, kind WindowKind, observedAt time.Time, expected *windowEvidenceBounds) (windowEvidenceReport, error) {
	if db == nil || userID <= 0 || cardID <= 0 || observedAt.IsZero() {
		return windowEvidenceReport{}, fmt.Errorf("hosting window evidence: invalid observation")
	}
	if kind != Window5h && kind != Window7d {
		return windowEvidenceReport{}, fmt.Errorf("hosting window evidence: window kind must be 5h or 7d")
	}
	if expected != nil && (expected.StartsAt.IsZero() || expected.EndsAt.IsZero() || !expected.StartsAt.Before(expected.EndsAt)) {
		return windowEvidenceReport{}, fmt.Errorf("hosting window evidence: invalid expected bounds")
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return windowEvidenceReport{}, err
	}
	defer func() { _ = tx.Rollback() }()
	card := Card{CardID: cardID, UserID: userID}
	var expires sql.NullTime
	var txTime time.Time
	err = queryRow(ctx, tx, `SELECT effective_at, expires_at, transaction_timestamp() FROM hosting.card WHERE user_id=$1 AND card_id=$2`,
		[]any{&card.EffectiveAt, &expires, &txTime}, userID, cardID)
	if errors.Is(err, sql.ErrNoRows) {
		return windowEvidenceReport{}, ErrCardNotFound
	}
	if err != nil {
		return windowEvidenceReport{}, err
	}
	if observedAt.After(txTime) {
		return windowEvidenceReport{}, fmt.Errorf("hosting window evidence: observation is in the future")
	}
	if expires.Valid {
		card.ExpiresAt = &expires.Time
	}
	if err := ValidateCardInterval(card, observedAt); err != nil {
		return windowEvidenceReport{}, err
	}

	rt := NewRuntime(tx)
	w, err := rt.WindowAtTime(ctx, cardID, kind, observedAt)
	report := windowEvidenceReport{BoundaryProvided: expected != nil, Boundary: windowBoundaryUnknown}
	switch {
	case errors.Is(err, ErrNoWindow):
		report.Status = windowEvidenceMissing
	case err != nil:
		return windowEvidenceReport{}, err
	default:
		if expected != nil {
			report.Boundary = windowBoundaryConflict
			if expected.StartsAt.Equal(w.StartsAt) && expected.EndsAt.Equal(w.EndsAt) {
				report.Boundary = windowBoundaryMatch
			}
		}
		used, complete, err := rt.windowUsageEvidence(ctx, card, w, AmountField)
		if err != nil {
			return windowEvidenceReport{}, err
		}
		report.CoverageVerified = w.CoverageStatus == CoverageVerified
		report.EvidenceRefPresent = strings.TrimSpace(w.EvidenceRef) != ""
		report.StartWithinCardTerm = !w.StartsAt.Before(card.EffectiveAt)
		report.StoredCapacityUsable = w.CapacityUSD != nil && *w.CapacityUSD > 0 && finiteWindowAmount(*w.CapacityUSD)
		report.AttributionComplete = complete
		// Keep in sync with windowState's Pending predicate. The term was
		// checked above, and a finite exhausted balance is still trusted.
		report.WindowStateTrusted = report.StartWithinCardTerm && report.CoverageVerified && report.EvidenceRefPresent &&
			report.StoredCapacityUsable && complete && finiteWindowAmount(used) && finiteWindowAmount(*w.CapacityUSD-used)
		report.Status = windowEvidencePending
		if report.WindowStateTrusted && report.Boundary != windowBoundaryConflict {
			report.Status = windowEvidenceTrusted
		}
	}
	if err := tx.Commit(); err != nil {
		return windowEvidenceReport{}, err
	}
	return report, nil
}
