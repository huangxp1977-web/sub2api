package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
)

// HostingCardsView is the shared customer and administrator snapshot.
type HostingCardsView struct {
	AsOf  time.Time         `json:"as_of"`
	Cards []HostingCardView `json:"cards"`
}

type HostingCardView struct {
	CardID            int64             `json:"card_id"`
	Ordinal           int               `json:"ordinal"`
	EffectiveAt       time.Time         `json:"effective_at"`
	ExpiresAt         *time.Time        `json:"expires_at"`
	Active            bool              `json:"active"`
	Expired           bool              `json:"expired"`
	FiveHour          HostingWindowView `json:"five_hour"`
	SevenDay          HostingWindowView `json:"seven_day"`
	CumulativeUsedUSD *float64          `json:"cumulative_used_usd"`
}

type HostingWindowView struct {
	Status       string     `json:"status"`
	StartsAt     *time.Time `json:"starts_at"`
	EndsAt       *time.Time `json:"ends_at"`
	UsedUSD      *float64   `json:"used_usd"`
	CapacityUSD  *float64   `json:"capacity_usd"`
	RemainingUSD *float64   `json:"remaining_usd"`
	Ratio        *float64   `json:"ratio"`
}

// ListHostingCards reads only hosting cards belonging to userID.
func (s *SubscriptionService) ListHostingCards(ctx context.Context, userID int64) (HostingCardsView, error) {
	if s == nil || s.entClient == nil {
		return HostingCardsView{}, errors.New("hosting cards: missing ent client")
	}
	drv, ok := s.entClient.Driver().(*entsql.Driver)
	if !ok || drv == nil {
		return HostingCardsView{}, errors.New("hosting cards: ent driver does not expose *sql.DB")
	}
	return readHostingCards(ctx, drv.DB(), userID)
}

func readHostingCards(ctx context.Context, db *sql.DB, userID int64) (HostingCardsView, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return HostingCardsView{}, fmt.Errorf("hosting cards: begin snapshot: %w", err)
	}
	defer tx.Rollback()

	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT transaction_timestamp()`).Scan(&now); err != nil {
		return HostingCardsView{}, fmt.Errorf("hosting cards: snapshot time: %w", err)
	}
	now = now.UTC()
	states, err := hosting.NewRuntime(tx).ListUserCards(ctx, userID, now)
	if err != nil {
		return HostingCardsView{}, fmt.Errorf("hosting cards: read snapshot: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return HostingCardsView{}, fmt.Errorf("hosting cards: commit snapshot: %w", err)
	}

	view := HostingCardsView{AsOf: now, Cards: make([]HostingCardView, 0, len(states))}
	for _, cs := range states {
		// Window coverage is not evidence of complete service-period history.
		view.Cards = append(view.Cards, HostingCardView{
			CardID:      cs.Card.CardID,
			Ordinal:     cs.Card.Ordinal,
			EffectiveAt: cs.Card.EffectiveAt,
			ExpiresAt:   cs.ExpiresAt,
			Active:      cs.Active,
			Expired:     cs.Expired,
			FiveHour:    hostingWindowView(cs, cs.FiveHour, now),
			SevenDay:    hostingWindowView(cs, cs.SevenDay, now),
		})
	}
	return view, nil
}

func hostingWindowView(card hosting.CardState, window *hosting.WindowState, now time.Time) HostingWindowView {
	view := HostingWindowView{Status: "pending"}
	if window != nil && !window.Pending {
		view.StartsAt = &window.StartsAt
		view.EndsAt = &window.EndsAt
	}
	switch {
	case card.Expired:
		view.Status = "expired"
	case now.Before(card.Card.EffectiveAt), card.Active && window == nil:
		view.Status = "not_started"
	case card.Active && window != nil && !window.Pending && window.CapacityUSD != nil:
		ratio := window.UsedUSD / *window.CapacityUSD
		if math.IsNaN(ratio) || math.IsInf(ratio, 0) {
			break
		}
		view.Status = "active"
		view.UsedUSD = &window.UsedUSD
		view.CapacityUSD = window.CapacityUSD
		view.RemainingUSD = &window.RemainingUSD
		view.Ratio = &ratio
	}
	return view
}
