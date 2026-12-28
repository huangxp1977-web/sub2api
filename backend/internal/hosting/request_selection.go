package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// SelectRequestAdmission is for a new request at an entry point already known
// to be hosted. The caller must supply the authenticated userID; neither the
// user row nor the presence of cards enables hosting. Retries and settlement
// must use the original frozen admission, not run selection again.
//
// This serializes selection and pointer changes by this function, not in-flight
// usage across settlement. A RequestAdmission is not a quota reservation.
func (r *Runtime) SelectRequestAdmission(ctx context.Context, userID int64, now time.Time) (RequestAdmission, Admission, error) {
	if ctx == nil || userID <= 0 || now.IsZero() {
		return RequestAdmission{}, Admission{}, errors.New("hosting: invalid request selection input")
	}
	if _, ok := RequestAdmissionFromContext(ctx); ok {
		return RequestAdmission{}, Admission{}, errors.New("hosting: request admission already frozen")
	}
	if r == nil || r.qu == nil {
		return RequestAdmission{}, Admission{}, errors.New("hosting: request selection database unavailable")
	}
	db, ok := r.qu.(requestAdmissionDB)
	if !ok || db == (*sql.DB)(nil) {
		return RequestAdmission{}, Admission{}, errors.New("hosting: request selection requires a transaction-capable database")
	}
	for attempt := 0; ; attempt++ {
		a, decision, err := selectRequestAdmission(ctx, db, userID, now)
		// A waiter can acquire its repeatable-read snapshot before the preceding
		// selector commits. Locking the card rows detects a stale pointer write;
		// restart with a fresh snapshot, never reuse the stale decision.
		var pgErr interface{ SQLState() string }
		if attempt == 2 || !errors.As(err, &pgErr) || pgErr.SQLState() != "40001" || ctx.Err() != nil {
			return a, decision, err
		}
	}
}

func selectRequestAdmission(ctx context.Context, db requestAdmissionDB, userID int64, now time.Time) (RequestAdmission, Admission, error) {
	// Keep window boundaries, usage sums and coverage checks in one snapshot.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: begin request selection: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// NO KEY UPDATE conflicts with other selectors without blocking the FK's
	// key-share lock just to insert a usage log for this user.
	var lockedID int64
	err = queryRow(ctx, tx, `SELECT id FROM public.users WHERE id=$1 FOR NO KEY UPDATE`, []any{&lockedID}, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return RequestAdmission{}, Admission{Blocked: []BlockReason{BlockCardNotFound}}, nil
	}
	if err != nil {
		return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: lock request selection user: %w", err)
	}

	cards, err := lockRequestSelectionCards(ctx, tx, lockedID)
	if err != nil {
		return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: load request selection cards: %w", err)
	}
	start := 0 // With no pointer, start at the lowest business ordinal.
	for i, card := range cards {
		if card.IsCurrent {
			start = i
			break
		}
	}

	reader := NewRuntime(tx)
	activeEmails, err := reader.ActiveBoundAccountEmails(ctx, lockedID)
	if err != nil {
		return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: load active bound accounts: %w", err)
	}
	ordered := make([]Card, 0, len(cards))
	ordered = append(ordered, cards[start:]...)
	if start > 0 {
		cur := cards[start]
		curActive := cur.BoundAccountID != nil
		if curActive {
			_, curActive = activeEmails[*cur.BoundAccountID]
		}
		// If the is_current card's bound account was deleted/moved, fall back to
		// earlier active bound cards rather than failing with BlockCardNotFound.
		if !curActive {
			ordered = append(ordered, cards[:start]...)
		}
	}
	decision := Admission{Blocked: []BlockReason{BlockCardNotFound}}
	for _, card := range ordered {
		if card.BoundAccountID == nil {
			continue
		}
		if _, ok := activeEmails[*card.BoundAccountID]; !ok {
			continue
		}
		decision, err = reader.checkCardAdmission(ctx, card, now)
		if err != nil {
			return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: check request selection card: %w", err)
		}
		// Only proven expiry or exhaustion with both windows trusted advances.
		if decision.Expired || (len(decision.PendingReasons) == 0 && len(decision.Blocked) != 0) {
			continue
		}
		if decision.Allowed && !card.IsCurrent {
			// Clear first so the partial unique index is satisfied at each step.
			// Neither change is visible until this transaction commits.
			if _, err := tx.ExecContext(ctx, `UPDATE hosting.card SET is_current=false WHERE user_id=$1 AND is_current`, lockedID); err != nil {
				return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: clear request selection pointer: %w", err)
			}
			var updatedID int64
			if err := queryRow(ctx, tx, `UPDATE hosting.card SET is_current=true WHERE user_id=$1 AND card_id=$2 RETURNING card_id`,
				[]any{&updatedID}, lockedID, card.CardID); err != nil {
				return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: set request selection pointer: %w", err)
			}
		}
		break
	}
	if err := tx.Commit(); err != nil {
		return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: finish request selection: %w", err)
	}
	if !decision.Allowed {
		return RequestAdmission{}, decision, nil
	}
	return RequestAdmission{userID: userID, cardID: decision.CardID, admittedAt: now}, decision, nil
}

func lockRequestSelectionCards(ctx context.Context, tx *sql.Tx, userID int64) ([]Card, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+cardColumns+` FROM hosting.card WHERE user_id=$1 ORDER BY ordinal FOR SHARE`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var cards []Card
	for rows.Next() {
		card, err := scanCard(rows)
		if err != nil {
			return nil, err
		}
		cards = append(cards, card)
	}
	return cards, rows.Err()
}
