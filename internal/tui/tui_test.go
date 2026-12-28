package tui

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ilmal/distrobuted-tmux-controller/internal/colors"
	"github.com/ilmal/distrobuted-tmux-controller/internal/config"
	"github.com/ilmal/distrobuted-tmux-controller/internal/ghostty"
	"github.com/ilmal/distrobuted-tmux-controller/internal/model"
)

// fakeTmux puts a stand-in tmux first on PATH that records the argv of every
// call and answers each new-window with a fresh window id, so openGroupCmd can
// be exercised without a tmux server. It returns the recording's path.
//
// Everything except the window ids is canned: `display-message` reports the
// session dtc is "running in", so the group opens into a name the test knows.
func fakeTmux(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	count := filepath.Join(dir, "count")
	clients := filepath.Join(dir, "clients")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = display-message ]; then\n" +
		"  case \"$*\" in *'#{window_id}'*) echo '@7';; *) echo uitest;; esac\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = list-clients ]; then cat " + clients + " 2>/dev/null; exit 0; fi\n" +
		"printf '%s\\n' \"$@\" >> " + log + "\n" +
		"n=$(cat " + count + " 2>/dev/null || echo 0); n=$((n + 1)); echo $n > " + count + "\n" +
		"printf '@%s\\n' \"$n\"\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// fakeClient makes fakeTmux report a tmux client attached to session uitest
// with the given pid and activity time.
func fakeClient(t *testing.T, logFor string, pid int, activity int64) {
	t.Helper()
	line := fmt.Sprintf("uitest\x1f%d\x1f%d\n", pid, activity)
	if err := os.WriteFile(filepath.Join(filepath.Dir(logFor), "clients"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ghosttyClient spawns a stand-in tmux client process carrying the environment
// of a process Ghostty started (TERM_PROGRAM=ghostty, a surface id). It stands
// in for what /proc/<client pid>/environ holds in real life.
func ghosttyClient(t *testing.T, surfaceID string) int {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	cmd.Env = append(os.Environ(), "TERM_PROGRAM=ghostty", "GHOSTTY_SURFACE_ID="+surfaceID, "DISPLAY=:42")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	return cmd.Process.Pid
}

// clearGhosttyEnv makes the test process look like a non-Ghostty terminal.
func clearGhosttyEnv(t *testing.T) {
	t.Helper()
	t.Setenv("TERM_PROGRAM", "xterm")
	t.Setenv("GHOSTTY_RESOURCES_DIR", "")
	t.Setenv("GHOSTTY_SURFACE_ID", "")
}

// fakeGhosttyCLI puts a stand-in ghostty on PATH that knows +new-tab.
func fakeGhosttyCLI(t *testing.T, help string) (argvFile, envFile string) {
	t.Helper()
	ghostty.ResetProbe()
	t.Cleanup(ghostty.ResetProbe)
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv")
	envFile = filepath.Join(dir, "env")
	helpFile := filepath.Join(dir, "help")
	if err := os.WriteFile(helpFile, []byte(help), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"+help\" ]; then cat " + helpFile + "; exit 0; fi\n" +
		"printf '%s\\n' \"$@\" > " + argvFile + "\n" +
		"env > " + envFile + "\n"
	if err := os.WriteFile(filepath.Join(dir, "ghostty"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argvFile, envFile
}

func recorded(t *testing.T, log string) string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sized gives the model a real terminal size, so the viewport actually renders
// (a zero-height viewport returns an empty string, which would make every
// preview assertion vacuous).
func sized(m *Model) *Model {
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	out := next.(Model)
	return &out
}

// testModel builds a Model with a canned fleet: a local machine (node1), another
// server (main), and a client machine (laptop) that declares itself hidden.
func testModel() *Model {
	cfg := &config.Config{
		Hostname: "node1",
		Hosts: map[string]config.HostCfg{
			"node1":  {},
			"web":    {SSH: "web"},
			"laptop": {SSH: "laptop"},
		},
	}
	m := &Model{cfg: cfg, confirmRow: -1, mode: viewColors, palette: colors.DefaultPalette()}
	now := time.Now()
	m.fleet = []model.Host{
		{Name: "node1", LastSeen: now, Sessions: []model.Session{
			{Name: "alpha", Host: "node1", Activity: now.Unix()},
			{Name: "beta", Host: "node1", Activity: now.Unix()},
		}},
		{Name: "web", LastSeen: now, Sessions: []model.Session{
			{Name: "gamma", Host: "web", Activity: now.Unix()},
		}},
		// Declares itself a client machine via its heartbeat.
		{Name: "laptop", LastSeen: now, Hidden: true, Sessions: []model.Session{
			{Name: "ghostty-1", Host: "laptop", Activity: now.Unix()},
			{Name: "ghostty-2", Host: "laptop", Activity: now.Unix()},
		}},
	}
	m.buildRows()
	return m
}

func TestSelfDeclaredHiddenHostExcluded(t *testing.T) {
	m := testModel()
	if m.totalAll != 3 {
		t.Fatalf("expected 3 visible sessions, got %d", m.totalAll)
	}
	if m.hiddenCnt != 2 {
		t.Fatalf("expected 2 hidden sessions counted, got %d", m.hiddenCnt)
	}
	for _, r := range m.allRows {
		if r.Host == "laptop" {
			t.Fatalf("client machine leaked into visible rows: %s", r.Name)
		}
	}
}

func TestRevealShowsClientMachine(t *testing.T) {
	m := testModel()
	m.showHidden = true
	m.buildRows()
	if m.totalAll != 5 {
		t.Fatalf("expected 5 sessions with hidden revealed, got %d", m.totalAll)
	}
}

func TestClientMachineHidesFromItself(t *testing.T) {
	// A client machine's own sessions are scratch terminal windows; hiding the
	// host means hiding them on the client too, not only on the servers.
	cfg := &config.Config{
		Hostname: "laptop",
		Hosts:    map[string]config.HostCfg{"laptop": {Hidden: true}},
	}
	m := &Model{cfg: cfg, confirmRow: -1}
	m.fleet = []model.Host{{Name: "laptop", LastSeen: time.Now(), Hidden: true,
		Sessions: []model.Session{{Name: "ghostty-1", Host: "laptop"}}}}
	m.buildRows()
	if m.totalAll != 0 {
		t.Fatalf("client machine still listed its own sessions: visible=%d", m.totalAll)
	}
	if m.hiddenCnt != 1 {
		t.Fatalf("expected the hidden count to include itself, got %d", m.hiddenCnt)
	}
	// ...but it is always one keypress away.
	m.showHidden = true
	m.buildRows()
	if m.totalAll != 1 {
		t.Fatalf("reveal should bring the client's own sessions back, got %d", m.totalAll)
	}
}

func TestTabScopesRows(t *testing.T) {
	m := testModel()
	if len(m.visibleHosts()) != 2 {
		t.Fatalf("expected 2 host tabs (client hidden), got %d", len(m.visibleHosts()))
	}
	// Tabs are ordered local-first.
	if got := m.visibleHosts()[0]; got != "node1" {
		t.Fatalf("expected local host first, got %q", got)
	}
	m.setTab("web")
	if len(m.rows) != 1 || m.rows[0].Host != "web" {
		t.Fatalf("main tab should hold only its own sessions, got %d rows", len(m.rows))
	}
	m.setTab(allTab)
	if len(m.rows) != 3 {
		t.Fatalf("all tab should hold every visible session, got %d", len(m.rows))
	}
}

func TestTabSurvivesFilter(t *testing.T) {
	m := testModel()
	m.setTab("node1")
	m.filter = "alpha"
	m.applyFilterSort()
	if len(m.rows) != 1 || m.rows[0].Name != "alpha" {
		t.Fatalf("filter within a tab lost its scope: %+v", m.rows)
	}
	m.filter = ""
	m.applyFilterSort()
	if len(m.rows) != 2 {
		t.Fatalf("clearing the filter should restore the tab's rows, got %d", len(m.rows))
	}
}

func TestCycleTabWraps(t *testing.T) {
	m := testModel()
	// all -> node1 -> main -> all
	m.cycleTab(1)
	if m.tabHost != "node1" {
		t.Fatalf("expected node1, got %q", m.tabHost)
	}
	m.cycleTab(1)
	if m.tabHost != "web" {
		t.Fatalf("expected web, got %q", m.tabHost)
	}
	m.cycleTab(1)
	if m.tabHost != allTab {
		t.Fatalf("expected wrap to all, got %q", m.tabHost)
	}
	m.cycleTab(-1)
	if m.tabHost != "web" {
		t.Fatalf("expected backward wrap to web, got %q", m.tabHost)
	}
}

func TestTabFallsBackWhenHostVanishes(t *testing.T) {
	m := testModel()
	m.setTab("web")
	// main drops out of the fleet entirely.
	m.fleet = m.fleet[:1]
	m.buildRows()
	if m.tabHost != allTab {
		t.Fatalf("stale tab should fall back to all, got %q", m.tabHost)
	}
}

func TestTabCountsIgnoreFilter(t *testing.T) {
	m := testModel()
	m.filter = "alpha"
	m.applyFilterSort()
	all, per := m.tabCounts()
	if all != 3 || per["node1"] != 2 || per["web"] != 1 {
		t.Fatalf("tab counts should be filter-independent, got all=%d per=%v", all, per)
	}
}

func TestPaletteIsPastelAndComplete(t *testing.T) {
	if len(colors.Palette) != 9 {
		t.Fatalf("expected 9 palette colors, got %d", len(colors.Palette))
	}
	seen := map[string]bool{}
	for _, d := range colors.Palette {
		if seen[d.Name] {
			t.Fatalf("duplicate palette color %q", d.Name)
		}
		seen[d.Name] = true
		if d.ANSI < 0 || d.ANSI > 255 {
			t.Fatalf("color %q has out-of-range ANSI %d", d.Name, d.ANSI)
		}
		if len(d.Hex) != 7 || d.Hex[0] != '#' {
			t.Fatalf("color %q has malformed hex %q", d.Name, d.Hex)
		}
		if d.Emoji == "" {
			t.Fatalf("color %q has no emoji", d.Name)
		}
	}
}

// A session with no color is the default, and an unknown key is not invented
// into a real color: the fleet starts as one plain list.
func TestUncoloredByDefault(t *testing.T) {
	for _, in := range []string{"", "bogus", "red-ish"} {
		d := colors.For("proj", in)
		if d.Colored() {
			t.Fatalf("color %q resolved to %q, want uncolored", in, d.Name)
		}
		if got := d.Title("proj"); got != "proj" {
			t.Fatalf("uncolored title should be the bare name, got %q", got)
		}
	}
	if got := colors.For("x", "green").Title("x"); got != "🟢 x" {
		t.Fatalf("colored title wrong: %q", got)
	}
}

// The colors view groups by color in the palette's display order, uncolored
// first, and inside a group the manual order wins over the name.
func TestGroupedOrderUsesManualThenName(t *testing.T) {
	m := testModel()
	m.palette = colors.DefaultPalette()
	m.order = []model.GroupOrder{{Group: "green", Items: []model.OrderedItem{
		{Host: "node1", Name: "zeta"},
	}}}
	m.fleet = []model.Host{{Name: "node1", LastSeen: time.Now(), Sessions: []model.Session{
		{Name: "plain", Host: "node1", Color: ""},
		{Name: "beta", Host: "node1", Color: "green"},
		{Name: "alpha", Host: "node1", Color: "green"},
		{Name: "zeta", Host: "node1", Color: "green"},
		{Name: "red1", Host: "node1", Color: "red"},
	}}}
	m.buildRows()
	var got []string
	for _, r := range m.rows {
		got = append(got, r.Name)
	}
	// colors in palette order first (red before green), then the uncolored
	// group last; inside green the hand-placed zeta leads, the rest follow
	// alphabetically.
	want := []string{"red1", "zeta", "alpha", "beta", "plain"}
	if len(got) != len(want) {
		t.Fatalf("row count %d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("grouped order = %v, want %v", got, want)
		}
	}
}

// The flat list sorts by activity and leaves the color as a leading dot rather
// than a group heading.
func TestFlatListSortsAndDropsColorHeadings(t *testing.T) {
	m := testModel()
	m.mode = viewFlat
	now := time.Now()
	m.fleet = []model.Host{{Name: "node1", LastSeen: now, Sessions: []model.Session{
		{Name: "old", Host: "node1", Color: "green", Activity: now.Add(-time.Hour).Unix()},
		{Name: "new", Host: "node1", Color: "red", Activity: now.Unix()},
	}}}
	m.buildRows()
	m.sort = 2 // activity, newest first
	m.applyFilterSort()
	if m.rows[0].Name != "new" {
		t.Fatalf("flat sort put %q first, want the most recent", m.rows[0].Name)
	}
	m.width, m.height = 140, 40
	view := m.viewList()
	if containsStr(view, "1 session") {
		t.Fatal("flat list rendered a color group heading")
	}
}

// Switching back to the colors view re-sorts by the palette, so the same model
// is never left in a half-sorted state.
func TestViewToggleKeepsBothOrders(t *testing.T) {
	m := testModel()
	m.fleet = []model.Host{{Name: "node1", LastSeen: time.Now(), Sessions: []model.Session{
		{Name: "zulu", Host: "node1", Color: ""},
		{Name: "alpha", Host: "node1", Color: "blue"},
	}}}
	m.mode = viewFlat
	m.buildRows()
	m.sort = 4 // by name: alpha, zulu
	if m.rows[0].Name != "alpha" {
		t.Fatalf("name sort wrong: %q first", m.rows[0].Name)
	}
	m.mode = viewColors
	m.applyFilterSort()
	if m.rows[0].Name != "alpha" {
		t.Fatalf("colors view should lead with the colored group, got %q", m.rows[0].Name)
	}
	if m.rows[1].Name != "zulu" {
		t.Fatalf("uncolored group should come last, got %q second", m.rows[1].Name)
	}
}

// `n` on a colored row starts the new session in that color.
func TestNewInheritsCursorColor(t *testing.T) {
	m := testModel()
	if len(m.rows) == 0 {
		t.Fatal("no rows to stand on")
	}
	m.rows[0].def = colors.For("x", "purple")
	nm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	got, ok := nm.(Model)
	if !ok {
		t.Fatalf("Update returned %T, want tui.Model", nm)
	}
	if !got.hostPick {
		t.Fatal("n did not open the host picker")
	}
	if got.inputColor != "purple" {
		t.Fatalf("new session color = %q, want purple", got.inputColor)
	}
}

// The palette manager indexes colors only — uncolored is not renamable.
func TestPaletteManagerExcludesUncolored(t *testing.T) {
	m := testModel()
	for _, k := range m.palKeys() {
		if k == "" {
			t.Fatal("palette manager listed the uncolored group")
		}
	}
	if len(m.palKeys()) != len(colors.Palette) {
		t.Fatalf("palette manager lists %d entries, want %d", len(m.palKeys()), len(colors.Palette))
	}
}

// A rename changes the label only; the key every session stores is untouched.
func TestColorLabelRenameKeepsKey(t *testing.T) {
	m := testModel()
	m.palette = colors.DefaultPalette()
	for i, e := range m.palette {
		if e.Name == "red" {
			m.palette[i].Label = "urgent"
		}
	}
	if got := m.colorLabel("red"); got != "urgent" {
		t.Fatalf("label = %q, want urgent", got)
	}
	if _, ok := colors.ByName("red"); !ok {
		t.Fatal("renaming changed the color key")
	}
	if got := m.colorLabel(""); got != "no color" {
		t.Fatalf("uncolored label = %q", got)
	}
}

func TestSingleHostTabDropsHostColumn(t *testing.T) {
	m := testModel()
	m.width, m.height = 140, 40
	m.setTab("node1")
	view := m.viewList()
	if !containsStr(view, "SESSION") {
		t.Fatal("view missing the session header")
	}
	// The header line on a single-host tab must not carry HOST.
	for _, line := range splitLines(view) {
		if containsStr(line, "SESSION") && containsStr(line, "HOST") {
			t.Fatal("single-host tab still renders the HOST column")
		}
	}
}

func TestNoWindowColumn(t *testing.T) {
	m := testModel()
	m.width, m.height = 140, 40
	for _, tab := range []string{allTab, "node1"} {
		m.setTab(tab)
		for _, line := range splitLines(m.viewList()) {
			// The header and the rows must not carry a window count. "W" as a
			// standalone header cell is what we removed; the substring check
			// is scoped to the header line to avoid matching session names.
			if containsStr(line, "ATT") && containsStr(line, "W ") {
				t.Fatalf("window column still in the header: %q", line)
			}
		}
	}
}

func TestTabBarShowsCounts(t *testing.T) {
	m := testModel()
	bar := m.tabBar()
	for _, want := range []string{"all 3", "node1 2", "web 1"} {
		if !containsStr(bar, want) {
			t.Fatalf("tab bar missing %q in %q", want, bar)
		}
	}
}

func containsStr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func splitLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	out = append(out, cur)
	return out
}

// openGroupCmd is the "open a whole color" key: every session in the group
// becomes a window in the tmux session dtc is running in. This pins the two
// things that silently break it — the TMUX clearing that keeps the pane's
// nested attach alive, and the anchor chain that keeps the tabs in listed order.
func TestOpenGroupOpensEachMemberInOrder(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")

	m := testModel()
	m.fleet = []model.Host{{Name: "node1", LastSeen: time.Now(), Sessions: []model.Session{
		{Name: "alpha", Host: "node1", Color: "green"},
		{Name: "beta", Host: "node1", Color: "green"},
		{Name: "solo", Host: "node1", Color: "red"},
	}}}
	m.buildRows()

	cmd := m.openGroupCmd("green")
	if cmd == nil {
		t.Fatal("no command for a non-empty group")
	}
	msg, ok := cmd().(actionMsg)
	if !ok {
		t.Fatalf("expected an actionMsg, got %T", msg)
	}
	if msg.err != nil {
		t.Fatalf("unexpected error: %v", msg.err)
	}
	if !strings.Contains(msg.note, "2") {
		t.Errorf("note should report both sessions: %q", msg.note)
	}

	got := recorded(t, log)
	// Both windows are created on the socket dtc is running on, and both clear
	// TMUX for their pane — without either, the window dies as it opens.
	if n := strings.Count(got, "-S\n/tmp/probe.sock\n"); n != 2 {
		t.Errorf("expected 2 socket-scoped windows, saw %d:\n%s", n, got)
	}
	if n := strings.Count(got, "env -u TMUX tmux new-session -A -s "); n != 2 {
		t.Errorf("expected 2 TMUX-clearing attaches, saw %d:\n%s", n, got)
	}
	// The first anchors to the session, the second to the first window, so the
	// tabs come out alpha then beta rather than reversed.
	if !strings.Contains(got, "-a\n-t\nuitest\n") {
		t.Errorf("first window should anchor to the session:\n%s", got)
	}
	if !strings.Contains(got, "-a\n-t\n@1\n") {
		t.Errorf("second window should anchor to the first window:\n%s", got)
	}
	// The session outside the group is left alone.
	if strings.Contains(got, "solo") {
		t.Errorf("session outside the group was opened:\n%s", got)
	}
}

// A group on another machine still opens one window per session, as an ssh
// command: that session has no local tmux to attach to.
func TestOpenGroupShellsOutForRemoteHosts(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")

	m := testModel()
	m.fleet = []model.Host{{Name: "web", LastSeen: time.Now(), Sessions: []model.Session{
		{Name: "gamma", Host: "web", Color: "green"},
	}}}
	m.buildRows()

	msg := m.openGroupCmd("green")().(actionMsg)
	if msg.err != nil {
		t.Fatalf("unexpected error: %v", msg.err)
	}
	if !strings.Contains(msg.note, "gamma") && !strings.Contains(msg.note, "1") {
		t.Errorf("note should report the opened session: %q", msg.note)
	}
	got := recorded(t, log)
	// The remote attach runs dtc's own reconnect loop (`__attach-loop`), so a
	// dropped link re-attaches instead of leaving a dead pane. The loop's argv
	// carries the host and the session.
	if !strings.Contains(got, "__attach-loop web gamma") {
		t.Fatalf("remote member not opened through the attach loop:\n%s", got)
	}
	// A foreign command carries no Env, so nothing may clear TMUX for it.
	if strings.Contains(got, "env -u TMUX") {
		t.Errorf("remote window should not be wrapped:\n%s", got)
	}
}

// Outside tmux there is no window to open into; say so rather than do nothing.
func TestOpenGroupOutsideTmuxExplainsItself(t *testing.T) {
	fakeTmux(t)
	t.Setenv("TMUX", "")

	m := testModel()
	msg := m.openGroupCmd("")().(actionMsg)
	if msg.err == nil || !strings.Contains(msg.err.Error(), "tmux") {
		t.Fatalf("want a message about needing tmux, got %v", msg.err)
	}
}

// The tabs open in the order the group is listed — including a manual order.
// Opening a color should read down the list you are looking at, not the raw
// order the hub happened to return.
func TestOpenGroupFollowsTheManualGroupOrder(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")

	m := testModel()
	m.fleet = []model.Host{{Name: "node1", LastSeen: time.Now(), Sessions: []model.Session{
		{Name: "alpha", Host: "node1", Color: "green"},
		{Name: "beta", Host: "node1", Color: "green"},
	}}}
	// beta was dragged above alpha.
	m.order = []model.GroupOrder{{Group: "green", Items: []model.OrderedItem{
		{Host: "node1", Name: "beta"},
		{Host: "node1", Name: "alpha"},
	}}}
	m.buildRows()

	// The view shows beta first...
	if m.rows[0].Name != "beta" {
		t.Fatalf("view order not manual: %s first", m.rows[0].Name)
	}
	if msg := m.openGroupCmd("green")().(actionMsg); msg.err != nil {
		t.Fatal(msg.err)
	}
	// ...and so do the windows.
	got := recorded(t, log)
	betaAt := strings.Index(got, "-s beta")
	alphaAt := strings.Index(got, "-s alpha")
	if betaAt < 0 || alphaAt < 0 {
		t.Fatalf("both members should open:\n%s", got)
	}
	if betaAt > alphaAt {
		t.Errorf("windows opened in hub order, not the listed order:\n%s", got)
	}
}

// The preview must appear the moment the key lands, not after a capture
// round-trip — a remote capture can block for an 8s ssh timeout. Opening shows
// the heartbeat snippet (or a cached capture) synchronously, and the live
// capture only ever replaces it.
func TestPreviewOpensInstantlyFromCachedContent(t *testing.T) {
	m := sized(testModel())
	m.cap = map[string]string{}

	m2, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRight})
	got := m2.(Model)
	if got.view != 1 {
		t.Fatalf("right arrow left the list (view=%d), want the preview", got.view)
	}
	if cmd == nil {
		t.Fatal("opening the preview started no live capture")
	}
	if body := got.vp.View(); strings.TrimSpace(body) == "" {
		t.Error("preview opened empty, so nothing is on screen until the capture returns")
	}
	// A second open must not be a downgrade: the full capture is what shows.
	got.cap[got.vpRow.key()] = "FULL CAPTURE LINE"
	left, _ := got.Update(tea.KeyMsg{Type: tea.KeyLeft})
	got2 := left.(Model)
	if got2.view != 0 {
		t.Fatalf("left arrow did not return to the list (view=%d)", got2.view)
	}
	got3, _ := got2.Update(tea.KeyMsg{Type: tea.KeyRight})
	if body := got3.(Model).vp.View(); !strings.Contains(body, "FULL CAPTURE LINE") {
		t.Errorf("re-opening did not use the cached capture, got %q", body)
	}
}

// p and esc still work, left arrow is new, and no other key may close it.
func TestPreviewClosesOnLeftEscP(t *testing.T) {
	for _, k := range []tea.KeyMsg{
		{Type: tea.KeyLeft}, {Type: tea.KeyEsc}, {Type: tea.KeyRunes, Runes: []rune("p")},
	} {
		m := sized(testModel())
		m.cap = map[string]string{}
		opened, _ := m.Update(tea.KeyMsg{Type: tea.KeyRight})
		closed, _ := opened.(Model).Update(k)
		if got := closed.(Model).view; got != 0 {
			t.Errorf("%q did not close the preview (view=%d)", k.String(), got)
		}
	}
	m := sized(testModel())
	m.cap = map[string]string{}
	opened, _ := m.Update(tea.KeyMsg{Type: tea.KeyRight})
	scrolled, _ := opened.(Model).Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	if got := scrolled.(Model).view; got != 1 {
		t.Errorf("j closed the preview (view=%d) — it must scroll", got)
	}
}

// The live capture arrives after the cached frame is already on screen. Landing
// at the newest line is the whole point of the preview, so the reader must stay
// at the bottom across the swap.
func TestLiveCaptureKeepsTheReaderAtTheBottom(t *testing.T) {
	m := sized(testModel())
	m.cap = map[string]string{}
	opened, _ := m.Update(tea.KeyMsg{Type: tea.KeyRight})
	got := opened.(Model)
	if !got.vp.AtBottom() {
		t.Fatal("preview did not open at the bottom")
	}
	long := strings.Repeat("line\n", 500)
	swapped, _ := got.Update(previewMsg{key: got.vpRow.key(), content: long})
	got = swapped.(Model)
	if !got.vp.AtBottom() {
		t.Error("the live capture scrolled the reader away from the newest line")
	}
	if got.cap[got.vpRow.key()] != long {
		t.Error("the capture was not cached, so re-opening would be a downgrade")
	}
}

// A capture that fails after the cached frame is showing must not yank the user
// back to the list they did not ask to leave.
func TestFailedLiveCaptureKeepsTheCachedFrame(t *testing.T) {
	m := sized(testModel())
	m.cap = map[string]string{}
	opened, _ := m.Update(tea.KeyMsg{Type: tea.KeyRight})
	got := opened.(Model)
	after, _ := got.Update(previewMsg{key: got.vpRow.key(), err: os.ErrDeadlineExceeded})
	got = after.(Model)
	if got.view != 1 {
		t.Errorf("a failed capture dropped out of the preview (view=%d)", got.view)
	}
	if got.vp.View() == "" {
		t.Error("the cached frame was cleared by a failed capture")
	}
}

// The cache is keyed by session and pruned to the live fleet, so it cannot grow
// without bound over a long uptime.
func TestCapturesPruneToTheLiveFleet(t *testing.T) {
	m := testModel()
	m.cap = map[string]string{"node1\x1falpha": "x", "gone\x1fvanish": "y"}
	m.buildRows()
	if _, ok := m.cap["gone\x1fvanish"]; ok {
		t.Error("a capture for a session no longer in the fleet was kept")
	}
	if _, ok := m.cap["node1\x1falpha"]; !ok {
		t.Error("a capture for a live session was pruned")
	}
}

// An empty snippet must still say something rather than render a blank preview.
func TestPreviewSnippetIsNeverBlank(t *testing.T) {
	if got := previewSnippet("   "); strings.TrimSpace(got) == "" {
		t.Error("an empty snippet rendered blank, so the preview would look broken")
	}
	got := previewSnippet("one ⏎ two")
	if !strings.Contains(got, "one") || !strings.Contains(got, "two") || strings.Contains(got, "⏎") {
		t.Errorf("snippet not split into lines: %q", got)
	}
}

// ---- clusters ----

// clusterModel is testModel with two clusters and one unclustered session, the
// shape that exercises grouping: "work" holds two sessions, "notes" one, and
// "solo" belongs to no cluster.
func clusterModel(t *testing.T) *Model {
	t.Helper()
	m := testModel()
	m.fleet = []model.Host{{Name: "node1", LastSeen: time.Now(), Sessions: []model.Session{
		{Name: "alpha", Host: "node1"},
		{Name: "beta", Host: "node1"},
		{Name: "gamma", Host: "node1"},
		{Name: "solo", Host: "node1"},
	}}}
	m.clusters = []model.Cluster{
		{Name: "work", Members: []model.OrderedItem{{Host: "node1", Name: "beta"}, {Host: "node1", Name: "alpha"}}},
		{Name: "notes", Members: []model.OrderedItem{{Host: "node1", Name: "gamma"}}},
	}
	m.rebuildClusters()
	m.buildRows()
	return m
}

// The dashboard opens on the flat list sorted by most recent activity — the
// first thing a returning session answers is "what was I just in". V cycles
// three views and wraps back to it.
func TestViewCyclesThreeModes(t *testing.T) {
	m := New(&config.Config{})
	m.fleet = testModel().fleet
	m.buildRows()
	if m.mode != viewFlat {
		t.Fatalf("default mode = %d, want viewFlat", m.mode)
	}
	if m.sort != 2 {
		t.Fatalf("default sort = %d, want activity", m.sort)
	}
	seen := map[viewMode]bool{m.mode: true}
	for i := 0; i < 2; i++ {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("V")})
		m = next.(Model)
		seen[m.mode] = true
	}
	if len(seen) != 3 {
		t.Fatalf("V visited %d modes, want 3: %+v", len(seen), seen)
	}
	// The third press returns to the start.
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("V")})
	if got := next.(Model); got.mode != viewFlat {
		t.Fatalf("V did not wrap around: mode = %d, want viewFlat", got.mode)
	}
}

// The status line must differ per mode, or the key looks like it did nothing on
// a fleet where every session is uncolored.
func TestViewStatusNamesEachMode(t *testing.T) {
	m := sized(testModel())
	status := func(m Model) string { return m.status }
	first := status(*m)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("V")})
	m2 := next.(Model)
	second := status(m2)
	next, _ = m2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("V")})
	third := status(next.(Model))
	if first == second || second == third || first == third {
		t.Fatalf("mode statuses not distinct: %q / %q / %q", first, second, third)
	}
	if !strings.Contains(third, "cluster") {
		t.Fatalf("the clusters view should say so: %q", third)
	}
}

// The cluster view groups by cluster, clusters in name order, unclustered last.
func TestClusterViewGroupsByCluster(t *testing.T) {
	m := clusterModel(t)
	m.mode = viewClusters
	m.applyFilterSort()

	var order []string
	for _, r := range m.rows {
		order = append(order, r.Name)
	}
	// notes, then work (name order), then the unclustered solo. Inside work the
	// STORED order (beta, alpha) wins over the name sort.
	want := []string{"gamma", "beta", "alpha", "solo"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("cluster view order = %v, want %v", order, want)
	}
}

// The stored member order is the window layout, so the view must not re-sort it
// alphabetically — that would misrepresent the tabs.
func TestClusterViewUsesStoredMemberOrder(t *testing.T) {
	m := clusterModel(t)
	m.mode = viewClusters
	m.applyFilterSort()
	// beta is stored first even though "alpha" sorts ahead of it.
	if m.rows[1].Name != "beta" || m.rows[2].Name != "alpha" {
		t.Fatalf("stored order not honoured: %s then %s", m.rows[1].Name, m.rows[2].Name)
	}
}

// Cluster headings belong to the cluster view only.
func TestClusterHeadingsAbsentInOtherViews(t *testing.T) {
	m := clusterModel(t)
	for _, mode := range []viewMode{viewColors, viewFlat} {
		m.mode = mode
		m.applyFilterSort()
		if got := sized(m).View(); strings.Contains(got, "no cluster") && mode == viewFlat {
			t.Error("flat list should not render cluster headings")
		}
	}
}

// mirrorTarget only answers from the cluster view: anywhere else the key would
// have to guess which cluster you meant.
func TestMirrorTargetOnlyFromClusterView(t *testing.T) {
	m := clusterModel(t)
	m.mode = viewColors
	if got := m.mirrorTarget(); got != "" {
		t.Fatalf("mirrorTarget outside the cluster view = %q, want \"\"", got)
	}
	if !strings.Contains(m.status, "clusters view") {
		t.Errorf("status should point at the clusters view: %q", m.status)
	}
	m.mode = viewClusters
	m.applyFilterSort()
	// Cursor sits on the first row: gamma, in "notes".
	if got := m.mirrorTarget(); got != "notes" {
		t.Fatalf("mirrorTarget = %q, want notes", got)
	}
}

// mirrorCmd replays the cluster in STORED order, not the order the view sorts by.
func TestMirrorOpensMembersInStoredOrder(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")

	m := clusterModel(t)
	m.mode = viewClusters
	m.applyFilterSort()

	msg := m.mirrorCmd("work")().(actionMsg)
	if msg.err != nil {
		t.Fatalf("unexpected error: %v", msg.err)
	}
	got := recorded(t, log)
	betaAt := strings.Index(got, "-s beta")
	alphaAt := strings.Index(got, "-s alpha")
	if betaAt < 0 || alphaAt < 0 {
		t.Fatalf("both members should open:\n%s", got)
	}
	if betaAt > alphaAt {
		t.Errorf("mirror did not follow the stored order:\n%s", got)
	}
	if !strings.Contains(msg.note, "work") {
		t.Errorf("note should name the cluster: %q", msg.note)
	}
}

// A member whose host has no ssh route is reported, and the rest still open.
func TestMirrorReportsUnknownHostButOpensTheRest(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")

	m := clusterModel(t)
	// gamma moves to a machine with no ssh route in cfg.
	m.clusters = []model.Cluster{{Name: "mixed", Members: []model.OrderedItem{
		{Host: "node1", Name: "alpha"},
		{Host: "nowhere", Name: "gamma"},
	}}}
	m.rebuildClusters()
	m.buildRows()
	m.mode = viewClusters
	m.applyFilterSort()

	msg := m.mirrorCmd("mixed")().(actionMsg)
	if msg.err != nil {
		t.Fatalf("a partial success should not be an error: %v", msg.err)
	}
	if !strings.Contains(msg.note, "some failed") {
		t.Errorf("note should flag the loss: %q", msg.note)
	}
	if got := recorded(t, log); !strings.Contains(got, "-s alpha") {
		t.Errorf("the reachable member should still open:\n%s", got)
	}
}

// Outside tmux there is no window to mirror into; say so.
func TestMirrorRefusesOutsideTmux(t *testing.T) {
	fakeTmux(t)
	t.Setenv("TMUX", "")

	m := clusterModel(t)
	msg := m.mirrorCmd("work")().(actionMsg)
	if msg.err == nil || !strings.Contains(msg.err.Error(), "tmux") {
		t.Fatalf("want a message about needing tmux, got %v", msg.err)
	}
}

// Opening a group also records it as a cluster — the layout becomes replayable
// without a second keystroke.
func TestOpenGroupRecordsTheCluster(t *testing.T) {
	fakeTmux(t)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")

	var putBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/clusters") {
			b, _ := io.ReadAll(r.Body)
			putBody = string(b)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	m := testModel()
	m.cfg.HubURL = srv.URL
	m.fleet = []model.Host{{Name: "node1", LastSeen: time.Now(), Sessions: []model.Session{
		{Name: "alpha", Host: "node1", Color: "green"},
		{Name: "beta", Host: "node1", Color: "green"},
	}}}
	m.buildRows()

	msg := m.openGroupCmd("green")().(actionMsg)
	if msg.err != nil {
		t.Fatalf("unexpected error: %v", msg.err)
	}
	if !strings.Contains(msg.note, "recorded") {
		t.Errorf("note should say the cluster was recorded: %q", msg.note)
	}
	if !strings.Contains(putBody, `"name":"green"`) {
		t.Fatalf("cluster not named after the color: %s", putBody)
	}
	if !strings.Contains(putBody, `"name":"alpha"`) || !strings.Contains(putBody, `"name":"beta"`) {
		t.Fatalf("both members should be recorded: %s", putBody)
	}
}

// rawCSI is a defined byte-slice type standing in for bubbletea's unexported
// unknownCSISequenceMsg: the Ctrl+Enter handler checks by kind and bytes, so a
// local byte-slice type exercises the same path.
type rawCSI []byte

func TestIsCtrlEnterMatchesTheCSIuSequence(t *testing.T) {
	if !isCtrlEnter(rawCSI("\x1b[13;5u")) {
		t.Fatal("CSI-u Ctrl+Enter was not recognised")
	}
	for _, other := range []tea.Msg{
		tea.KeyMsg{Type: tea.KeyEnter},
		rawCSI("\x1b[13;2u"), // Shift+Enter
		rawCSI("\x1b[A"),
		"not a sequence",
		nil,
	} {
		if isCtrlEnter(other) {
			t.Errorf("misidentified %v as Ctrl+Enter", other)
		}
	}
}

func TestCtrlEnterOpensSelectedSessionInANewTabToTheRight(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")
	clearGhosttyEnv(t)

	m := testModel()
	// Cursor on alpha (first row), then Ctrl+Enter in the list view.
	next, cmd := m.Update(rawCSI("\x1b[13;5u"))
	if cmd == nil {
		t.Fatal("Ctrl+Enter produced no command")
	}
	msg, ok := cmd().(actionMsg)
	if !ok {
		t.Fatalf("expected an actionMsg, got %T", msg)
	}
	if msg.err != nil {
		t.Fatalf("unexpected error: %v", msg.err)
	}
	if !strings.Contains(msg.note, "alpha") {
		t.Errorf("note should name the opened session: %q", msg.note)
	}
	_ = next
	got := recorded(t, log)
	// Opens exactly one window, anchored right after dtc's own window (@7 from
	// the fake), on the socket dtc is running on, with TMUX cleared for the pane.
	if n := strings.Count(got, "new-window"); n != 1 {
		t.Errorf("expected one new window, saw %d:\n%s", n, got)
	}
	if !strings.Contains(got, "-a\n-t\n@7\n") {
		t.Errorf("window should anchor right after the current window @7:\n%s", got)
	}
	if !strings.Contains(got, "env -u TMUX tmux new-session -A -s alpha") {
		t.Errorf("should attach to alpha with TMUX cleared:\n%s", got)
	}
	if strings.Contains(got, "beta") || strings.Contains(got, "gamma") {
		t.Errorf("only the selected session should open:\n%s", got)
	}
}

func TestCtrlEnterOutsideTmuxExplainsItself(t *testing.T) {
	fakeTmux(t)
	t.Setenv("TMUX", "")
	clearGhosttyEnv(t)

	_, cmd := testModel().Update(rawCSI("\x1b[13;5u"))
	if cmd == nil {
		t.Fatal("Ctrl+Enter produced no command")
	}
	msg, ok := cmd().(actionMsg)
	if !ok {
		t.Fatalf("expected an actionMsg, got %T", msg)
	}
	if msg.err == nil || !strings.Contains(msg.err.Error(), "tmux") {
		t.Fatalf("want a message about needing tmux, got %v", msg.err)
	}
}

// On a bare Ghostty surface Ctrl+Enter must open a REAL Ghostty tab — not a
// tmux window, and not an error for "not inside tmux". The tab runs
// `dtc attach <name> --host <host>` so it lands on the right session even when
// the hub is unreachable, and a shell keeps it open after detaching.
func TestCtrlEnterOnBareGhosttyOpensARealGhosttyTab(t *testing.T) {
	fakeTmux(t)
	t.Setenv("TMUX", "")
	t.Setenv("TERM_PROGRAM", "ghostty")
	t.Setenv("GHOSTTY_RESOURCES_DIR", "/usr/share/ghostty")
	t.Setenv("GHOSTTY_SURFACE_ID", "0x5b6092225cbce8f7")
	t.Setenv("DISPLAY", ":0")
	argvFile, envFile := fakeGhosttyCLI(t, "Available actions:\n  +new-tab\n")

	m := testModel()
	_, cmd := m.Update(rawCSI("\x1b[27;5;13~")) // Ghostty's legacy Ctrl+Enter
	if cmd == nil {
		t.Fatal("Ctrl+Enter produced no command")
	}
	msg, ok := cmd().(actionMsg)
	if !ok {
		t.Fatalf("expected an actionMsg, got %T", msg)
	}
	if msg.err != nil {
		t.Fatalf("unexpected error: %v", msg.err)
	}
	if !strings.Contains(msg.note, "alpha") || !strings.Contains(msg.note, "Ghostty tab") {
		t.Errorf("note should say a Ghostty tab opened: %q", msg.note)
	}
	argv := strings.Split(strings.TrimRight(string(mustReadFile(t, argvFile)), "\n"), "\n")
	joined := strings.Join(argv, " ")
	for _, want := range []string{
		"+new-tab",
		"--surface-id=0x5b6092225cbce8f7",
		"-e bash -lc",
		"dtc attach alpha --host node1; exec bash",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("ghostty argv missing %q:\n%s", want, joined)
		}
	}
	env := string(mustReadFile(t, envFile))
	if !strings.Contains(env, "GHOSTTY_SURFACE_ID=0x5b6092225cbce8f7") || !strings.Contains(env, "DISPLAY=:0") {
		t.Errorf("ghostty CLI env should carry the surface's variables:\n%s", env)
	}
}

// Inside tmux under Ghostty, the pane's own env is tmux's (TERM_PROGRAM=tmux):
// the Ghostty identity must come from the tmux CLIENT process, and the tab must
// target THAT client's surface — the stale GHOSTTY_SURFACE_ID the tmux server
// inherited belongs to whatever window happened to start it.
func TestCtrlEnterInsideTmuxUnderGhosttyUsesTheClientsSurface(t *testing.T) {
	log := fakeTmux(t)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")
	t.Setenv("TERM_PROGRAM", "tmux")
	t.Setenv("GHOSTTY_RESOURCES_DIR", "")
	t.Setenv("GHOSTTY_SURFACE_ID", "0xdeadbeefdeadbeef") // stale, inherited from the tmux server
	argvFile, envFile := fakeGhosttyCLI(t, "Available actions:\n  +new-tab\n")

	pid := ghosttyClient(t, "0x1111222233334444")
	fakeClient(t, log, pid, 100)

	m := testModel()
	_, cmd := m.Update(rawCSI("\x1b[13;5u"))
	if cmd == nil {
		t.Fatal("Ctrl+Enter produced no command")
	}
	msg, ok := cmd().(actionMsg)
	if !ok {
		t.Fatalf("expected an actionMsg, got %T", msg)
	}
	if msg.err != nil {
		t.Fatalf("unexpected error: %v", msg.err)
	}
	argv := strings.Join(strings.Split(strings.TrimRight(string(mustReadFile(t, argvFile)), "\n"), "\n"), " ")
	if !strings.Contains(argv, "--surface-id=0x1111222233334444") {
		t.Errorf("tab must target the tmux client's surface, got:\n%s", argv)
	}
	if strings.Contains(argv, "0xdeadbeefdeadbeef") {
		t.Errorf("stale server surface id leaked into argv:\n%s", argv)
	}
	env := string(mustReadFile(t, envFile))
	if !strings.Contains(env, "GHOSTTY_SURFACE_ID=0x1111222233334444") {
		t.Errorf("env should carry the client's surface id:\n%s", env)
	}
	if strings.Count(env, "GHOSTTY_SURFACE_ID=") != 1 {
		t.Errorf("surface id appears more than once:\n%s", env)
	}
	// tmux may legitimately never have been called; only a call that opened a
	// window would be a bug here.
	if got, err := os.ReadFile(log); err == nil && strings.Contains(string(got), "new-window") {
		t.Errorf("a tmux window must not be opened in addition to the Ghostty tab:\n%s", got)
	}
}

// A Ghostty that has no +new-tab (1.3.x) still gets a new terminal window
// running the attach command — never a hidden tmux window.
func TestCtrlEnterOnGhostty13OpensAWindow(t *testing.T) {
	fakeTmux(t)
	t.Setenv("TMUX", "")
	t.Setenv("TERM_PROGRAM", "ghostty")
	t.Setenv("GHOSTTY_RESOURCES_DIR", "/usr/share/ghostty")
	argvFile, _ := fakeGhosttyCLI(t, "Available actions:\n  +new-window\n")

	m := testModel()
	_, cmd := m.Update(rawCSI("\x1b[27;5;13~"))
	if cmd == nil {
		t.Fatal("Ctrl+Enter produced no command")
	}
	msg, ok := cmd().(actionMsg)
	if !ok {
		t.Fatalf("expected an actionMsg, got %T", msg)
	}
	if msg.err != nil {
		t.Fatalf("unexpected error: %v", msg.err)
	}
	if !strings.Contains(msg.note, "Ghostty window") {
		t.Errorf("note should say a Ghostty window opened: %q", msg.note)
	}
	argv := strings.Split(strings.TrimRight(string(mustReadFile(t, argvFile)), "\n"), "\n")
	if len(argv) == 0 || argv[0] != "+new-window" {
		t.Fatalf("argv = %v, want +new-window first", argv)
	}
	for _, a := range argv {
		if strings.HasPrefix(a, "--surface-id") {
			t.Errorf("+new-window does not take --surface-id: %v", argv)
		}
	}
}

// Inside tmux, a Ghostty host whose CLI is not on PATH (macOS without the
// symlink, a stripped container) must not dead-end: the tmux window still opens.
func TestCtrlEnterInsideTmuxWithoutGhosttyCLIFallsBackToATmuxWindow(t *testing.T) {
	log := fakeTmux(t)
	ghostty.ResetProbe()
	t.Cleanup(ghostty.ResetProbe)
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")
	t.Setenv("TERM_PROGRAM", "tmux")
	t.Setenv("GHOSTTY_SURFACE_ID", "0xdeadbeefdeadbeef") // stale, inherited from the tmux server

	pid := ghosttyClient(t, "0x1111222233334444")
	fakeClient(t, log, pid, 100)
	// Only the fake tmux on PATH: ghostty cannot be found.
	t.Setenv("PATH", filepath.Dir(log))

	m := testModel()
	_, cmd := m.Update(rawCSI("\x1b[13;5u"))
	if cmd == nil {
		t.Fatal("Ctrl+Enter produced no command")
	}
	msg, ok := cmd().(actionMsg)
	if !ok {
		t.Fatalf("expected an actionMsg, got %T", msg)
	}
	if msg.err != nil {
		t.Fatalf("expected the tmux fallback, got error: %v", msg.err)
	}
	if !strings.Contains(msg.note, "opened alpha in a new tab") {
		t.Errorf("note = %q, want the tmux-window note", msg.note)
	}
	if got := recorded(t, log); !strings.Contains(got, "new-window") {
		t.Errorf("tmux should have opened a window, got:\n%s", got)
	}
}

// On a bare Ghostty surface with no ghostty CLI there is nothing to fall back
// to — the error must say exactly that instead of the generic tmux message.
func TestCtrlEnterOnBareGhosttyWithoutCLIExplainsItself(t *testing.T) {
	ghostty.ResetProbe()
	t.Cleanup(ghostty.ResetProbe)
	t.Setenv("TMUX", "")
	t.Setenv("TERM_PROGRAM", "ghostty")
	t.Setenv("GHOSTTY_RESOURCES_DIR", "/usr/share/ghostty")
	t.Setenv("PATH", t.TempDir())

	m := testModel()
	_, cmd := m.Update(rawCSI("\x1b[27;5;13~"))
	if cmd == nil {
		t.Fatal("Ctrl+Enter produced no command")
	}
	msg, ok := cmd().(actionMsg)
	if !ok {
		t.Fatalf("expected an actionMsg, got %T", msg)
	}
	if msg.err == nil || !strings.Contains(msg.err.Error(), "ghostty CLI not on PATH") {
		t.Errorf("err = %v, want the ghostty-CLI-not-on-PATH message", msg.err)
	}
}

// The flat list anchors the cursor to its ROW across refreshes: a session
// opened with Ctrl+Enter floats to the top of the activity sort once its
// attach lands, everything below shifts up one line, and standing on the same
// line means the next Ctrl+Enter opens the next session down the list. The
// cursor does NOT chase the opened session to the top.
func TestFlatListKeepsTheCursorRowAcrossRefreshes(t *testing.T) {
	m := testModel()
	m.mode = viewFlat
	m.sort = 2 // activity, newest first
	m.buildRows()
	if len(m.rows) != 3 || m.rows[0].Name != "alpha" {
		t.Fatalf("unexpected rows: %v", m.rows)
	}
	m.cur = 1 // standing on beta

	// A refresh where beta was just attached, so it floats to the top.
	now := time.Now()
	m.loadFleet(&model.FleetResponse{Host: []model.Host{
		{Name: "node1", LastSeen: now, Sessions: []model.Session{
			{Name: "beta", Host: "node1", Activity: now.Unix() + 500},
			{Name: "alpha", Host: "node1", Activity: now.Unix() + 300},
		}},
		{Name: "web", LastSeen: now, Sessions: []model.Session{
			{Name: "gamma", Host: "web", Activity: now.Unix() + 100},
		}},
	}})
	if m.cur != 1 {
		t.Fatalf("cursor moved to row %d, want to stay on 1", m.cur)
	}
	if got := m.rows[m.cur].Name; got != "alpha" {
		t.Fatalf("row 1 now holds %q, want alpha (shifted down by beta floating up)", got)
	}

	// Shrinking fleets clamp instead of panicking.
	m.loadFleet(&model.FleetResponse{Host: []model.Host{
		{Name: "node1", LastSeen: now, Sessions: []model.Session{
			{Name: "beta", Host: "node1", Activity: now.Unix() + 500},
		}},
	}})
	if m.cur != 0 {
		t.Fatalf("cursor = %d, want clamped to 0", m.cur)
	}
}

// A deliberate keep still follows its session (a rename must not leave you on
// a stranger), even against the flat view's row anchoring.
func TestKeepStillFollowsTheSession(t *testing.T) {
	m := testModel()
	m.mode = viewFlat
	m.sort = 2
	m.buildRows()
	m.cur = 1
	m.pinCursor = "web\x1fgamma" // as rename/color actions set

	now := time.Now()
	m.loadFleet(&model.FleetResponse{Host: []model.Host{
		{Name: "node1", LastSeen: now, Sessions: []model.Session{
			{Name: "alpha", Host: "node1", Activity: now.Unix() + 300},
			{Name: "beta", Host: "node1", Activity: now.Unix() + 200},
		}},
		{Name: "web", LastSeen: now, Sessions: []model.Session{
			{Name: "gamma", Host: "web", Activity: now.Unix() + 100},
		}},
	}})
	if m.rows[m.cur].Name != "gamma" {
		t.Fatalf("cursor followed %q, want gamma", m.rows[m.cur].Name)
	}
}

// Colors view keeps FOLLOWING THE SESSION across refreshes: its order only
// changes when someone reorders (fleet-wide), and a reorder from another
// machine must not land the selection on a stranger — unlike the flat view,
// which anchors to the row.
func TestColorsViewStillFollowsTheSession(t *testing.T) {
	m := testModel()
	if m.mode != viewColors {
		t.Fatalf("mode = %v, want viewColors", m.mode)
	}
	m.buildRows()
	m.cur = 1 // standing on beta

	// Another machine reordered the uncolored group: beta is now first.
	m.loadFleet(&model.FleetResponse{
		Host: m.fleet,
		Order: []model.GroupOrder{{Group: "", Items: []model.OrderedItem{
			{Host: "node1", Name: "beta"},
			{Host: "web", Name: "gamma"},
			{Host: "node1", Name: "alpha"},
		}}},
	})
	if m.rows[m.cur].Name != "beta" {
		t.Fatalf("selection followed %q, want beta at its new position", m.rows[m.cur].Name)
	}
	if m.cur != 0 {
		t.Fatalf("cursor = %d, want 0 (beta moved to the top)", m.cur)
	}
}

// The keyboard request: inside tmux dtc asks for modifyOtherKeys=2; on a bare
// terminal it asks for NOTHING — pushing the Kitty protocol there made Ghostty
// 1.3.1 encode Num Lock into every key and the dashboard stopped moving.
func TestExtendedKeyRequestOnlyInsideTmux(t *testing.T) {
	t.Setenv("TMUX", "/tmp/probe.sock,4242,0")
	if got := extendedKeyEnable(); got != "\x1b[>4;2m" {
		t.Errorf("inside tmux extendedKeyEnable() = %q, want modifyOtherKeys=2", got)
	}
	t.Setenv("TMUX", "")
	if got := extendedKeyEnable(); got != "" {
		t.Errorf("bare terminal must request no extended keys, got %q", got)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Pressing a sort key in the colors view used to set m.sort but leave the
// list untouched, because the colors view order is manual — the key looked
// broken. It must switch to the flat list with that sort applied.
func TestSortKeySwitchesFromColorsViewToFlat(t *testing.T) {
	m := testModel()
	if m.mode != viewColors {
		t.Fatalf("default mode = %v, want viewColors", m.mode)
	}
	now := time.Now()
	m.fleet = []model.Host{{Name: "node1", LastSeen: now, Sessions: []model.Session{
		{Name: "beta", Host: "node1", Color: "red", Activity: now.Add(-time.Hour).Unix()},
		{Name: "alpha", Host: "node1", Color: "red", Activity: now.Unix()},
	}}}
	m.buildRows()

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	got := next.(Model)
	if got.mode != viewFlat {
		t.Fatalf("mode after s = %v, want viewFlat", got.mode)
	}
	if got.sort != 1 {
		t.Fatalf("sort after s = %d, want 1 (host)", got.sort)
	}

	// A numeric key also switches and applies its sort (3 = activity, newest first).
	next, _ = got.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})
	got = next.(Model)
	if got.mode != viewFlat || got.sort != 2 {
		t.Fatalf("after 3: mode=%v sort=%d, want viewFlat / 2", got.mode, got.sort)
	}
	if len(got.rows) != 2 || got.rows[0].Name != "alpha" {
		t.Fatalf("activity sort put %v first, want alpha (newest)", got.rows)
	}

	// V still cycles out of the flat list back to colors.
	next, _ = got.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("V")})
	if next.(Model).mode != viewClusters {
		t.Fatalf("V from flat = %v, want viewClusters", next.(Model).mode)
	}
}
