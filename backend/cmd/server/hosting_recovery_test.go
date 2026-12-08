package main

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
)

func TestHostingRecoveryArgumentDetectionIsDedicated(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{name: "ordinary server startup", args: []string{"--version"}, want: false},
		{name: "hosting recovery flag", args: []string{"--recover-hosting-usage"}, want: true},
		{name: "recovery flag after positional argument", args: []string{"unexpected", "--recover-hosting-usage"}, want: true},
		{name: "apply flag cannot fall through to normal startup", args: []string{"--hosting-apply"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasHostingRecoveryArgs(tc.args); got != tc.want {
				t.Fatalf("hasHostingRecoveryArgs(%v)=%t, want %t", tc.args, got, tc.want)
			}
		})
	}
}

func TestHostingRecoveryInputRequiresExactUniquePositiveIDs(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  bool
	}{
		{input: "1,2,3", want: true},
		{input: "1,1", want: false},
		{input: "01", want: false},
		{input: "+1", want: false},
		{input: "0", want: false},
		{input: "9223372036854775808", want: false},
	} {
		_, got := parseHostingRecoveryIDs(tc.input)
		if got != tc.want {
			t.Errorf("parseHostingRecoveryIDs(%q) valid=%t, want %t", tc.input, got, tc.want)
		}
	}
}

func TestHostingRecoveryRequiresExactAuthorizedScopeTuple(t *testing.T) {
	want := hosting.RequestWindowScope{UserID: 11, SubscriptionID: 9, GroupID: 12}
	if !hostingRecoveryScopeAllowed("11:9:12,22:8:3", want) {
		t.Fatal("exact authorized scope should be accepted")
	}
	for _, raw := range []string{"", "11:9", "11:9:12,11:9:12", "011:9:12", "11:9:13"} {
		if hostingRecoveryScopeAllowed(raw, want) {
			t.Errorf("scope %q unexpectedly authorized", raw)
		}
	}
}
