package main

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
)

func TestHasHostingRecoveryArgs_DetectsNewFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{name: "ordinary server startup", args: []string{"--version"}, want: false},
		{name: "hosting recovery flag", args: []string{"--recover-hosting-usage"}, want: true},
		{name: "recovery flag after positional argument", args: []string{"unexpected", "--recover-hosting-usage"}, want: true},
		{name: "apply flag cannot fall through to normal startup", args: []string{"--hosting-apply"}, want: true},
		{name: "hosting-dsn flag", args: []string{"--hosting-dsn", "postgres://invalid"}, want: true},
		{name: "hosting-dsn flag after positional argument", args: []string{"unexpected", "--hosting-dsn=postgres://invalid"}, want: true},
		{name: "hosting-scopes flag", args: []string{"--hosting-scopes", "11:9:12"}, want: true},
		{name: "hosting-scopes flag after positional argument", args: []string{"unexpected", "--hosting-scopes=11:9:12"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasHostingRecoveryArgs(tc.args); got != tc.want {
				t.Fatalf("hasHostingRecoveryArgs(%v)=%t, want %t", tc.args, got, tc.want)
			}
		})
	}
}

func TestRunHostingRecovery_RejectsLegacyEnvVarsWithoutFlags(t *testing.T) {
	t.Setenv("HOSTING_RECOVERY_DSN", "postgres://invalid:dsn%zz")
	t.Setenv("HOSTING_RECOVERY_SCOPES", "11:9:12")

	baseArgs := []string{
		"--recover-hosting-usage",
		"--hosting-user-id=11",
		"--hosting-subscription-id=9",
		"--hosting-group-id=12",
		"--hosting-usage-ids=1,2,3",
	}
	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{name: "missing both flags"},
		{name: "missing hosting-scopes flag", extra: []string{"--hosting-dsn=postgres://invalid:dsn%zz"}},
		{name: "missing hosting-dsn flag", extra: []string{"--hosting-scopes=11:9:12"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append(append([]string(nil), baseArgs...), tc.extra...)
			if got := runHostingRecovery(args); got != 2 {
				t.Fatalf("runHostingRecovery(%v)=%d, want exit code 2", args, got)
			}
		})
	}
}

func TestRunHostingRecovery_ValidatesExplicitFlags(t *testing.T) {
	baseArgs := []string{
		"--recover-hosting-usage",
		"--hosting-user-id=11",
		"--hosting-subscription-id=9",
		"--hosting-group-id=12",
		"--hosting-usage-ids=1,2,3",
	}
	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{
			name:  "whitespace dsn",
			extra: []string{"--hosting-dsn=   ", "--hosting-scopes=11:9:12"},
		},
		{
			name:  "unauthorized scope tuple",
			extra: []string{"--hosting-dsn=postgres://invalid:dsn%zz", "--hosting-scopes=11:9:13"},
		},
		{
			name:  "repeated dsn flag",
			extra: []string{"--hosting-dsn=postgres://invalid:dsn%zz", "--hosting-dsn=postgres://other", "--hosting-scopes=11:9:12"},
		},
		{
			name:  "repeated scopes flag",
			extra: []string{"--hosting-dsn=postgres://invalid:dsn%zz", "--hosting-scopes=11:9:12", "--hosting-scopes=11:9:12"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append(append([]string(nil), baseArgs...), tc.extra...)
			if got := runHostingRecovery(args); got != 2 {
				t.Fatalf("runHostingRecovery(%v)=%d, want exit code 2", args, got)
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
	subID := int64(9)
	want := hosting.RequestWindowScope{UserID: 11, SubscriptionID: &subID, GroupID: 12}
	if !hostingRecoveryScopeAllowed("11:9:12,22:8:3", want) {
		t.Fatal("exact authorized scope should be accepted")
	}
	for _, raw := range []string{"", "11:9", "11:9:12,11:9:12", "011:9:12", "11:9:13"} {
		if hostingRecoveryScopeAllowed(raw, want) {
			t.Errorf("scope %q unexpectedly authorized", raw)
		}
	}
}
