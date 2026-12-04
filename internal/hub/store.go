package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ilmal/distrobuted-tmux-controller/internal/colors"
	"github.com/ilmal/distrobuted-tmux-controller/internal/model"
)

var ErrNotFound = errors.New("session not found")

// maxOrderItems bounds one group's manual ordering. Sessions are pruned as they
// disappear, but a hostile or buggy client should not be able to grow the file
// without limit.
const maxOrderItems = 2000

// Bounds on dashboard-authored cluster state. Unlike heartbeat state this is
// written only by an authenticated operator action, but any token holder can
// reach it, so it gets the same cap discipline.
const (
	// maxClusters caps distinct cluster names.
	maxClusters = 64
	// maxClusterMembers caps one cluster's membership.
	maxClusterMembers = 256
	// maxClusterNameLen caps a cluster name, measured in runes after
	// normalization.
	maxClusterNameLen = 48
)

// Bounds on heartbeat-grown state (SEC-OHD-003): state.json is rewritten on
// every heartbeat, so the store must not grow with it. The fleet is a handful
// of machines, so these caps sit far above any real size — they exist so even
// a token holder running a hostile or buggy agent cannot exhaust node1's disk.
const (
	// maxHosts caps distinct hosts; creating one beyond it evicts the
	// least-recently-seen host.
	maxHosts = 32
	// maxSessionsPerHost caps the sessions one heartbeat may report.
	maxSessionsPerHost = 512
	// maxHostNameLen caps the Host field of a heartbeat.
	maxHostNameLen = 128
	// hostTTL is how long a host stays in the store after its last heartbeat.
	hostTTL = 7 * 24 * time.Hour
)

// Store is the fleet state: one JSON file, atomic rename writes. Fleet scale
// (a handful of hosts, tens of sessions) makes a real database unnecessary.
type Store struct {
	mu    sync.Mutex
	path  string
	Hosts map[string]*model.Host `json:"hosts"`
	Pins  map[string]time.Time   `json:"pins"`

	// Palette is the fleet's colors in display order; empty means the built-in
	// one. Kept fleet-wide because every dashboard should group colors the same
	// way — a per-machine order would make the same fleet look different
	// depending on where you read it.
	Colors []model.PaletteEntry `json:"palette,omitempty"`
	// Order holds each color group's manual session ordering, keyed by color key
	// ("" = the uncolored group). It cannot live in a tmux option because a
	// group spans hosts: one is on node1, the next on the laptop.
	Order map[string][]model.OrderedItem `json:"order,omitempty"`
	// ClusterSet is the fleet's named tab groups, keyed by cluster name. Like the
	// palette and the group orders it spans hosts, so it is hub state rather
	// than a tmux option on any one machine. (Named ClusterSet because Clusters
	// is the accessor.)
	ClusterSet map[string][]model.OrderedItem `json:"clusters,omitempty"`
}

func NewStore(path string) (*Store, error) {
	s := &Store{
		path:       path,
		Hosts:      map[string]*model.Host{},
		Pins:       map[string]time.Time{},
		Order:      map[string][]model.OrderedItem{},
		ClusterSet: map[string][]model.OrderedItem{},
	}
	b, err := os.ReadFile(path)
	if err == nil {
		if jerr := json.Unmarshal(b, s); jerr == nil {
			if s.Hosts == nil {
				s.Hosts = map[string]*model.Host{}
			}
			if s.Pins == nil {
				s.Pins = map[string]time.Time{}
			}
			if s.Order == nil {
				s.Order = map[string][]model.OrderedItem{}
			}
			if s.ClusterSet == nil {
				s.ClusterSet = map[string][]model.OrderedItem{}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

func (s *Store) saveLocked() {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, s.path)
	}
}

func key(host, name string) string { return host + "\x1f" + name }

// Heartbeat upserts a host and replaces its session list. Dashboard meta
// patches are pinned: while pinned, a stale agent view cannot overwrite them.
func (s *Store) Heartbeat(hb model.Heartbeat) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()

	// SEC-OHD-003: prune hosts unseen for hostTTL, then cap distinct hosts by
	// evicting the least-recently-seen one, so the store cannot grow without
	// limit no matter what a (token-holding) caller reports.
	for name, h := range s.Hosts {
		if now.Sub(h.LastSeen) > hostTTL {
			delete(s.Hosts, name)
		}
	}
	h, ok := s.Hosts[hb.Host]
	if !ok {
		if len(s.Hosts) >= maxHosts {
			oldest, oldestSeen := "", time.Time{}
			for name, h := range s.Hosts {
				if oldest == "" || h.LastSeen.Before(oldestSeen) {
					oldest, oldestSeen = name, h.LastSeen
				}
			}
			if oldest != "" {
				delete(s.Hosts, oldest)
			}
		}
		h = &model.Host{Name: hb.Host}
		s.Hosts[hb.Host] = h
	}
	h.LastSeen, h.TmuxVersion, h.OS, h.Arch = now, hb.TmuxVersion, hb.OS, hb.Arch
	h.Hidden = hb.Hidden

	seen := map[string]bool{}
	for _, sess := range hb.Sessions {
		seen[sess.Name] = true
		ns := sess
		ns.Host = hb.Host
		if until, pinned := s.Pins[key(hb.Host, sess.Name)]; pinned && now.Before(until) {
			for _, old := range h.Sessions {
				if old.Name == sess.Name {
					ns.Color, ns.Tag = old.Color, old.Tag
					break
				}
			}
		}
		replaced := false
		for i := range h.Sessions {
			if h.Sessions[i].Name == sess.Name {
				h.Sessions[i] = ns
				replaced = true
				break
			}
		}
		if !replaced {
			h.Sessions = append(h.Sessions, ns)
		}
	}
	kept := h.Sessions[:0]
	for _, sess := range h.Sessions {
		if seen[sess.Name] {
			kept = append(kept, sess)
		}
	}
	h.Sessions = kept

	// Drop manual positions for sessions this host just told us are gone, so a
	// long-lived store does not accumulate entries for dead sessions.
	for group, items := range s.Order {
		alive := items[:0]
		for _, it := range items {
			if it.Host != hb.Host || seen[it.Name] {
				alive = append(alive, it)
			}
		}
		if len(alive) == 0 {
			delete(s.Order, group)
			continue
		}
		s.Order[group] = alive
	}

	// The same for clusters: a host that just told us a session is gone is the
	// authoritative signal, and it is the only pruning clusters get — membership
	// is not derived from anything else the way a color group's is.
	for name, items := range s.ClusterSet {
		alive := items[:0]
		for _, it := range items {
			if it.Host != hb.Host || seen[it.Name] {
				alive = append(alive, it)
			}
		}
		if len(alive) == 0 {
			delete(s.ClusterSet, name)
			continue
		}
		s.ClusterSet[name] = alive
	}

	for k, until := range s.Pins {
		if now.After(until) {
			delete(s.Pins, k)
		}
	}
	s.saveLocked()
}

// Fleet returns hosts sorted by name, with each session's manual position
// resolved from the stored ordering. Sessions are sorted by name within a host;
// the color-grouped order is the dashboard's business, and it re-sorts anyway.
func (s *Store) Fleet() []model.Host {
	s.mu.Lock()
	defer s.mu.Unlock()
	hosts := make([]model.Host, 0, len(s.Hosts))
	for _, h := range s.Hosts {
		cp := *h
		sessions := append([]model.Session(nil), h.Sessions...)
		sort.Slice(sessions, func(i, j int) bool { return sessions[i].Name < sessions[j].Name })
		for i := range sessions {
			sessions[i].Ord = s.ordLocked(sessions[i].Color, sessions[i].Host, sessions[i].Name)
		}
		cp.Sessions = sessions
		hosts = append(hosts, cp)
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Name < hosts[j].Name })
	return hosts
}

// ordLocked is a session's 1-based manual position inside its color group, or 0
// when it has never been placed by hand.
func (s *Store) ordLocked(group, host, name string) int {
	for i, it := range s.Order[group] {
		if it.Host == host && it.Name == name {
			return i + 1
		}
	}
	return 0
}

// Meta applies a dashboard-side color/tag patch and pins it.
func (s *Store) Meta(p model.MetaPatch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.Hosts[p.Host]
	if !ok {
		return ErrNotFound
	}
	for i := range h.Sessions {
		if h.Sessions[i].Name == p.Name {
			if p.Color != nil && *p.Color != h.Sessions[i].Color {
				h.Sessions[i].Color = *p.Color
				// It left its old group, so its position there is meaningless.
				s.dropFromOrdersLocked(p.Host, p.Name)
			}
			if p.Tag != nil {
				h.Sessions[i].Tag = *p.Tag
			}
			s.Pins[key(p.Host, p.Name)] = time.Now().Add(model.PinDuration)
			s.saveLocked()
			return nil
		}
	}
	return ErrNotFound
}

func (s *Store) dropFromOrdersLocked(host, name string) {
	for group, items := range s.Order {
		kept := items[:0]
		for _, it := range items {
			if it.Host != host || it.Name != name {
				kept = append(kept, it)
			}
		}
		if len(kept) == 0 {
			delete(s.Order, group)
			continue
		}
		s.Order[group] = kept
	}
}

// Palette returns the fleet's colors in display order.
func (s *Store) Palette() []model.PaletteEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paletteLocked()
}

func (s *Store) paletteLocked() []model.PaletteEntry {
	if len(s.Colors) == 0 {
		return colors.DefaultPalette()
	}
	return append([]model.PaletteEntry(nil), s.Colors...)
}

// SetPalette replaces the fleet palette (display order + labels).
func (s *Store) SetPalette(entries []model.PaletteEntry) ([]model.PaletteEntry, error) {
	norm, ok := colors.NormalizePalette(entries)
	if !ok {
		return nil, fmt.Errorf("palette must name each of the %d colors exactly once", len(colors.Palette))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Colors = norm
	s.saveLocked()
	return append([]model.PaletteEntry(nil), norm...), nil
}

// Orders returns every non-empty group ordering, in palette display order.
func (s *Store) Orders() []model.GroupOrder {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.GroupOrder, 0, len(s.Order))
	add := func(group string) {
		if items := s.Order[group]; len(items) > 0 {
			out = append(out, model.GroupOrder{Group: group, Items: append([]model.OrderedItem(nil), items...)})
		}
	}
	for _, name := range colors.OrderOf(s.paletteLocked()) {
		add(name)
	}
	add("") // the uncolored group last
	return out
}

// GroupOrder returns one group's manual ordering.
func (s *Store) GroupOrder(group string) []model.OrderedItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]model.OrderedItem(nil), s.Order[group]...)
}

// SetGroupOrder replaces the manual ordering of one color group. Items are kept
// only when they name a session the fleet knows about *and* that session is
// still in this group, so the store never holds an entry ordLocked cannot
// resolve — a stale dashboard, or one that read the fleet before a recolor,
// cannot park a session in the wrong group.
func (s *Store) SetGroupOrder(group string, items []model.OrderedItem) []model.OrderedItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(items) > maxOrderItems {
		items = items[:maxOrderItems]
	}
	kept := make([]model.OrderedItem, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		if it.Host == "" || it.Name == "" || seen[key(it.Host, it.Name)] {
			continue
		}
		sess := s.findLocked(it.Host, it.Name)
		if sess == nil || sess.Color != group {
			continue
		}
		seen[key(it.Host, it.Name)] = true
		kept = append(kept, it)
	}
	if len(kept) == 0 {
		delete(s.Order, group)
	} else {
		s.Order[group] = kept
	}
	s.saveLocked()
	return append([]model.OrderedItem(nil), kept...)
}

func (s *Store) findLocked(host, name string) *model.Session {
	h, ok := s.Hosts[host]
	if !ok {
		return nil
	}
	for i := range h.Sessions {
		if h.Sessions[i].Name == name {
			return &h.Sessions[i]
		}
	}
	return nil
}

// Clusters returns every non-empty cluster, sorted by name. Members are copied
// out: the returned slices must not alias store state across the mutex.
func (s *Store) Clusters() []model.Cluster {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.Cluster, 0, len(s.ClusterSet))
	for name, items := range s.ClusterSet {
		if len(items) == 0 {
			continue
		}
		out = append(out, model.Cluster{Name: name, Members: append([]model.OrderedItem(nil), items...)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Cluster returns one cluster's members, or nil.
func (s *Store) Cluster(name string) []model.OrderedItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]model.OrderedItem(nil), s.ClusterSet[name]...)
}

// SetCluster replaces one cluster's membership. Members are deduped and capped;
// unknown host/session pairs are KEPT — a cluster may name a machine that is
// merely offline, and refusing those would silently shrink the cluster on the
// next write from any surface. The heartbeat prunes by the authoritative signal
// instead (see Heartbeat). An empty member list deletes the cluster.
//
// This is the one place clusters diverge from SetGroupOrder: a color group's
// membership *is* the color, so an unresolvable item is wrong there; cluster
// membership is independent, so it has to survive a host going dark.
func (s *Store) SetCluster(name string, members []model.OrderedItem) (model.Cluster, error) {
	norm, ok := normalizeClusterName(name)
	if !ok {
		return model.Cluster{}, fmt.Errorf("cluster name must be 1..%d visible characters", maxClusterNameLen)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.ClusterSet[norm]; !exists && len(s.ClusterSet) >= maxClusters {
		// Evicting a named fleet-wide group is more surprising than refusing a
		// write, so this one is an error rather than a silent drop.
		return model.Cluster{}, fmt.Errorf("at most %d clusters", maxClusters)
	}
	if len(members) > maxClusterMembers {
		members = members[:maxClusterMembers]
	}
	kept := make([]model.OrderedItem, 0, len(members))
	seen := map[string]bool{}
	for _, it := range members {
		if it.Host == "" || it.Name == "" || seen[key(it.Host, it.Name)] {
			continue
		}
		seen[key(it.Host, it.Name)] = true
		kept = append(kept, it)
	}
	if len(kept) == 0 {
		delete(s.ClusterSet, norm)
		s.saveLocked()
		return model.Cluster{Name: norm}, nil
	}
	s.ClusterSet[norm] = kept
	s.saveLocked()
	return model.Cluster{Name: norm, Members: append([]model.OrderedItem(nil), kept...)}, nil
}

// DeleteCluster removes a cluster. Removing one that is not there is not an
// error — the caller wanted it gone.
func (s *Store) DeleteCluster(name string) error {
	norm, ok := normalizeClusterName(name)
	if !ok {
		return fmt.Errorf("cluster name must be 1..%d visible characters", maxClusterNameLen)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.ClusterSet, norm)
	s.saveLocked()
	return nil
}

// normalizeClusterName strips control characters, collapses whitespace, trims
// and clips to maxClusterNameLen. A purely blank name is invalid.
//
// Not colors.NormalizeLabel: that helper's 32-byte cap is a rendering constraint
// on a group heading, and importing a colors rule into store validation would
// tie two unrelated surfaces together.
func normalizeClusterName(s string) (string, bool) {
	var b strings.Builder
	space := false
	n := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		if r == ' ' {
			if space || n == 0 {
				continue
			}
			space = true
		} else {
			space = false
		}
		if n >= maxClusterNameLen {
			break
		}
		b.WriteRune(r)
		n++
	}
	out := strings.TrimRight(b.String(), " ")
	return out, out != ""
}
