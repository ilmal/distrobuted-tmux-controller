package ghostty

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestFromEnvRecognisesGhosttySurface(t *testing.T) {
	host, ok := FromEnv([]string{
		"TERM_PROGRAM=ghostty",
		"GHOSTTY_SURFACE_ID=0x5b6092225cbce8f7",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
		"DISPLAY=:0",
		"HOME=/home/me",
		"SECRET_TOKEN=nope",
	})
	if !ok {
		t.Fatal("a Ghostty surface was not recognised")
	}
	if host.SurfaceID != 0x5b6092225cbce8f7 {
		t.Errorf("SurfaceID = %#x", host.SurfaceID)
	}
	env := strings.Join(host.Env, "\n")
	for _, want := range []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus", "DISPLAY=:0"} {
		if !strings.Contains(env, want) {
			t.Errorf("host env missing %q:\n%s", want, env)
		}
	}
	if strings.Contains(env, "SECRET_TOKEN") || strings.Contains(env, "HOME=") {
		t.Errorf("unrelated variables leaked into the host env:\n%s", env)
	}
}

func TestFromEnvRecognisesTmuxPaneUnderGhostty(t *testing.T) {
	// Inside tmux TERM_PROGRAM is tmux's; GHOSTTY_RESOURCES_DIR is what remains.
	host, ok := FromEnv([]string{"TERM_PROGRAM=tmux", "GHOSTTY_RESOURCES_DIR=/usr/share/ghostty"})
	if !ok {
		t.Fatal("a Ghostty-born tmux pane was not recognised")
	}
	if host.SurfaceID != 0 {
		t.Errorf("no surface id should be reported, got %#x", host.SurfaceID)
	}
}

func TestFromEnvRejectsOtherTerminals(t *testing.T) {
	for _, environ := range [][]string{
		{"TERM=xterm-256color", "TERM_PROGRAM=xterm"},
		{"TERM_PROGRAM=Apple_Terminal"},
		{},
	} {
		if _, ok := FromEnv(environ); ok {
			t.Errorf("misidentified %v as Ghostty", environ)
		}
	}
}

func TestFromEnvIgnoresMalformedSurfaceID(t *testing.T) {
	host, ok := FromEnv([]string{"TERM_PROGRAM=ghostty", "GHOSTTY_SURFACE_ID=not-a-number"})
	if !ok {
		t.Fatal("surface should still be recognised")
	}
	if host.SurfaceID != 0 {
		t.Errorf("malformed id should be dropped, got %#x", host.SurfaceID)
	}
}

func TestCLIEnvironHostValuesOverrideInherited(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"DISPLAY=:99",
		"GHOSTTY_SURFACE_ID=0x1111", // stale value inherited from the tmux server
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/wrong",
	}
	host := Host{
		SurfaceID: 0x2222,
		Env: []string{
			"DISPLAY=:0",
			"DBUS_SESSION_BUS_ADDRESS=unix:path=/right",
		},
	}
	got := cliEnviron(base, host)
	count := func(key string) int {
		n := 0
		for _, kv := range got {
			if strings.HasPrefix(kv, key+"=") {
				n++
			}
		}
		return n
	}
	for _, key := range []string{"DISPLAY", "DBUS_SESSION_BUS_ADDRESS", "GHOSTTY_SURFACE_ID", "PATH"} {
		if c := count(key); c != 1 {
			t.Errorf("%s appears %d times, want exactly 1:\n%v", key, c, got)
		}
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{"DISPLAY=:0", "DBUS_SESSION_BUS_ADDRESS=unix:path=/right", "GHOSTTY_SURFACE_ID=0x2222", "PATH=/usr/bin"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "0x1111") || strings.Contains(joined, "/wrong") {
		t.Errorf("inherited value survived:\n%s", joined)
	}
}

func TestCLIEnvironDropsSurfaceIDWhenUnknown(t *testing.T) {
	got := cliEnviron([]string{"PATH=/usr/bin", "GHOSTTY_SURFACE_ID=0x1"}, Host{})
	if strings.Contains(strings.Join(got, "\n"), "GHOSTTY_SURFACE_ID") {
		t.Errorf("no surface id should be passed when the host has none: %v", got)
	}
}

// fakeGhostty puts a stand-in ghostty on PATH. It records its argv (one per
// line) to argvFile and its environment to envFile; +help prints helpText.
// A stand-in gdbus lands next to argvFile (recorded to "gdbus"), so OpenTab's
// best-effort refocus never reaches a real bus.
func fakeGhostty(t *testing.T, helpText string, exitCode int) (argvFile, envFile, gdbusFile string) {
	t.Helper()
	ResetProbe()
	t.Cleanup(ResetProbe)
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv")
	envFile = filepath.Join(dir, "env")
	helpFile := filepath.Join(dir, "help")
	if err := os.WriteFile(helpFile, []byte(helpText), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"+help\" ]; then cat " + shq(helpFile) + "; exit 0; fi\n" +
		"printf '%s\\n' \"$@\" > " + shq(argvFile) + "\n" +
		"env > " + shq(envFile) + "\n" +
		"echo 'ghostty: some error' >&2\n" +
		"exit " + strconv.Itoa(exitCode) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "ghostty"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	gdbusFile = filepath.Join(dir, "gdbus-calls")
	gdbus := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shq(gdbusFile) + "\nexit " + strconv.Itoa(exitCode) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "gdbus"), []byte(gdbus), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argvFile, envFile, gdbusFile
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func readLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

const helpWithNewTab = "Available actions:\n  +new-window\n  +new-tab\n"
const helpOldGhostty = "Available actions:\n  +new-window\n"

func TestOpenTabUsesNewTabOnGhostty14(t *testing.T) {
	argvFile, envFile, _ := fakeGhostty(t, helpWithNewTab, 0)
	host := Host{SurfaceID: 0xabc, Env: []string{"DISPLAY=:0", "DBUS_SESSION_BUS_ADDRESS=unix:path=/bus"}}

	kind, err := OpenTab(host, "🟢 alpha · main", "bash", "-lc", "dtc attach alpha --host main; exec bash")
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	if kind != "tab" {
		t.Errorf("kind = %q, want tab", kind)
	}
	argv := readLines(t, argvFile)
	wantPrefix := []string{"+new-tab", "--surface-id=0xabc", "--title=🟢 alpha · main", "-e", "bash", "-lc", "dtc attach alpha --host main; exec bash"}
	if strings.Join(argv, "\x00") != strings.Join(wantPrefix, "\x00") {
		t.Errorf("argv = %q, want %q", argv, wantPrefix)
	}
	env := string(mustRead(t, envFile))
	for _, want := range []string{"GHOSTTY_SURFACE_ID=0xabc", "DISPLAY=:0", "DBUS_SESSION_BUS_ADDRESS=unix:path=/bus"} {
		if !strings.Contains(env, want) {
			t.Errorf("CLI env missing %s", want)
		}
	}
}

func TestOpenTabOmitsSurfaceIDWhenUnknown(t *testing.T) {
	argvFile, _, _ := fakeGhostty(t, helpWithNewTab, 0)
	if _, err := OpenTab(Host{}, "alpha", "bash", "-lc", "dtc attach alpha --host main; exec bash"); err != nil {
		t.Fatal(err)
	}
	for _, a := range readLines(t, argvFile) {
		if strings.HasPrefix(a, "--surface-id") {
			t.Errorf("surface id passed without knowing one: %v", readLines(t, argvFile))
		}
	}
}

func TestOpenTabFallsBackToNewWindowOnOldGhostty(t *testing.T) {
	argvFile, _, _ := fakeGhostty(t, helpOldGhostty, 0)
	kind, err := OpenTab(Host{SurfaceID: 0xabc}, "alpha", "bash", "-lc", "dtc attach alpha --host main; exec bash")
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	if kind != "window" {
		t.Errorf("kind = %q, want window", kind)
	}
	argv := readLines(t, argvFile)
	if len(argv) == 0 || argv[0] != "+new-window" {
		t.Fatalf("argv = %v, want +new-window first", argv)
	}
	for _, a := range argv {
		if strings.HasPrefix(a, "--surface-id") {
			t.Errorf("--surface-id is a +new-tab flag; +new-window got %v", argv)
		}
	}
	if !strings.Contains(argv[len(argv)-1], "dtc attach alpha") {
		t.Errorf("command lost: %v", argv)
	}
}

func TestOpenTabReportsGhosttyFailure(t *testing.T) {
	fakeGhostty(t, helpWithNewTab, 1)
	_, err := OpenTab(Host{}, "alpha", "bash", "-lc", "x")
	if err == nil {
		t.Fatal("a failing ghostty CLI must be an error")
	}
	if !strings.Contains(err.Error(), "ghostty") {
		t.Errorf("error should name ghostty: %v", err)
	}
}

// Opening a tab steals focus; the app's present-surface action gives it back
// to the surface the command was opened from.
func TestOpenTabRefocusesTheHostingSurface(t *testing.T) {
	_, _, gdbusFile := fakeGhostty(t, helpWithNewTab, 0)
	host := Host{SurfaceID: 0xabc, Env: []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=/bus"}}
	if _, err := OpenTab(host, "alpha", "bash", "-lc", "x"); err != nil {
		t.Fatal(err)
	}
	calls := readLines(t, gdbusFile)
	joined := strings.Join(calls, "\x00")
	for _, want := range []string{"--dest", "com.mitchellh.ghostty", "org.gtk.Actions.Activate", "present-surface", "[<@t 0xabc>]"} {
		if !strings.Contains(joined, want) {
			t.Errorf("gdbus call missing %q:\n%s", want, joined)
		}
	}
}

func TestRefocusSkipsWithoutASurfaceID(t *testing.T) {
	_, _, gdbusFile := fakeGhostty(t, helpWithNewTab, 0)
	if err := Refocus(Host{}); err != nil {
		t.Fatalf("Refocus without a surface id should be a no-op, got %v", err)
	}
	if _, err := os.Stat(gdbusFile); !os.IsNotExist(err) {
		t.Error("gdbus should not have been called without a surface id")
	}
}

// A failed refocus must never turn a successful open into an error.
func TestOpenTabSucceedsEvenIfRefocusFails(t *testing.T) {
	dir := t.TempDir()
	fakeGhostty(t, helpWithNewTab, 0)
	gdb := "#!/bin/sh\nexit 3\n"
	if err := os.WriteFile(filepath.Join(dir, "gdbus"), []byte(gdb), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	kind, err := OpenTab(Host{SurfaceID: 0xabc}, "alpha", "bash", "-lc", "x")
	if err != nil {
		t.Fatalf("OpenTab must succeed despite a failed refocus: %v", err)
	}
	if kind != "tab" {
		t.Errorf("kind = %q, want tab", kind)
	}
}

func TestAvailableIsFalseWithoutGhosttyCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if Available() {
		t.Error("Available with an empty PATH should be false")
	}
	if _, err := OpenTab(Host{}, "alpha", "bash", "-lc", "x"); err == nil {
		t.Error("OpenTab without the CLI must fail")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
