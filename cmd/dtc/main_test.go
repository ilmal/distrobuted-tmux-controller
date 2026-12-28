package main

import (
	"io"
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

// The Ghostty tab opens with `dtc attach NAME --host H` so it lands on the
// right host without a hub lookup. --host and its value must not be mistaken
// for session names.
func TestParseAttachArgs(t *testing.T) {
	cases := []struct {
		args      []string
		name      string
		host      string
		printOnly bool
		wantErr   bool
	}{
		{args: []string{"alpha"}, name: "alpha"},
		{args: []string{"alpha", "--host", "main"}, name: "alpha", host: "main"},
		{args: []string{"--host", "main", "alpha"}, name: "alpha", host: "main"},
		{args: []string{"alpha", "--print"}, name: "alpha", printOnly: true},
		{args: []string{"alpha", "--print", "--host", "main"}, name: "alpha", host: "main", printOnly: true},
		{args: []string{}, wantErr: true},
		{args: []string{"a", "b"}, wantErr: true},
		{args: []string{"--print"}, wantErr: true},
		// A trailing --host has no value: erroring beats silently hub-looking-up
		// a session that may live on a different host than intended.
		{args: []string{"a", "--host"}, wantErr: true},
	}
	for _, c := range cases {
		name, host, printOnly, err := parseAttachArgs(c.args)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseAttachArgs(%q) should fail", c.args)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseAttachArgs(%q): %v", c.args, err)
			continue
		}
		if name != c.name || host != c.host || printOnly != c.printOnly {
			t.Errorf("parseAttachArgs(%q) = name=%q host=%q print=%v, want %q %q %v",
				c.args, name, host, printOnly, c.name, c.host, c.printOnly)
		}
	}
}

// `dtc attach NAME --host H --print` prints the attach command without a hub:
// the exact command a Ghostty tab runs.
func TestAttachPrintWithHostNeedsNoHub(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.toml")
	os.WriteFile(cfg, []byte("hub_url = \"http://127.0.0.1:1\"\n[hosts.main]\nssh = \"main\"\n"), 0o600)
	t.Setenv("DTC_CONFIG", cfg)

	out := captureStdout(t, func() {
		if err := cmdAttach([]string{"alpha", "--host", "main", "--print"}); err != nil {
			t.Errorf("cmdAttach: %v", err)
		}
	})
	if !strings.Contains(out, "alpha") || !strings.Contains(out, "main") {
		t.Errorf("printed command missing session/host: %q", out)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}
