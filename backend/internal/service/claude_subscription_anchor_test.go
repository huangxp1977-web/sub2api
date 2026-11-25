//go:build unit

package service

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/pkg/oauth"
	"testing"
)

type anchorClaudeClient struct {
	mockClaudeOAuthClient
	collect []bool
	anchor  string
}

func (c *anchorClaudeClient) FetchProfile(_ context.Context, _, _ string, collect bool) (string, string, error) {
	c.collect = append(c.collect, collect)
	return "max", c.anchor, nil
}
func TestClaudeSubscriptionAnchorRetryThenFreeze(t *testing.T) {
	c := &anchorClaudeClient{}
	c.refreshTokenFunc = func(context.Context, string, string) (*oauth.TokenResponse, error) {
		return &oauth.TokenResponse{AccessToken: "fresh"}, nil
	}
	s := NewOAuthService(nil, c)
	defer s.Stop()
	a := &Account{Credentials: map[string]any{"refresh_token": "refresh"}}
	r := NewClaudeTokenRefresher(s)
	creds, err := r.Refresh(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := creds["subscription_created_at"]; exists {
		t.Fatal("missing date must remain retryable")
	}
	a.Credentials = creds
	c.anchor = "2026-01-31T12:00:00Z"
	creds, err = r.Refresh(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if creds["subscription_created_at"] != c.anchor {
		t.Fatal("successful anchor not persisted in credential projection")
	}
	a.Credentials = creds
	c.anchor = "2026-08-01T00:00:00Z"
	creds, err = r.Refresh(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if creds["subscription_created_at"] != "2026-01-31T12:00:00Z" {
		t.Fatal("anchor moved")
	}
	if len(c.collect) != 3 || !c.collect[0] || !c.collect[1] || c.collect[2] {
		t.Fatalf("collect flags: %v", c.collect)
	}
	if creds["plan_type"] != "max" {
		t.Fatal("plan refresh must remain dynamic")
	}
}
