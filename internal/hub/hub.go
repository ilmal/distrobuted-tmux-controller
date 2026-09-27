// Package hub is the central registry: agents push heartbeats, dashboards
// pull fleet state. Auth is a single bearer token; the network edge is the
// Tailscale interface, so the token mainly keeps casual LAN eyes out.
package hub

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"html/template"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/ilmal/distrobuted-tmux-controller/internal/colors"
	"github.com/ilmal/distrobuted-tmux-controller/internal/model"
)

//go:embed page.html
var pageFS embed.FS

type Server struct {
	Token string
	Store *Store
}

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok\n"))
	})
	// SEC-OHD-001/002 (2026-09-26): the fleet page renders every session name
	// and a tail of its live pane, and heartbeats let any caller forge or hide
	// hosts. Both were outside s.auth; the agents already send the bearer.
	mux.Handle("GET /{$}", s.auth(http.HandlerFunc(s.page)))
	mux.Handle("POST /api/v1/heartbeat", s.auth(http.HandlerFunc(s.heartbeat)))
	mux.Handle("GET /api/v1/sessions", s.auth(http.HandlerFunc(s.sessions)))
	mux.Handle("PATCH /api/v1/meta", s.auth(http.HandlerFunc(s.meta)))
	mux.Handle("GET /api/v1/palette", s.auth(http.HandlerFunc(s.getPalette)))
	mux.Handle("PUT /api/v1/palette", s.auth(http.HandlerFunc(s.putPalette)))
	mux.Handle("PUT /api/v1/order", s.auth(http.HandlerFunc(s.putOrder)))
	return mux
}

func (s *Server) ListenAndServe(addr string) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Router(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log.Printf("hub listening on %s", addr)
	return srv.Serve(ln)
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			// The Basic challenge lets a browser open the status page with the
			// fleet token as the password; API clients just send Bearer.
			w.Header().Set("WWW-Authenticate", `Basic realm="dtc hub"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authorized accepts the fleet token as `Authorization: Bearer` — what the dtc
// CLI and the agents send — or as a Basic-auth password (any username), which
// keeps the status page usable from a browser without dropping the token gate.
func (s *Server) authorized(r *http.Request) bool {
	if _, tok, ok := splitBearer(r.Header.Get("Authorization")); ok {
		return subtle.ConstantTimeCompare([]byte(tok), []byte(s.Token)) == 1
	}
	if _, pass, ok := r.BasicAuth(); ok {
		return subtle.ConstantTimeCompare([]byte(pass), []byte(s.Token)) == 1
	}
	return false
}

func splitBearer(v string) (bool, string, bool) {
	const p = "Bearer "
	if len(v) > len(p) && v[:len(p)] == p {
		return true, v[len(p):], true
	}
	return false, "", false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var hb model.Heartbeat
	if err := json.NewDecoder(r.Body).Decode(&hb); err != nil || hb.Host == "" {
		http.Error(w, "bad heartbeat", http.StatusBadRequest)
		return
	}
	// SEC-OHD-003: bound the payload's shape as well as its byte size, so one
	// request cannot park unbounded entries in the store.
	if len(hb.Host) > maxHostNameLen {
		http.Error(w, "host name too long", http.StatusBadRequest)
		return
	}
	if len(hb.Sessions) > maxSessionsPerHost {
		http.Error(w, "too many sessions", http.StatusBadRequest)
		return
	}
	s.Store.Heartbeat(hb)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "now": time.Now()})
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, model.FleetResponse{
		Now:    time.Now(),
		Host:   s.Store.Fleet(),
		Order:  s.Store.Orders(),
		Colors: s.Store.Palette(),
	})
}

func (s *Server) getPalette(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, model.Palette{Colors: s.Store.Palette()})
}

func (s *Server) putPalette(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var p model.Palette
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		http.Error(w, "bad palette", http.StatusBadRequest)
		return
	}
	saved, err := s.Store.SetPalette(p.Colors)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, model.Palette{Colors: saved})
}

func (s *Server) putOrder(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	var o model.GroupOrder
	if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
		http.Error(w, "bad order", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, model.GroupOrder{Group: o.Group, Items: s.Store.SetGroupOrder(o.Group, o.Items)})
}

func (s *Server) meta(w http.ResponseWriter, r *http.Request) {
	var p model.MetaPatch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil || p.Host == "" || p.Name == "" {
		http.Error(w, "bad patch", http.StatusBadRequest)
		return
	}
	if err := s.Store.Meta(p); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- status page ----

type pageSession struct {
	model.Session
	Dot  string
	Act  string
	Prev string
}

type pageHost struct {
	model.Host
	Seen     string
	Stale    bool
	Sessions []pageSession
}

type pageData struct {
	Hosts      []pageHost
	Total      int
	Attached   int
	Now        string
	Hidden     int  // sessions on client machines left out of this view
	HiddenHost int  // the machines themselves
	ShowAll    bool // ?all=1 revealed them
}

func rel(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	default:
		return strconv.Itoa(int(d.Hours()/24)) + "d"
	}
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	tpl, err := template.ParseFS(pageFS, "page.html")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	showAll := r.URL.Query().Get("all") != ""
	now := time.Now()
	data := pageData{Now: now.Format("15:04:05"), ShowAll: showAll}
	for _, h := range s.Store.Fleet() {
		// A machine that declares itself a client (heartbeat Hidden) stays out
		// of the fleet view unless explicitly revealed with ?all=1. Its sessions
		// are counted either way so the note stays visible after a reveal, which
		// is the only way back to the hidden view.
		if h.Hidden {
			data.Hidden += len(h.Sessions)
			data.HiddenHost++
			if !showAll {
				continue
			}
		}
		ph := pageHost{Host: h, Seen: rel(now.Sub(h.LastSeen)), Stale: h.Stale()}
		for _, sess := range h.Sessions {
			ps := pageSession{Session: sess,
				Dot:  colors.For(sess.Name, sess.Color).Hex,
				Act:  rel(now.Sub(time.Unix(sess.Activity, 0))),
				Prev: firstLine(sess.Preview),
			}
			ph.Sessions = append(ph.Sessions, ps)
			data.Total++
			if sess.Attached {
				data.Attached++
			}
		}
		data.Hosts = append(data.Hosts, ph)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = tpl.Execute(w, data)
}

func firstLine(s string) string {
	for i, r := range s {
		if r == '\n' {
			return s[:i]
		}
	}
	return s
}
