package main

import (
	"fmt"
	"strings"
	"testing"
)

const lower = "2026-11-01T00:00:00Z"
const upper = "2026-12-04T00:00:00Z"

func TestParseArgsAndManifest(t *testing.T) {
	base := []string{"--from=" + lower, "--before=" + upper}
	opts, err := parseArgs(base)
	if err != nil || opts.Mode != modePreview {
		t.Fatalf("default: %+v %v", opts, err)
	}
	for _, args := range [][]string{nil, {"--from=bad", "--before=" + upper}, {"--from=" + upper, "--before=" + lower}, append(base, "--mode=bogus"), append(base, "--mode=apply")} {
		if _, err := parseArgs(args); err == nil {
			t.Fatalf("accepted invalid args: %v", args)
		}
	}
	row := func(id int, code, typ string) string {
		return fmt.Sprintf(`{"id":%d,"code":%q,"old_type":%q}`, id, code, typ)
	}
	good := row(1, "SUBSCRIPTION_NOT_FOUND", "api_error")
	manifest := func(from string, rows []string) string {
		return fmt.Sprintf(`{"from":%q,"before":%q,"rows":[%s]}`, from, upper, strings.Join(rows, ","))
	}
	m, err := decodeManifest(strings.NewReader(manifest(lower, []string{good})), opts.From, opts.Before)
	if err != nil || len(m.Rows) != 1 || m.Rows[0].ID != 1 {
		t.Fatalf("valid manifest: %+v %v", m, err)
	}
	var overflow []string
	for i := 1; i <= 501; i++ {
		overflow = append(overflow, row(i, "SUBSCRIPTION_INVALID", "api_error"))
	}
	for _, test := range []string{
		manifest(upper, []string{good}), manifest(lower, []string{good, good}),
		manifest(lower, []string{row(2, "SUBSCRIPTION_INVALID", "api_error"), good}),
		manifest(lower, []string{row(0, "SUBSCRIPTION_NOT_FOUND", "api_error")}),
		manifest(lower, []string{row(1, "OTHER", "api_error")}),
		manifest(lower, []string{row(1, "SUBSCRIPTION_INVALID", "billing_error")}),
		manifest(lower, overflow), manifest(lower, []string{good}) + "{}",
	} {
		if _, err := decodeManifest(strings.NewReader(test), opts.From, opts.Before); err == nil {
			t.Fatal("accepted invalid manifest")
		}
	}
}
