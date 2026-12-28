package hosting

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

type RecordIdentityStatus string

const (
	RecordNoCard           RecordIdentityStatus = "no_card"
	RecordMatched          RecordIdentityStatus = "matched"
	RecordAmbiguous        RecordIdentityStatus = "multiple_key_groups"
	RecordIdentityConflict RecordIdentityStatus = "native_identity_conflict"
)

// RecordIdentity reads the native topology, not supplier eligibility or
// subscription entitlement. Multiple live Key groups (including a NULL group
// alongside the request group) make the business chain ambiguous. Candidate
// order and health belong to the native scheduler; only membership is checked.
func RecordIdentity(ctx context.Context, q Querier, scope RequestWindowScope, keyID, accountID int64) (RecordIdentityStatus, time.Time, error) {
	if scope.UserID <= 0 || scope.GroupID <= 0 || keyID <= 0 || accountID <= 0 {
		return "", time.Time{}, ErrInvalidEvent
	}
	var at time.Time
	var hasCard, exact, otherGroup, candidate bool
	err := queryRow(ctx, q, `WITH clock AS (SELECT statement_timestamp() AS at),
		live_keys AS MATERIALIZED (
			SELECT id, group_id FROM public.api_keys, clock
			WHERE user_id=$1 AND deleted_at IS NULL AND status='active'
			  AND (expires_at IS NULL OR expires_at>clock.at))
		SELECT clock.at,
			EXISTS (SELECT 1 FROM hosting.card WHERE user_id=$1),
			EXISTS (SELECT 1 FROM live_keys k JOIN public.groups g ON g.id=k.group_id
			        WHERE k.id=$3 AND g.id=$2 AND g.deleted_at IS NULL AND g.status='active'),
			EXISTS (SELECT 1 FROM live_keys WHERE group_id IS DISTINCT FROM $2::bigint),
			EXISTS (SELECT 1 FROM public.account_groups WHERE account_id=$4 AND group_id=$2)
		FROM clock`, []any{&at, &hasCard, &exact, &otherGroup, &candidate}, scope.UserID, scope.GroupID, keyID, accountID)
	if err != nil {
		return "", time.Time{}, err
	}
	switch {
	case !hasCard:
		return RecordNoCard, at, nil
	case !exact || !candidate:
		return RecordIdentityConflict, at, nil
	case otherGroup:
		return RecordAmbiguous, at, nil
	default:
		return RecordMatched, at, nil
	}
}

// CaptureRecordCard freezes the business card in a consistent read-only
// snapshot before first dispatch. This does not admit, block or reserve usage.
func CaptureRecordCard(ctx context.Context, db *sql.DB, scope RequestWindowScope, keyID, accountID int64) (RequestAdmission, RecordIdentityStatus, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return RequestAdmission{}, "", err
	}
	defer func() { _ = tx.Rollback() }()
	status, at, err := RecordIdentity(ctx, tx, scope, keyID, accountID)
	if err != nil || status != RecordMatched {
		return RequestAdmission{}, status, err
	}
	rt := NewRuntime(tx)
	cards, err := rt.ListCards(ctx, scope.UserID)
	if err != nil {
		return RequestAdmission{}, "", err
	}
	if len(cards) == 0 {
		return RequestAdmission{}, RecordNoCard, nil
	}
	for i, card := range cards {
		if card.IsCurrent {
			cards = cards[i:]
			break
		}
	}
	for i, card := range cards {
		if card.EffectiveAt.After(at) {
			if card.IsCurrent {
				return RequestAdmission{}, RecordMatched, nil
			}
			continue
		}
		if card.ExpiresAt != nil && !at.Before(*card.ExpiresAt) {
			continue
		}
		if ValidateCardInterval(card, at) != nil || strings.TrimSpace(card.EvidenceRef) == "" {
			return RequestAdmission{}, RecordMatched, nil
		}
		// Missing/untrusted windows do not erase a proven card. Advance only
		// on exhaustion established with both windows trusted.
		if i < len(cards)-1 {
			five, fp, err := rt.previewRequestWindow(ctx, scope, card, Window5h, at)
			if err != nil {
				return RequestAdmission{}, "", err
			}
			seven, sp, err := rt.previewRequestWindow(ctx, scope, card, Window7d, at)
			if err != nil {
				return RequestAdmission{}, "", err
			}
			if fp == "" && sp == "" && five != nil && seven != nil && (five.RemainingUSD <= 0 || seven.RemainingUSD <= 0) {
				continue
			}
		}
		return RequestAdmission{userID: scope.UserID, cardID: card.CardID, admittedAt: at}, RecordMatched, nil
	}
	return RequestAdmission{}, RecordMatched, nil
}
