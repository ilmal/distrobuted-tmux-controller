// Package hub is the central registry: agents push heartbeats, dashboards
// pull fleet state. Auth is a set of bearer tokens, one per machine; the
// network edge is the Tailscale interface, so the tokens mainly keep casual
// LAN eyes out and let the hub tell machines apart.
package hub

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ilmal/distrobuted-tmux-controller/internal/colors"
	"github.com/ilmal/distrobuted-tmux-controller/internal/model"
)

//go:embed page.html
var pageFS embed.FS

// IdentityAny marks a transition credential: the pre-0.5.0 fleet-wide token.
// It authenticates every route and its heartbeats are attributed to whatever
// host the caller claims — the old behavior. It exists only so machines not
// yet re-tokened (the offline laptop) keep beating; revoke it once the last
// one has its own named token.
const IdentityAny = "*"

// Credential is one accepted bearer token. A named credential speaks for
// exactly that machine: heartbeats presenting it must claim the same Host.
type Credential struct {
	Token    string
	Identity string // machine name, or IdentityAny for the legacy shared token
}

type Server struct {
	Tokens []Credential
	Store  *Store
}

// LoadCredentials reads a directory of token files as the hub's credential
// set. The file NAME is the credential's identity: `node1` holds the token that
// speaks for node1. `token` is the legacy fleet-wide token (IdentityAny) — kept
// under its historical file name so existing secret/token layouts keep
// working. Dot-prefixed and non-regular entries are skipped (secret volumes
// mount through a `..data` symlink dir); empty files are skipped so a
// half-written key never blanks the gate.
func LoadCredentials(dir string) ([]Credential, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Credential
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		// os.Stat, not DirEntry.Info: kubelet projects secret keys as
		// symlinks (name -> ..data/name), and Info lstat's the link itself.
		info, err := os.Stat(filepath.Join(dir, e.Name()))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		tok := strings.TrimSpace(string(b))
		if tok == "" {
			continue
		}
		id := e.Name()
		if id == "token" {
			id = IdentityAny
		}
		out = append(out, Credential{Token: tok, Identity: id})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no token files in %s", dir)
	}
	return out, nil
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
	mux.Handle("POST /api/v1/heartbeat", s.authBeat(s.heartbeat))
	mux.Handle("GET /api/v1/sessions", s.auth(http.HandlerFunc(s.sessions)))
	mux.Handle("PATCH /api/v1/meta", s.auth(http.HandlerFunc(s.meta)))
	mux.Handle("GET /api/v1/palette", s.auth(http.HandlerFunc(s.getPalette)))
	mux.Handle("PUT /api/v1/palette", s.auth(http.HandlerFunc(s.putPalette)))
	mux.Handle("PUT /api/v1/order", s.auth(http.HandlerFunc(s.putOrder)))
	mux.Handle("GET /api/v1/clusters", s.auth(http.HandlerFunc(s.getClusters)))
	mux.Handle("PUT /api/v1/clusters", s.auth(http.HandlerFunc(s.putCluster)))
	mux.Handle("DELETE /api/v1/clusters/{name}", s.auth(http.HandlerFunc(s.deleteCluster)))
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
			// The Basic challenge lets a browser open the status page with a
			// fleet token as the password; API clients just send Bearer.
			w.Header().Set("WWW-Authenticate", `Basic realm="dtc hub"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authBeat is auth for heartbeats: the handler needs to know WHICH token was
// presented, because SEC-OHD-010 pins a named token to its machine.
func (s *Server) authBeat(next func(http.ResponseWriter, *http.Request, Credential)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cred, ok := s.credential(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="dtc hub"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r, cred)
	})
}

// authorized accepts any valid fleet token as `Authorization: Bearer` — what
// the dtc CLI and the agents send — or as a Basic-auth password (any
// username), which keeps the status page usable from a browser without
// dropping the token gate.
func (s *Server) authorized(r *http.Request) bool {
	_, ok := s.credential(r)
	return ok
}

// credential resolves the presented token to its Credential. Every candidate
// is compared in constant time and a match never short-circuits the loop, so
// response timing does not reveal which entry matched (or how nearly).
func (s *Server) credential(r *http.Request) (Credential, bool) {
	if _, tok, ok := splitBearer(r.Header.Get("Authorization")); ok {
		return s.lookup(tok)
	}
	if _, pass, ok := r.BasicAuth(); ok {
		return s.lookup(pass)
	}
	return Credential{}, false
}

func (s *Server) lookup(presented string) (Credential, bool) {
	var found Credential
	ok := false
	for _, c := range s.Tokens {
		if subtle.ConstantTimeCompare([]byte(presented), []byte(c.Token)) == 1 {
			ok = true
			found = c
		}
	}
	return found, ok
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

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request, cred Credential) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var hb model.Heartbeat
	if err := json.NewDecoder(r.Body).Decode(&hb); err != nil || hb.Host == "" {
		http.Error(w, "bad heartbeat", http.StatusBadRequest)
		return
	}
	// SEC-OHD-010: a named token speaks for exactly one machine, so the beat's
	// Host must be that machine — anything else is a forged origin, not a
	// misconfiguration. The legacy wildcard keeps the pre-0.5.0 behavior
	// (accept the claimed host) until every enrolled machine is re-tokened.
	if cred.Identity != IdentityAny && hb.Host != cred.Identity {
		log.Printf("SEC-OHD-010: rejected heartbeat claiming host %q with a token for %q (from %s)",
			hb.Host, cred.Identity, r.RemoteAddr)
		http.Error(w, "host does not match token identity", http.StatusForbidden)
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
		Now:      time.Now(),
		Host:     s.Store.Fleet(),
		Order:    s.Store.Orders(),
		Colors:   s.Store.Palette(),
		Clusters: s.Store.Clusters(),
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

func (s *Server) getClusters(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, model.ClusterList{Clusters: s.Store.Clusters()})
}

// putCluster differs from putOrder in surface area, not shape: SetCluster can
// fail (bad name, too many clusters), so the error has to reach the caller as a
// 400 rather than being silently dropped the way SetGroupOrder's cannot.
func (s *Server) putCluster(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var c model.Cluster
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil || c.Name == "" {
		http.Error(w, "bad cluster", http.StatusBadRequest)
		return
	}
	saved, err := s.Store.SetCluster(c.Name, c.Members)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) deleteCluster(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		http.Error(w, "bad cluster", http.StatusBadRequest)
		return
	}
	if err := s.Store.DeleteCluster(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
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

type pageClusterMember struct {
	Dot      string
	Name     string
	Host     string
	Attached bool
	// Missing means the member's host/session is not in the current fleet — an
	// offline machine, or one whose sessions this view is hiding.
	Missing bool
}

type pageCluster struct {
	Name    string
	Members []pageClusterMember
	Hosts   int // distinct hosts, for the sub-line
}

type pageData struct {
	Hosts      []pageHost
	Clusters   []pageCluster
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
	found := map[string]pageClusterMember{}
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
			found[key(h.Name, sess.Name)] = pageClusterMember{
				Dot: ps.Dot, Name: sess.Name, Host: h.Name, Attached: sess.Attached,
			}
		}
		data.Hosts = append(data.Hosts, ph)
	}
	for _, c := range s.Store.Clusters() {
		pc := pageCluster{Name: c.Name}
		hosts := map[string]bool{}
		for _, m := range c.Members {
			if pm, ok := found[key(m.Host, m.Name)]; ok {
				pc.Members = append(pc.Members, pm)
				hosts[m.Host] = true
			} else {
				// Absent because the host is offline *or* hidden — say "not in
				// this view", not "dead", or a hidden client machine would look
				// like a broken session.
				pc.Members = append(pc.Members, pageClusterMember{Name: m.Name, Host: m.Host, Missing: true})
			}
		}
		pc.Hosts = len(hosts)
		data.Clusters = append(data.Clusters, pc)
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
