package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ilmal/distrobuted-tmux-controller/internal/config"
	"github.com/ilmal/distrobuted-tmux-controller/internal/model"
)

// noTmux hides any real tmux from PATH so the agent reports "no server" and the
// test can never touch the host's live sessions. It returns nothing to restore:
// t.Setenv handles that at test end.
func noTmux(t *testing.T) {
	t.Helper()
	dir := t.TempDir() // empty: no tmux binary here
	t.Setenv("PATH", dir)
}

func cfgFor(url string) *config.Config {
	return &config.Config{HubURL: strings.TrimRight(url, "/"), Token: "t", Hostname: "node1"}
}

func captureBeat(t *testing.T, cfg *config.Config) model.Heartbeat {
	t.Helper()
	var got model.Heartbeat
	var sawPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode heartbeat: %v", err)
		}
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	cfg.HubURL = srv.URL
	if err := Run(cfg, time.Second, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if sawPath != "/api/v1/heartbeat" {
		t.Errorf("hit %q, want /api/v1/heartbeat", sawPath)
	}
	return got
}

// The heartbeat is the hub's only truth about a host. Its identity fields must
// come from config/runtime, not be blanked.
func TestBeatReportsConfiguredHostIdentity(t *testing.T) {
	noTmux(t)
	hb := captureBeat(t, cfgFor(""))
	if hb.Host != "node1" {
		t.Errorf("Host = %q, want node1", hb.Host)
	}
	if hb.OS == "" || hb.Arch == "" {
		t.Errorf("OS/Arch not filled: os=%q arch=%q", hb.OS, hb.Arch)
	}
}

// A client machine declares hidden in the heartbeat so every dashboard — the
// hub page included — can leave it out without repeating the setting.
func TestBeatCarriesSelfHidden(t *testing.T) {
	noTmux(t)
	cfg := cfgFor("")
	cfg.Hosts = map[string]config.HostCfg{"node1": {Hidden: true}}
	if !captureBeat(t, cfg).Hidden {
		t.Error("hidden client machine did not declare Hidden in its heartbeat")
	}

	cfg.Hosts = map[string]config.HostCfg{"node1": {Hidden: false}}
	if captureBeat(t, cfg).Hidden {
		t.Error("non-hidden host declared Hidden")
	}
}

// With no tmux server the beat still goes out — a host that runs no server must
// keep heartbeating so the fleet knows it is alive, just empty.
func TestBeatWithNoServerStillSends(t *testing.T) {
	noTmux(t)
	hb := captureBeat(t, cfgFor(""))
	if len(hb.Sessions) != 0 {
		t.Errorf("expected no sessions without a tmux server, got %d", len(hb.Sessions))
	}
}

// A failing hub must not make --once exit non-zero: the daemon logs and keeps
// beating, and cron runs it every minute. Run returns nil regardless.
func TestRunOnceSwallowsHubError(t *testing.T) {
	noTmux(t)
	cfg := cfgFor("")
	cfg.HubURL = "http://127.0.0.1:1" // nothing listens here
	if err := Run(cfg, time.Second, true); err != nil {
		t.Fatalf("Run(--once) returned %v; it must not fail on a hub error", err)
	}
}
