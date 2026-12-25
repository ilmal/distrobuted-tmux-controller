package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The attach loop must never load the config: a broken config cannot block
// reconnection. Point DTC_CONFIG at unparseable TOML and call the loop with
// bad args — it must fail on usage, not on config.
func TestAttachLoopDoesNotLoadConfig(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "broken.toml")
	if err := os.WriteFile(bad, []byte("this is = = not toml [[["), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DTC_CONFIG", bad)

	// Wrong arg count returns before any ssh runs.
	err := cmdAttachLoop([]string{"only-one"})
	if err == nil || !strings.Contains(err.Error(), "usage: dtc __attach-loop") {
		t.Fatalf("err = %v, want usage error", err)
	}
}
