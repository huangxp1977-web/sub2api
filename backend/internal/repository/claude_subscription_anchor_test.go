//go:build unit

package repository

import "testing"

func TestClaudeSubscriptionCreatedAtOnlyOrganization(t *testing.T) {
	cases := []struct{ body, want string }{
		{`{"organization":{"subscription_created_at":"2026-01-31T12:00:00+08:00"}}`, "2026-01-31T04:00:00Z"},
		{`{"account":{"created_at":"2026-01-01T00:00:00Z"}}`, ""},
		{`{"organization":{"created_at":"2026-01-01T00:00:00Z"}}`, ""},
		{`{"organization":{"subscription_created_at":"invalid"}}`, ""},
		{`{"organization":{"subscription_created_at":null}}`, ""},
	}
	for _, c := range cases {
		if got := parseClaudeSubscriptionCreatedAt([]byte(c.body)); got != c.want {
			t.Fatalf("got %q want %q", got, c.want)
		}
	}
}
