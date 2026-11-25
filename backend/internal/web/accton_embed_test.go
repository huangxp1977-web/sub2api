//go:build embed && acctonlocal

package web

import (
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
)

func TestAcctonEmbeddedManagementFrontend(t *testing.T) {
	expected := os.Getenv("ACCTON_ADMIN_INDEX_SHA256")
	if expected == "" {
		t.Fatal("explicit management index hash required")
	}
	index, err := frontendFS.ReadFile("dist/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(index)); got != expected {
		t.Fatalf("embedded management index hash %s != %s", got, expected)
	}
	entries, err := frontendFS.ReadDir("dist/assets")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("embedded assets missing")
	}
	t.Logf("management index SHA256=%s; embedded assets=%d", expected, len(entries))
}
