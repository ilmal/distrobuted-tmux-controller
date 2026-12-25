package model

import (
	"testing"
	"time"
)

// Stale() is what every dashboard uses to grey out a host, so the boundary
// matters: a host seen within 3 minutes is fresh, older is stale.
func TestHostStale(t *testing.T) {
	cases := []struct {
		name   string
		last   time.Time
		stale  bool
	}{
		{"just now", time.Now(), false},
		{"two minutes", time.Now().Add(-2 * time.Minute), false},
		{"four minutes", time.Now().Add(-4 * time.Minute), true},
		{"an hour", time.Now().Add(-time.Hour), true},
	}
	for _, c := range cases {
		h := Host{Name: "node1", LastSeen: c.last}
		if got := h.Stale(); got != c.stale {
			t.Errorf("%s: Stale() = %v, want %v", c.name, got, c.stale)
		}
	}
}

// A zero LastSeen (a host object with no beat yet) is stale, never fresh.
func TestHostZeroLastSeenIsStale(t *testing.T) {
	var h Host
	if !h.Stale() {
		t.Error("zero LastSeen should be stale")
	}
}
