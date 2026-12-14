package fulfillment

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"
)

type fakeStore struct {
	mu               sync.Mutex
	cards            []Card
	receipts         map[int64]Assignment
	fail             bool
	financial, usage int
}
type fakeTx struct {
	s                *fakeStore
	cards            []Card
	receipts         map[int64]Assignment
	financial, usage int
}

func (s *fakeStore) WithinSettlement(ctx context.Context, fn func(Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx := &fakeTx{s: s, cards: append([]Card(nil), s.cards...), receipts: map[int64]Assignment{}, financial: s.financial, usage: s.usage}
	for k, v := range s.receipts {
		tx.receipts[k] = v
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.cards, s.receipts, s.financial, s.usage = tx.cards, tx.receipts, tx.financial, tx.usage
	return nil
}
func (tx *fakeTx) Lock(_ context.Context, id Identity) error {
	if id != (Identity{1, 2, 3}) {
		return ErrInvalid
	}
	return nil
}
func (tx *fakeTx) Find(_ context.Context, id int64) (*Assignment, error) {
	a, ok := tx.receipts[id]
	if !ok {
		return nil, nil
	}
	return &a, nil
}
func (tx *fakeTx) Cards(context.Context, Identity, Period) ([]Card, error) { return tx.cards, nil }
func (tx *fakeTx) CommitAssignment(_ context.Context, a Assignment) error {
	tx.financial++
	tx.usage++
	tx.receipts[a.Receipt.UsageLogID] = a
	for i := range tx.cards {
		if tx.cards[i].AccountID == a.CardAccountID {
			u, _ := amount(tx.cards[i].Used)
			c, _ := amount(a.Receipt.ActualCost)
			tx.cards[i].Used = new(big.Rat).Add(u, c).FloatString(10)
		}
	}
	if tx.s.fail {
		return errors.New("injected assignment/pointer write failure")
	}
	return nil
}
func fixture() (*fakeStore, Receipt) {
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	r := Receipt{Identity: Identity{1, 2, 3}, UsageLogID: 1, APIKeyID: 10, ExecutedAccountID: 999, RequestID: "request-1", Period: Period{"p1", at.Add(-time.Hour), at.Add(7 * 24 * time.Hour)}, BusinessAt: at, SettledAt: at.Add(time.Minute), ActualCost: "0.6", TotalCost: "0.7"}
	s := &fakeStore{receipts: map[int64]Assignment{}, cards: []Card{{AccountID: 32, Order: 1, EffectiveAt: at.Add(-time.Hour), Capacity: "140", Used: "139.8", EvidenceComplete: true}, {AccountID: 39, Order: 2, EffectiveAt: at.Add(-time.Hour), Capacity: "140", Used: "0", EvidenceComplete: true}}}
	return s, r
}
func TestCrossingAndMultiKey(t *testing.T) {
	s, r := fixture()
	a, e := Settle(context.Background(), s, r)
	if e != nil || a.CardAccountID != 32 {
		t.Fatal(a, e)
	}
	r.UsageLogID++
	r.APIKeyID++
	r.RequestID = "request-2"
	a, e = Settle(context.Background(), s, r)
	if e != nil || a.CardAccountID != 39 {
		t.Fatal(a, e)
	}
	if s.cards[0].Used != "140.4000000000" {
		t.Fatal(s.cards)
	}
}
func TestReplayAndConflict(t *testing.T) {
	s, r := fixture()
	a, e := Settle(context.Background(), s, r)
	if e != nil {
		t.Fatal(e)
	}
	r.SettledAt = r.SettledAt.Add(time.Hour)
	b, e := Settle(context.Background(), s, r)
	if e != nil || a.CardAccountID != b.CardAccountID || s.financial != 1 || s.usage != 1 {
		t.Fatal(b, e, s.financial)
	}
	r.ActualCost = "1"
	_, e = Settle(context.Background(), s, r)
	if !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
}
func TestRollback(t *testing.T) {
	s, r := fixture()
	s.fail = true
	_, e := Settle(context.Background(), s, r)
	if e == nil || len(s.receipts) != 0 || s.financial != 0 || s.usage != 0 || s.cards[0].Used != "139.8" {
		t.Fatal(e, s)
	}
	s.fail = false
	if _, e = Settle(context.Background(), s, r); e != nil || s.financial != 1 {
		t.Fatal(e)
	}
}
func TestConcurrentKeys(t *testing.T) {
	s, r := fixture()
	s.cards[0].Used = "139"
	r.ActualCost = "1"
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			x := r
			x.UsageLogID = int64(i + 1)
			x.APIKeyID = int64(i + 10)
			x.RequestID = fmt.Sprint("req-", i)
			_, e := Settle(context.Background(), s, x)
			errs <- e
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	n := 0
	for _, a := range s.receipts {
		if a.CardAccountID == 32 {
			n++
		}
	}
	if n != 1 || len(s.receipts) != 20 || s.financial != 20 {
		t.Fatal(n, s.financial)
	}
}
func TestNoFutureOrExpiredCard(t *testing.T) {
	for _, kind := range []string{"future", "expired", "full", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			s, r := fixture()
			s.cards = s.cards[:1]
			want := ErrNoCapacity
			switch kind {
			case "future":
				s.cards[0].EffectiveAt = r.BusinessAt.Add(time.Second)
			case "expired":
				s.cards[0].ServiceExpiresAt = &r.BusinessAt
			case "full":
				s.cards[0].Used = "140"
			case "unknown":
				s.cards[0].EvidenceComplete = false
				want = ErrUnknown
			}
			_, e := Settle(context.Background(), s, r)
			if !errors.Is(e, want) || s.financial != 0 {
				t.Fatal(e)
			}
		})
	}
}
func TestLateSettlementStaysExplicitPeriod(t *testing.T) {
	s, r := fixture()
	r.SettledAt = r.Period.End.Add(time.Hour)
	a, e := Settle(context.Background(), s, r)
	if e != nil || a.Receipt.Period.ID != "p1" {
		t.Fatal(a, e)
	}
	r.UsageLogID++
	r.BusinessAt = r.Period.End
	_, e = Settle(context.Background(), s, r)
	if !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
}
func TestExactAmountsAndZero(t *testing.T) {
	s, r := fixture()
	s.cards[0].Used = "139.9999999999"
	r.ActualCost = "0.0000000002"
	_, e := Settle(context.Background(), s, r)
	if e != nil || s.cards[0].Used != "140.0000000001" {
		t.Fatal(s.cards, e)
	}
	r.UsageLogID++
	r.ActualCost = "0"
	a, e := Settle(context.Background(), s, r)
	if e != nil || a.CardAccountID != 39 {
		t.Fatal(a, e)
	}
}
func TestInvalidAndIsolation(t *testing.T) {
	for _, kind := range []string{"identity", "negative", "nan", "fraction", "missingtime", "period", "duplicatecard"} {
		t.Run(kind, func(t *testing.T) {
			s, r := fixture()
			switch kind {
			case "identity":
				r.Identity.UserID = 8
			case "negative":
				r.ActualCost = "-1"
			case "nan":
				r.TotalCost = "NaN"
			case "fraction":
				r.TotalCost = "1/2"
			case "missingtime":
				r.BusinessAt = time.Time{}
			case "period":
				r.Period.ID = ""
			case "duplicatecard":
				s.cards[0].Used = "140"
				s.cards[1].AccountID = 32
			}
			_, e := Settle(context.Background(), s, r)
			if e == nil || s.financial != 0 {
				t.Fatal(e)
			}
		})
	}
}
func TestCanceledRollback(t *testing.T) {
	s, r := fixture()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, e := Settle(ctx, s, r)
	if !errors.Is(e, context.Canceled) || s.financial != 0 {
		t.Fatal(e)
	}
}
