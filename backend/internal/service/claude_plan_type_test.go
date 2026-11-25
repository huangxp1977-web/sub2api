//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/oauth"
)

type planClaudeClient struct {
	mockClaudeOAuthClient
	plan string
	err error
	proxy string
	token string
}

func (c *planClaudeClient) FetchPlanType(_ context.Context, token, proxy string) (string, error) {
	c.token, c.proxy = token, proxy
	return c.plan, c.err
}

func TestClaudePlanExchangeAndRefresh(t *testing.T) {
	for _, flow := range []string{"exchange", "refresh"} {
		for _, plan := range []string{"pro", "max", "", "free", "failed"} {
			t.Run(flow+"/"+plan, func(t *testing.T) {
				client := &planClaudeClient{plan: plan}
				if plan == "failed" { client.err = fmt.Errorf("profile unavailable") }
				client.exchangeCodeFunc = func(context.Context, string, string, string, string, bool) (*oauth.TokenResponse, error) {
					return &oauth.TokenResponse{AccessToken: "new-token"}, nil
				}
				client.refreshTokenFunc = func(context.Context, string, string) (*oauth.TokenResponse, error) {
					return &oauth.TokenResponse{AccessToken: "new-token"}, nil
				}
				svc := NewOAuthService(nil, client)
				defer svc.Stop()
				var info *TokenInfo
				var err error
				if flow == "exchange" {
					info, err = svc.exchangeCodeForToken(context.Background(), "code", "verifier", "state", "http://proxy.invalid", false)
				} else {
					info, err = svc.RefreshToken(context.Background(), "refresh", "http://proxy.invalid")
				}
				if err != nil { t.Fatal(err) }
				if client.token != "new-token" || client.proxy != "http://proxy.invalid" { t.Fatal("profile must use fresh token and original proxy") }
				want := plan
				if plan != "pro" && plan != "max" { want = "" }
				if info.PlanType != want { t.Fatalf("plan=%q, want %q", info.PlanType, want) }
				creds := MergeCredentials(map[string]any{"plan_type": "max", "unchanged": "keep"}, BuildClaudeAccountCredentials(info))
				persisted := want
				if persisted == "" { persisted = "max" }
				if creds["plan_type"] != persisted || creds["unchanged"] != "keep" { t.Fatal("merge erased existing credentials") }
				raw, err := json.Marshal(info)
				if err != nil { t.Fatal(err) }
				var payload map[string]any
				if err := json.Unmarshal(raw, &payload); err != nil { t.Fatal(err) }
				if want == "" { if _, exists := payload["plan_type"]; exists { t.Fatal("unknown plan must be omitted from authorization credentials") } }
			})
		}
	}
}
