package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeTmux puts a stand-in tmux first on PATH that records the argv it was
// called with, so the exact command line OpenWindow builds can be asserted
// without a real tmux server. It returns the path of that recording.
func fakeTmux(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + log + "\nprintf '@99\\n'\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func recorded(t *testing.T, log string) string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The pane running the attach must clear TMUX for itself: the tmux server sets
// it in every pane it creates, and a pane that still has it refuses to attach,
// so the window would die the instant it opened. Clearing AttachWindowCmd's Env
// without carrying it onto the command line loses exactly that.
func TestOpenWindowClearsTmuxInThePane(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "")

	id, err := OpenWindow("uitest", AttachWindowCmd("probe-a"))
	if err != nil {
		t.Fatal(err)
	}
	if id != "@99" {
		t.Errorf("window id = %q, want %q", id, "@99")
	}
	got := recorded(t, log)
	if !strings.Contains(got, "env -u TMUX tmux new-session -A -s probe-a") {
		t.Errorf("pane command does not clear TMUX:\n%s", got)
	}
	// Right after the current window, so a group opens in listed order.
	if !strings.Contains(got, "-a\n-t\nuitest\n") {
		t.Errorf("window is not placed after the current one:\n%s", got)
	}
}

// A tmux started on its own socket must open the group on that same server —
// the default one does not have this session at all.
//
// -S must precede the command name: after it, tmux reads it as an unknown
// new-window flag and silently ignores it, so the window lands on the default
// server and the "open a whole color" key appears to do nothing.
func TestOpenWindowKeepsTheServerSocket(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")

	if _, err := OpenWindow("uitest", AttachWindowCmd("probe-a")); err != nil {
		t.Fatal(err)
	}
	got := recorded(t, log)
	if !strings.Contains(got, "-S\n/tmp/probe.sock\n") {
		t.Fatalf("socket not passed through to tmux:\n%s", got)
	}
	sAt := strings.Index(got, "-S\n")
	if cmdAt := strings.Index(got, "new-window\n"); cmdAt < sAt {
		t.Errorf("-S must come before the command name, got:\n%s", got)
	}
}

// The default server is selected by leaving -S out entirely.
func TestOpenWindowWithoutSocketOmitsS(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "")

	if _, err := OpenWindow("uitest", AttachWindowCmd("probe-a")); err != nil {
		t.Fatal(err)
	}
	if got := recorded(t, log); strings.Contains(got, "\n-S\n") {
		t.Errorf("unexpected -S on the default socket:\n%s", got)
	}
}

func TestAttachWindowCmdDropsTmux(t *testing.T) {
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")

	cmd := AttachWindowCmd("probe-a")
	if cmd.Args[0] != "tmux" || !strings.HasSuffix(strings.Join(cmd.Args, " "), "new-session -A -s probe-a") {
		t.Errorf("unexpected argv: %v", cmd.Args)
	}
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "TMUX=") {
			t.Fatalf("TMUX not cleared from the pane environment: %v", cmd.Env)
		}
	}
	// envWithout must not have thrown the rest of the environment away.
	if _, ok := os.LookupEnv("PATH"); ok && len(cmd.Env) == 0 {
		t.Error("pane environment is empty; expected everything but TMUX")
	}
}

// socketDir parses TMUX="<socket>,<pid>,<index>". A malformed value falls back
// to the default server rather than a bogus -S path.
func TestSocketDir(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"/tmp/probe.sock,4242,0", "/tmp/probe.sock"},
		{"no-comma", ""},
		{",4242,0", ""},
	} {
		t.Setenv("TMUX", tc.in)
		if got := socketDir(); got != tc.want {
			t.Errorf("socketDir(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// OpenWindow is also used with a plain ssh command, which brings no Env of its
// own; the TMUX clearing must not leak into that case.
func TestOpenWindowLeavesAForeignCommandAlone(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "")

	cmd := exec.Command("ssh", "-t", "node1", "tmux new-session -A -s remote")
	if _, err := OpenWindow("uitest", cmd); err != nil {
		t.Fatal(err)
	}
	got := recorded(t, log)
	if strings.Contains(got, "env -u TMUX") {
		t.Errorf("ssh command should be run as-is:\n%s", got)
	}
	if !strings.Contains(got, "ssh -t node1") {
		t.Errorf("ssh command missing from the window:\n%s", got)
	}
}

// --- CurrentWindowID ---

// fakeTmuxPrinting is fakeTmux with a fixed stdout, for the query helpers that
// parse tmux's answer.
func fakeTmuxPrinting(t *testing.T, out string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + log + "\nprintf '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestCurrentWindowID(t *testing.T) {
	log := fakeTmuxPrinting(t, ` @7`+"\n")
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")
	t.Setenv("TMUX_PANE", "")

	id, err := CurrentWindowID()
	if err != nil {
		t.Fatalf("current window id: %v", err)
	}
	if id != "@7" {
		t.Errorf("window id = %q, want %q", id, "@7")
	}
	got := recorded(t, log)
	if !strings.Contains(got, "display-message\n-p\n") || !strings.Contains(got, "#{window_id}\n") {
		t.Errorf("unexpected display-message argv:\n%s", got)
	}
}

// With TMUX_PANE set, the query targets this pane: display-message without -t
// answers for the client's current window, which is wrong for a process in a
// background window.
func TestCurrentWindowIDTargetsThePane(t *testing.T) {
	log := fakeTmuxPrinting(t, `@7`+"\n")
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")
	t.Setenv("TMUX_PANE", "%3")

	id, err := CurrentWindowID()
	if err != nil {
		t.Fatalf("current window id: %v", err)
	}
	if id != "@7" {
		t.Errorf("window id = %q, want %q", id, "@7")
	}
	if got := recorded(t, log); !strings.Contains(got, "-t\n%3\n") {
		t.Errorf("display-message is not pinned to the pane:\n%s", got)
	}
}

func TestCurrentWindowIDOutsideTmux(t *testing.T) {
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")

	id, err := CurrentWindowID()
	if err == nil {
		t.Fatalf("expected an error outside tmux, got id %q", id)
	}
	if id != "" {
		t.Errorf("id = %q, want empty", id)
	}
}

// --- OpenTabs ---

// fakeTmuxSeq is fakeTmux for the chaining tests: it APPENDS every call to one
// log (so a multi-tab run is recorded in full) and fails the Nth *new-window*
// when failAt > 0, so partial-failure behavior can be asserted. Only new-window
// is counted: NameWindow also shells out, and counting that would fail the wrong
// call.
func fakeTmuxSeq(t *testing.T, failAt int) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	count := filepath.Join(dir, "count")
	fail := ""
	if failAt > 0 {
		fail = "if [ \"$n\" -eq " + itoa(failAt) + " ]; then exit 1; fi\n"
	}
	script := `#!/bin/sh
if [ "$1" = "new-window" ]; then
  n=$(cat ` + count + ` 2>/dev/null || echo 0)
  n=$((n+1))
  echo $n > ` + count + `
` + fail + `  printf '%s\n' "$@" >> ` + log + `
  printf -- '---\n' >> ` + log + `
  printf '@%s\n' "$n"
  exit 0
fi
printf '%s\n' "$@" >> ` + log + `
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// Tabs come out in the order they were handed over: the first anchors to the
// session, each later one to the window before it. Anchoring everything to the
// session would pin them all to its current window and reverse the group.
func TestOpenTabsChainsInOrder(t *testing.T) {
	log := fakeTmuxSeq(t, 0)
	t.Setenv("TMUX", "")

	opened, err := OpenTabs("dtc-work", []Tab{
		{Cmd: AttachWindowCmd("one"), Title: "one"},
		{Cmd: AttachWindowCmd("two"), Title: "two"},
	})
	if err != nil {
		t.Fatalf("open tabs: %v", err)
	}
	if opened != 2 {
		t.Fatalf("opened %d, want 2", opened)
	}
	got := recorded(t, log)
	// First window: anchored to the session.
	if !strings.Contains(got, "-a\n-t\ndtc-work\n") {
		t.Errorf("first tab is not anchored to the session:\n%s", got)
	}
	// Second window: anchored to the first window's id (@1 from the fake).
	if !strings.Contains(got, "-a\n-t\n@1\n") {
		t.Errorf("second tab is not chained to the first window:\n%s", got)
	}
	if strings.Index(got, "one") > strings.Index(got, "two") {
		t.Errorf("tabs opened out of order:\n%s", got)
	}
}

// Opening a group next to the current window: the anchor is a window id like
// "@7", not a session name. The first tab lands right after it and each later
// tab chains after the window the previous one opened.
func TestOpenTabsAcceptsWindowAnchor(t *testing.T) {
	log := fakeTmuxSeq(t, 0)
	t.Setenv("TMUX", "")

	opened, err := OpenTabs("@7", []Tab{
		{Cmd: AttachWindowCmd("one"), Title: "one"},
		{Cmd: AttachWindowCmd("two"), Title: "two"},
	})
	if err != nil {
		t.Fatalf("open tabs: %v", err)
	}
	if opened != 2 {
		t.Fatalf("opened %d, want 2", opened)
	}
	got := recorded(t, log)
	if !strings.Contains(got, "-a\n-t\n@7\n") {
		t.Errorf("first tab is not anchored to the current window id:\n%s", got)
	}
	if !strings.Contains(got, "-a\n-t\n@1\n") {
		t.Errorf("second tab is not chained to the first window:\n%s", got)
	}
}

// A failure on one tab must not stop the rest: the loop records it and carries
// on, so a single dead host does not cost you the whole window group.
func TestOpenTabsKeepsGoingAfterAFailure(t *testing.T) {
	log := fakeTmuxSeq(t, 2)
	t.Setenv("TMUX", "")

	opened, err := OpenTabs("dtc-work", []Tab{
		{Cmd: AttachWindowCmd("one"), Title: "one"},
		{Cmd: AttachWindowCmd("two"), Title: "two"},
		{Cmd: AttachWindowCmd("three"), Title: "three"},
	})
	if err == nil {
		t.Fatal("expected the second tab's failure to be reported")
	}
	if opened != 2 {
		t.Fatalf("opened %d, want 2 (the third tab must still run)", opened)
	}
	if got := recorded(t, log); !strings.Contains(got, "three") {
		t.Errorf("the loop stopped at the failure instead of continuing:\n%s", got)
	}
}

// Each window is named after its pane has had time to attach; set-option on a
// window whose pane has not started yet is lost.
func TestOpenTabsNamesEachWindow(t *testing.T) {
	log := fakeTmuxSeq(t, 0)
	t.Setenv("TMUX", "")

	if _, err := OpenTabs("dtc-work", []Tab{
		{Cmd: AttachWindowCmd("one"), Title: "🟢 one"},
		{Cmd: AttachWindowCmd("two"), Title: "🔵 two"},
	}); err != nil {
		t.Fatalf("open tabs: %v", err)
	}
	got := recorded(t, log)
	for _, want := range []string{"@dtc-title\n🟢 one", "@dtc-title\n🔵 two"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing tab title %q in:\n%s", want, got)
		}
	}
}

// A tab with no command is a tab that could not be built (no ssh route). It is
// skipped rather than attempted, and does not count as opened.
func TestOpenTabsSkipsEmptyCommand(t *testing.T) {
	log := fakeTmuxSeq(t, 0)
	t.Setenv("TMUX", "")

	opened, err := OpenTabs("dtc-work", []Tab{
		{Cmd: AttachWindowCmd("one"), Title: "one"},
		{Cmd: nil, Title: "unreachable"},
	})
	if err == nil {
		t.Fatal("a nil command should be reported as an error")
	}
	if opened != 1 {
		t.Fatalf("opened %d, want 1", opened)
	}
	if got := recorded(t, log); strings.Contains(got, "unreachable") {
		t.Errorf("a tab with no command should never reach tmux:\n%s", got)
	}
}

// --- SwitchClient ---

// Inside tmux, connect means switch-client — new-session -A refuses to run
// nested. The fake answers rc 0 for everything, so has-session "finds" the
// session and no creation is attempted.
func TestSwitchClientSwitchesAnExistingSession(t *testing.T) {
	log := fakeTmuxSeq(t, 0)
	t.Setenv("TMUX", "")

	if err := SwitchClient("mine"); err != nil {
		t.Fatalf("switch: %v", err)
	}
	got := recorded(t, log)
	if !strings.Contains(got, "has-session\n-t\nmine") {
		t.Errorf("existence not checked first:\n%s", got)
	}
	if !strings.Contains(got, "switch-client\n-t\nmine") {
		t.Errorf("did not switch client:\n%s", got)
	}
	if strings.Contains(got, "new-session") {
		t.Errorf("an existing session must not be created again:\n%s", got)
	}
}
