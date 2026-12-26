package service

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
)

// UserHostingPortalReader reads customer-whitelist hosting cards without DB writes.
// *hosting.Runtime implements this interface.
type UserHostingPortalReader interface {
	ReadUserPortalCards(ctx context.Context, userID int64, now time.Time) ([]hosting.PortalCard, error)
}

// UserHostingService serves JWT-authenticated read-only hosting card views for customers.
type UserHostingService struct {
	reader UserHostingPortalReader
}

// NewUserHostingService creates a UserHostingService backed by reader.
func NewUserHostingService(reader UserHostingPortalReader) *UserHostingService {
	return &UserHostingService{reader: reader}
}

// ProvideUserHostingService constructs UserHostingService from the optional *hosting.Runtime.
func ProvideUserHostingService(rt *hosting.Runtime) *UserHostingService {
	if rt == nil {
		return NewUserHostingService(nil)
	}
	return NewUserHostingService(rt)
}

// ListMyCards returns the authenticated user's hosting cards strictly scoped to userID.
func (s *UserHostingService) ListMyCards(ctx context.Context, userID int64) ([]hosting.PortalCard, error) {
	if s == nil || s.reader == nil {
		return nil, ErrHostingUnavailable
	}
	cards, err := s.reader.ReadUserPortalCards(ctx, userID, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if cards == nil {
		cards = []hosting.PortalCard{}
	}
	return cards, nil
}
