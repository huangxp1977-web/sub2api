// Package fulfillment defines the storage-independent fulfillment contract.
// It is deliberately not wired to the gateway until the DB owner contract and
// the atomic usage/billing adapter have passed PostgreSQL integration review.
package fulfillment

import (
	"context"
	"errors"
	"math/big"
	"sort"
	"time"
)

var (
	ErrInvalid    = errors.New("invalid fulfillment settlement")
	ErrConflict   = errors.New("fulfillment receipt conflict")
	ErrNoCapacity = errors.New("no effective fulfillment card with capacity")
	ErrUnknown    = errors.New("fulfillment evidence incomplete")
)

type Identity struct{ UserID, SubscriptionID, GroupID int64 }
type Period struct {
	ID         string
	Start, End time.Time
}
type Card struct {
	AccountID        int64
	Order            int64
	EffectiveAt      time.Time
	ServiceExpiresAt *time.Time
	Capacity         string
	Used             string
	EvidenceComplete bool
}
type Receipt struct {
	Identity                                Identity
	UsageLogID, APIKeyID, ExecutedAccountID int64
	RequestID                               string
	Period                                  Period
	// BusinessAt must be resolved by the integration adapter under an approved
	// timing policy. Neither request admission time nor now is assumed here.
	BusinessAt, SettledAt time.Time
	ActualCost, TotalCost string
}
type Assignment struct {
	Receipt       Receipt
	CardAccountID int64
}

// Store must run fn in ONE transaction shared with original usage insertion,
// financial dedup and financial effects. A nil result means all committed;
// any error (including commit failure) must leave no effects from this attempt.
// No external HTTP/Redis or gateway generation may run inside fn.
type Store interface {
	WithinSettlement(context.Context, func(Tx) error) error
}
type Tx interface {
	// Lock serializes user+subscription across ALL keys and periods; implementations
	// must validate group ownership and acquire this before reading receipts/cards.
	Lock(context.Context, Identity) error
	Find(context.Context, int64) (*Assignment, error)
	// Cards returns the authoritative business order and exact numeric aggregates
	// for this identity+period. Do not filter by supplier OAuth/schedulable status.
	Cards(context.Context, Identity, Period) ([]Card, error)
	// CommitAssignment must atomically persist the unique usage_log_id receipt and
	// shared pointer together with original usage+financial effects. No repricing.
	CommitAssignment(context.Context, Assignment) error
}

func amount(s string) (*big.Rat, error) {
	// Decimal only; Rat.SetString would also accept fractions and exponents.
	if s == "" {
		return nil, ErrInvalid
	}
	dots := 0
	for _, c := range s {
		if c == '.' {
			dots++
			if dots > 1 {
				return nil, ErrInvalid
			}
			continue
		}
		if c < '0' || c > '9' {
			return nil, ErrInvalid
		}
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() < 0 {
		return nil, ErrInvalid
	}
	return r, nil
}
func validate(r Receipt) error {
	if r.Identity.UserID <= 0 || r.Identity.SubscriptionID <= 0 || r.Identity.GroupID <= 0 || r.UsageLogID <= 0 || r.APIKeyID <= 0 || r.ExecutedAccountID <= 0 || r.RequestID == "" || r.Period.ID == "" || r.BusinessAt.IsZero() || r.SettledAt.IsZero() || !r.Period.Start.Before(r.Period.End) || r.BusinessAt.Before(r.Period.Start) || !r.BusinessAt.Before(r.Period.End) || r.SettledAt.Before(r.BusinessAt) {
		return ErrInvalid
	}
	if _, err := amount(r.ActualCost); err != nil {
		return err
	}
	_, err := amount(r.TotalCost)
	return err
}
func same(a, b Receipt) bool {
	return a.Identity == b.Identity && a.UsageLogID == b.UsageLogID && a.APIKeyID == b.APIKeyID && a.ExecutedAccountID == b.ExecutedAccountID && a.RequestID == b.RequestID && a.Period.ID == b.Period.ID && a.Period.Start.Equal(b.Period.Start) && a.Period.End.Equal(b.Period.End) && a.BusinessAt.Equal(b.BusinessAt) && equalAmount(a.ActualCost, b.ActualCost) && equalAmount(a.TotalCost, b.TotalCost)
}
func equalAmount(a, b string) bool {
	x, e := amount(a)
	y, f := amount(b)
	return e == nil && f == nil && x.Cmp(y) == 0
}

// Settle applies whole-request allocation. A crossing request stays on its card;
// only the next serialized settlement can advance. A replay returns the original
// assignment even if its card has since expired. SettledAt may differ on retry.
func Settle(ctx context.Context, store Store, r Receipt) (Assignment, error) {
	var out Assignment
	if store == nil {
		return out, ErrInvalid
	}
	if err := validate(r); err != nil {
		return out, err
	}
	err := store.WithinSettlement(ctx, func(tx Tx) error {
		if err := tx.Lock(ctx, r.Identity); err != nil {
			return err
		}
		old, err := tx.Find(ctx, r.UsageLogID)
		if err != nil {
			return err
		}
		if old != nil {
			if !same(old.Receipt, r) {
				return ErrConflict
			}
			out = *old
			return nil
		}
		cards, err := tx.Cards(ctx, r.Identity, r.Period)
		if err != nil {
			return err
		}
		cards = append([]Card(nil), cards...)
		sort.Slice(cards, func(i, j int) bool {
			if cards[i].Order == cards[j].Order {
				return cards[i].AccountID < cards[j].AccountID
			}
			return cards[i].Order < cards[j].Order
		})
		seen := map[int64]bool{}
		for _, c := range cards {
			if c.AccountID <= 0 || seen[c.AccountID] {
				return ErrInvalid
			}
			seen[c.AccountID] = true
			if c.EffectiveAt.IsZero() {
				return ErrUnknown
			}
			if r.BusinessAt.Before(c.EffectiveAt) || (c.ServiceExpiresAt != nil && !r.BusinessAt.Before(*c.ServiceExpiresAt)) {
				continue
			}
			if !c.EvidenceComplete {
				return ErrUnknown
			}
			limit, e := amount(c.Capacity)
			if e != nil {
				return ErrUnknown
			}
			used, e := amount(c.Used)
			if e != nil {
				return ErrUnknown
			}
			if used.Cmp(limit) >= 0 {
				continue
			}
			out = Assignment{Receipt: r, CardAccountID: c.AccountID}
			return tx.CommitAssignment(ctx, out)
		}
		return ErrNoCapacity
	})
	if err != nil {
		return Assignment{}, err
	}
	return out, nil
}
