package client

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ilmal/distrobuted-tmux-controller/internal/config"
	"github.com/ilmal/distrobuted-tmux-controller/internal/model"
)

// cfgFor builds a Config pointed at a test server, with a token so the request
// carries the Authorization header the live hub requires.
func cfgFor(url, token string) *config.Config {
	return &config.Config{HubURL: strings.TrimRight(url, "/"), Token: token}
}

// The bearer the agent/dashboard sends is the whole auth gate (SEC-OHD-001);
// losing it turns every call into a 401 in production.
func TestRequestSendsBearerToken(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"now":"2026-01-01T00:00:00Z","hosts":[]}`)
	}))
	defer srv.Close()

	if _, err := FetchFleet(cfgFor(srv.URL, "sekret")); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer sekret" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer sekret")
	}
}

func TestRequestOmitsAuthWhenNoToken(t *testing.T) {
	var present bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, present = r.Header["Authorization"]
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	if _, err := FetchFleet(cfgFor(srv.URL, "")); err != nil {
		t.Fatal(err)
	}
	if present {
		t.Error("sent an Authorization header with no token configured")
	}
}

func TestFetchFleetDecodesHosts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"hosts":[{"name":"node1","sessions":[{"name":"s1","host":"node1"}]}]}`)
	}))
	defer srv.Close()

	fr, err := FetchFleet(cfgFor(srv.URL, "t"))
	if err != nil {
		t.Fatal(err)
	}
	if len(fr.Host) != 1 || fr.Host[0].Name != "node1" || len(fr.Host[0].Sessions) != 1 {
		t.Fatalf("unexpected fleet: %+v", fr)
	}
}

// A non-2xx must surface as an error, not a silent empty result — the agent
// logs it, and a 401 there is the only signal the token is wrong.
func TestNon2xxIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	if _, err := FetchFleet(cfgFor(srv.URL, "t")); err == nil {
		t.Fatal("expected an error on 401")
	}
}

func TestNoHubURLIsAnError(t *testing.T) {
	_, err := FetchFleet(&config.Config{})
	if err == nil || !strings.Contains(err.Error(), "hub_url") {
		t.Fatalf("want a hub_url error, got %v", err)
	}
}

// Each helper must hit its exact route and method — a path typo is otherwise
// only caught live.
func TestMethodAndPathPerHelper(t *testing.T) {
	type call struct{ method, path string }
	var got call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = call{r.Method, r.URL.EscapedPath()}
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	cfg := cfgFor(srv.URL, "t")
	col := "green"

	cases := []struct {
		name string
		run  func() error
		want call
	}{
		{"heartbeat", func() error { return PostHeartbeat(cfg, model.Heartbeat{Host: "node1"}) },
			call{"POST", "/api/v1/heartbeat"}},
		{"meta", func() error { return PatchMeta(cfg, model.MetaPatch{Host: "node1", Name: "s", Color: &col}) },
			call{"PATCH", "/api/v1/meta"}},
		{"putPalette", func() error { return PutPalette(cfg, []model.PaletteEntry{{Name: "green", Label: "G"}}) },
			call{"PUT", "/api/v1/palette"}},
		{"putOrder", func() error { return PutOrder(cfg, model.GroupOrder{Group: "green"}) },
			call{"PUT", "/api/v1/order"}},
	}
	for _, c := range cases {
		if err := c.run(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: %s %s, want %s %s", c.name, got.method, got.path, c.want.method, c.want.path)
		}
	}
}

func TestHeartbeatBodyIsJSON(t *testing.T) {
	var body model.Heartbeat
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
		}
		json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	hb := model.Heartbeat{Host: "node1", Sessions: []model.Session{{Name: "a"}}}
	if err := PostHeartbeat(cfgFor(srv.URL, "t"), hb); err != nil {
		t.Fatal(err)
	}
	if body.Host != "node1" || len(body.Sessions) != 1 || body.Sessions[0].Name != "a" {
		t.Errorf("decoded body = %+v", body)
	}
}
