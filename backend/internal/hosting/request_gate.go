package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RequestAdmission is the frozen identity of an admitted business request.
// Its zero value is invalid. It is not a quota reservation.
type RequestAdmission struct {
	userID     int64
	cardID     int64
	admittedAt time.Time
}

func (a RequestAdmission) UserID() int64         { return a.userID }
func (a RequestAdmission) CardID() int64         { return a.cardID }
func (a RequestAdmission) AdmittedAt() time.Time { return a.admittedAt }

// Valid reports whether a request admission can be used.
func (a RequestAdmission) Valid() bool {
	return a.userID > 0 && a.cardID > 0 && !a.admittedAt.IsZero()
}

type requestAdmissionKey struct{}

// WithRequestAdmission carries a successful admission into the send context.
// A derived context cannot replace an existing admission with a different one.
func WithRequestAdmission(ctx context.Context, a RequestAdmission) (context.Context, error) {
	if ctx == nil || !a.Valid() {
		return nil, errors.New("hosting: invalid request admission or context")
	}
	if existing, ok := RequestAdmissionFromContext(ctx); ok && existing != a {
		return nil, errors.New("hosting: cannot replace frozen request admission")
	}
	return context.WithValue(ctx, requestAdmissionKey{}, a), nil
}

// RequestAdmissionFromContext retrieves the original user, card and business
// admission time for a send, retry or settlement. It does not reselect a card.
func RequestAdmissionFromContext(ctx context.Context) (RequestAdmission, bool) {
	if ctx != nil {
		if a, ok := ctx.Value(requestAdmissionKey{}).(RequestAdmission); ok && a.Valid() {
			return a, true
		}
	}
	return RequestAdmission{}, false
}

type requestAdmissionDB interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

// AuthorizeRequest checks a trusted server-selected cardID for the authenticated
// userID at now. Only an allowed decision yields a valid RequestAdmission.
// Retry and settlement consume that value instead of calling AuthorizeRequest.
// This gate requires a transaction-capable DB (such as *sql.DB) so ownership
// and CheckAdmission see the same snapshot even if the card's owner changes.
func (r *Runtime) AuthorizeRequest(ctx context.Context, userID, cardID int64, now time.Time) (RequestAdmission, Admission, error) {
	if ctx == nil || userID <= 0 || cardID <= 0 || now.IsZero() {
		return RequestAdmission{}, Admission{}, errors.New("hosting: invalid request admission input")
	}
	if r == nil || r.qu == nil {
		return RequestAdmission{}, Admission{}, errors.New("hosting: request admission database unavailable")
	}
	if _, ok := RequestAdmissionFromContext(ctx); ok {
		return RequestAdmission{}, Admission{}, errors.New("hosting: request admission already frozen")
	}
	db, ok := r.qu.(requestAdmissionDB)
	if !ok || db == (*sql.DB)(nil) {
		return RequestAdmission{}, Admission{}, errors.New("hosting: request admission requires a transaction-capable database")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: begin request admission: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var ownedID int64
	err = queryRow(ctx, tx, `SELECT card_id FROM hosting.card WHERE user_id=$1 AND card_id=$2`, []any{&ownedID}, userID, cardID)
	if errors.Is(err, sql.ErrNoRows) {
		return RequestAdmission{}, Admission{Blocked: []BlockReason{BlockCardNotFound}}, nil
	}
	if err != nil {
		return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: check request card ownership: %w", err)
	}
	decision, err := NewRuntime(tx).CheckAdmission(ctx, ownedID, now)
	if err != nil {
		return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: check request admission: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return RequestAdmission{}, Admission{}, fmt.Errorf("hosting: finish request admission: %w", err)
	}
	if !decision.Allowed {
		return RequestAdmission{}, decision, nil
	}
	return RequestAdmission{userID: userID, cardID: cardID, admittedAt: now}, decision, nil
}
