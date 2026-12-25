package dtc_test

// End-to-end coverage of the agent -> client -> hub -> fleet path, wiring the
// REAL packages together (not stubs): internal/tmux parses a fake tmux's output,
// internal/agent beats it to a REAL internal/hub server over HTTP, and the fleet
// is read back through internal/client. This is the seam the per-package tests
// each stub in isolation, so a break in the wire types or routes between two
// packages would otherwise only show up live.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ilmal/distrobuted-tmux-controller/internal/agent"
	"github.com/ilmal/distrobuted-tmux-controller/internal/client"
	"github.com/ilmal/distrobuted-tmux-controller/internal/config"
	"github.com/ilmal/distrobuted-tmux-controller/internal/hub"
	"github.com/ilmal/distrobuted-tmux-controller/internal/model"
)

// fakeTmux puts a stand-in tmux on PATH that answers list-sessions / capture-pane
// / -V with canned output, so internal/tmux parses real-shaped data without a
// server. list-sessions prints one row per session in the field order List()
// expects; capture-pane prints a fixed snippet.
func fakeTmux(t *testing.T, listSessions string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1" in
  list-sessions) printf '%s\n' ` + shQuote(listSessions) + ` ;;
  capture-pane)  printf 'hello\nfrom\nthe pane\n' ;;
  -V)            printf 'tmux 3.4\n' ;;
  *)             exit 0 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// newHub starts a real hub server with a named token for identity and a temp
// state file, returning the base URL and the state file path.
func newHub(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	tokDir := filepath.Join(dir, "secrets")
	if err := os.MkdirAll(tokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tokDir, "node1"), []byte("tok-node1"), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, err := hub.LoadCredentials(tokDir)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	store, err := hub.NewStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &hub.Server{Tokens: creds, Store: store}
	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)
	return ts, statePath
}

// The full path: a heartbeat describing one session goes through the agent, hits
// the real hub, and the session comes back via the client's fleet read with its
// host, color and preview intact.
func TestAgentHeartbeatRoundTripsThroughHub(t *testing.T) {
	// Field order matches tmux.List(): name, attached, created, activity,
	// color, tag, title — joined by the 0x1f separator.
	row := strings.Join([]string{"s1", "1", "1700000000", "1700000100", "green", "tag1", ""}, "\x1f")
	fakeTmux(t, row)
	ts, _ := newHub(t)

	cfg := &config.Config{HubURL: ts.URL, Token: "tok-node1", Hostname: "node1"}
	if err := agent.Run(cfg, 0, true); err != nil {
		t.Fatalf("agent.Run: %v", err)
	}

	fr, err := client.FetchFleet(cfg)
	if err != nil {
		t.Fatalf("FetchFleet: %v", err)
	}
	if len(fr.Host) != 1 || fr.Host[0].Name != "node1" {
		t.Fatalf("fleet hosts = %+v", fr.Host)
	}
	sess := fr.Host[0].Sessions
	if len(sess) != 1 {
		t.Fatalf("sessions = %+v", sess)
	}
	got := sess[0]
	if got.Name != "s1" || got.Host != "node1" || got.Color != "green" || got.Tag != "tag1" {
		t.Errorf("session = %+v", got)
	}
	if !got.Attached {
		t.Error("attached flag lost")
	}
	if got.Preview == "" {
		t.Error("preview not captured through tmux.Preview")
	}
}

// SEC-OHD-010 end to end: a token named for node1 cannot beat as another host.
func TestNamedTokenCannotForgeHost(t *testing.T) {
	ts, _ := newHub(t)
	cfg := &config.Config{HubURL: ts.URL, Token: "tok-node1", Hostname: "laptop"}
	if err := agent.Run(cfg, 0, true); err != nil {
		t.Fatalf("agent.Run must not fail on a rejected beat: %v", err)
	}
	// The forged beat was refused, so the fleet has no laptop.
	read := &config.Config{HubURL: ts.URL, Token: "tok-node1", Hostname: "node1"}
	fr, err := client.FetchFleet(read)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range fr.Host {
		if h.Name == "laptop" {
			t.Fatal("hub accepted a heartbeat forging another host")
		}
	}
}

// The client's error on a bad token is the only signal an operator gets that a
// machine's credential is wrong — it must be an error, not an empty fleet.
func TestBadTokenIsRejected(t *testing.T) {
	ts, _ := newHub(t)
	cfg := &config.Config{HubURL: ts.URL, Token: "wrong", Hostname: "node1"}
	if _, err := client.FetchFleet(cfg); err == nil {
		t.Fatal("expected an auth error for a bad token")
	}
}

// A dashboard meta write through the client changes what the fleet read returns,
// and the change is pinned so a subsequent stale agent beat cannot undo it.
func TestMetaWriteIsVisibleAndPinned(t *testing.T) {
	row := strings.Join([]string{"s1", "0", "1", "1", "", "", ""}, "\x1f")
	fakeTmux(t, row)
	ts, _ := newHub(t)
	cfg := &config.Config{HubURL: ts.URL, Token: "tok-node1", Hostname: "node1"}
	if err := agent.Run(cfg, 0, true); err != nil {
		t.Fatal(err)
	}

	green := "green"
	if err := client.PatchMeta(cfg, model.MetaPatch{Host: "node1", Name: "s1", Color: &green}); err != nil {
		t.Fatalf("PatchMeta: %v", err)
	}
	// A stale beat (still no color) must not overwrite the pinned color.
	if err := agent.Run(cfg, 0, true); err != nil {
		t.Fatal(err)
	}

	fr, err := client.FetchFleet(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c := fr.Host[0].Sessions[0].Color; c != "green" {
		t.Errorf("color = %q after pin, want green", c)
	}
}

// Health endpoint is unauthenticated by design (k8s livenessProbe).
func TestHealthzOpen(t *testing.T) {
	ts, _ := newHub(t)
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("healthz = %d", resp.StatusCode)
	}
}

// State survives a new Store over the same path — the hub's durability across a
// pod restart. We assert on the on-disk file the Store writes.
func TestStatePersistsAsValidJSON(t *testing.T) {
	row := strings.Join([]string{"keepme", "0", "1", "1", "blue", "", ""}, "\x1f")
	fakeTmux(t, row)
	ts, statePath := newHub(t)
	cfg := &config.Config{HubURL: ts.URL, Token: "tok-node1", Hostname: "node1"}
	if err := agent.Run(cfg, 0, true); err != nil {
		t.Fatal(err)
	}

	// Re-open the state the hub wrote: a fresh Store must load it back.
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("state file: %v", err)
	}
	var dump map[string]any
	if err := json.Unmarshal(data, &dump); err != nil {
		t.Fatalf("state file is not JSON: %v", err)
	}
	reloaded, err := hub.NewStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	hosts := reloaded.Fleet()
	if len(hosts) != 1 || len(hosts[0].Sessions) != 1 || hosts[0].Sessions[0].Name != "keepme" {
		t.Errorf("reloaded fleet = %+v", hosts)
	}
}
