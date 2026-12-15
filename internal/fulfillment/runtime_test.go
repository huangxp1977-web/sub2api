package fulfillment

import (
	"database/sql/driver"
	"strings"
	"testing"
)

func TestRequiredRuntimeUpdateCardinality(t *testing.T) {
	for _, n := range []int64{0, 2} {
		if err := requireRuntimeUpdate(driver.RowsAffected(n), nil); err != ErrConflict {
			t.Fatal(n, err)
		}
	}
	if err := requireRuntimeUpdate(driver.RowsAffected(1), nil); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeDisabledNeedsNoSchemaOrProvenance(t *testing.T) {
	t.Setenv("FULFILLMENT_DB328_ENABLED", "")
	t.Setenv("FULFILLMENT_BINARY_SHA256", "bad")
	run, err := RuntimeFor(Identity{1, 2, 3})
	if err != nil || run != nil {
		t.Fatal(run, err)
	}
}

func TestRuntimeScopeAndFullPublisherDigests(t *testing.T) {
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_BINARY_SHA256", strings.Repeat("a", 64))
	t.Setenv("FULFILLMENT_CONTRACT_SHA256", strings.Repeat("b", 64))
	t.Setenv("FULFILLMENT_DB328_SCOPES", "1:2:3,1:5:4")
	run, err := RuntimeFor(Identity{1, 2, 3})
	if err != nil || run == nil || run.RunID != "runtime:db328-r1:"+strings.Repeat("a", 64) {
		t.Fatal(run, err)
	}
	for _, id := range []Identity{{2, 2, 3}, {1, 2, 4}, {1, 6, 3}} {
		run, err = RuntimeFor(id)
		if err != nil || run != nil {
			t.Fatal(id, run, err)
		}
	}
	t.Setenv("FULFILLMENT_BINARY_SHA256", "abc123")
	if run, err = RuntimeFor(Identity{9, 8, 7}); err != nil || run != nil {
		t.Fatal("unlisted scope depends on managed digest", run, err)
	}
	scopes, e := ScopesForUser(1)
	if e != nil || len(scopes) != 2 {
		t.Fatal(scopes, e)
	}
	if _, err = RuntimeFor(Identity{1, 2, 3}); err == nil {
		t.Fatal("short SHA accepted")
	}
	t.Setenv("FULFILLMENT_BINARY_SHA256", strings.Repeat("a", 64))
	t.Setenv("FULFILLMENT_DB328_SCOPES", "*")
	if _, err = RuntimeFor(Identity{1, 2, 3}); err == nil {
		t.Fatal("wildcard accepted")
	}
}
