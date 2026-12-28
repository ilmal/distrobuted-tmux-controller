// Package ghostty talks to the running Ghostty terminal: it recognises when a
// process is displayed in a Ghostty surface and opens a new tab (or, on Ghostty
// 1.3 and older, a new window) in it running a command.
package ghostty

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// Host is the Ghostty window a program is displayed in.
type Host struct {
	// SurfaceID identifies the surface (Ghostty 1.4+ exports GHOSTTY_SURFACE_ID).
	// Zero when unknown — Ghostty 1.3 does not export one, and the CLI then
	// targets the focused surface.
	SurfaceID uint64
	// Env carries the variables the ghostty CLI needs to reach the running
	// instance (session bus, display). Inside tmux they live on the tmux client
	// that Ghostty spawned, not on the pane's own environment.
	Env []string
}

var cliEnvKeys = []string{
	"DBUS_SESSION_BUS_ADDRESS",
	"XDG_RUNTIME_DIR",
	"DISPLAY",
	"WAYLAND_DISPLAY",
	"XAUTHORITY",
}

// FromEnv reports whether environ belongs to a process running in a Ghostty
// surface. Ghostty exports TERM_PROGRAM=ghostty (and GHOSTTY_RESOURCES_DIR) to
// every child, including the tmux clients it spawns.
func FromEnv(environ []string) (Host, bool) {
	m := envMap(environ)
	if m["TERM_PROGRAM"] != "ghostty" && m["GHOSTTY_RESOURCES_DIR"] == "" {
		return Host{}, false
	}
	h := Host{}
	if id, err := strconv.ParseUint(m["GHOSTTY_SURFACE_ID"], 0, 64); err == nil {
		h.SurfaceID = id
	}
	for _, k := range cliEnvKeys {
		if v := m[k]; v != "" {
			h.Env = append(h.Env, k+"="+v)
		}
	}
	return h, true
}

// FromPID reads a running process's environment and reports whether it is a
// Ghostty surface.
func FromPID(pid int) (Host, bool) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil || len(raw) == 0 {
		return Host{}, false
	}
	return FromEnv(strings.Split(string(raw), "\x00"))
}

// Available reports whether the ghostty CLI is on PATH.
func Available() bool {
	_, err := exec.LookPath("ghostty")
	return err == nil
}

// OpenTab opens a new tab in the Ghostty window holding host.SurfaceID (0: the
// focused surface) and runs argv in it, titled title. On Ghostty 1.3 and older
// — whose CLI has no +new-tab action — it opens a new window instead. It
// returns the kind of container opened: "tab" or "window". Afterwards it asks
// the app to re-present the hosting surface (best effort), so the terminal the
// command was opened from keeps focus instead of dropping into the new tab.
func OpenTab(host Host, title string, argv ...string) (string, error) {
	kind, action := "window", "+new-window"
	if hasNewTab() {
		kind, action = "tab", "+new-tab"
	}
	args := []string{action}
	if kind == "tab" && host.SurfaceID != 0 {
		args = append(args, fmt.Sprintf("--surface-id=0x%x", host.SurfaceID))
	}
	args = append(args, "--title="+title, "-e")
	args = append(args, argv...)

	cmd := exec.Command("ghostty", args...)
	cmd.Env = cliEnviron(os.Environ(), host)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("ghostty %s: %v (%s)", action, err, strings.TrimSpace(string(out)))
	}
	_ = Refocus(host)
	return kind, nil
}

// Refocus re-presents the surface the command was opened from: the +new-tab
// action switches to the tab it created, and a dashboard firing repeated
// Ctrl+Enter wants to stay put. The app's present-surface action takes the
// surface id as a u64 (the same value GHOSTTY_SURFACE_ID exports); Ghostty's
// org.gtk.Actions.Activate wraps it in an array of variants. Best effort —
// needs gdbus and a surface id; a failure never fails the open.
func Refocus(host Host) error {
	if host.SurfaceID == 0 {
		return nil
	}
	cmd := exec.Command("gdbus", "call", "--session",
		"--dest", "com.mitchellh.ghostty",
		"--object-path", "/com/mitchellh/ghostty",
		"--method", "org.gtk.Actions.Activate",
		"present-surface",
		fmt.Sprintf("[<@t 0x%x>]", host.SurfaceID),
		"{}")
	cmd.Env = cliEnviron(os.Environ(), host)
	_, err := cmd.CombinedOutput()
	return err
}

var (
	newTabOnce sync.Once
	newTabOK   bool
)

// ResetProbe clears the cached +new-tab probe result. Tests only — the probe
// result would otherwise depend on whichever fake CLI ran first.
func ResetProbe() {
	newTabOnce = sync.Once{}
	newTabOK = false
}

// hasNewTab reports whether this ghostty CLI knows +new-tab (Ghostty 1.4+).
// The CLI does not change while dtc runs, so the probe result is cached.
func hasNewTab() bool {
	newTabOnce.Do(func() {
		out, err := exec.Command("ghostty", "+help").CombinedOutput()
		newTabOK = err == nil && bytes.Contains(out, []byte("+new-tab"))
	})
	return newTabOK
}

// cliEnviron builds the environment for the CLI: this process's environment
// with the hosting surface's variables on top. A variable only has one slot —
// a duplicate key would leave the first (this process's) value winning — and
// GHOSTTY_SURFACE_ID is always dropped from the base: inside tmux it is the
// tmux server's inherited value, a different window altogether.
func cliEnviron(base []string, host Host) []string {
	override := map[string]bool{"GHOSTTY_SURFACE_ID": true}
	for _, kv := range host.Env {
		if k, _, ok := strings.Cut(kv, "="); ok {
			override[k] = true
		}
	}
	out := make([]string, 0, len(base)+len(host.Env)+1)
	for _, kv := range base {
		if k, _, ok := strings.Cut(kv, "="); ok && override[k] {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, host.Env...)
	if host.SurfaceID != 0 {
		out = append(out, fmt.Sprintf("GHOSTTY_SURFACE_ID=0x%x", host.SurfaceID))
	}
	return out
}

func envMap(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			m[k] = v
		}
	}
	return m
}
