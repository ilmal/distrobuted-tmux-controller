// dtc — distributed tmux controller.
//
// One binary, three roles:
//
//	dtc          interactive fleet dashboard (TUI)
//	dtc ls       non-interactive fleet table
//	dtc attach   attach (or create) a session on any host
//	dtc agent    heartbeat local tmux state to the hub
//	dtc hub      the central registry server
//	dtc init     write a config template
package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ilmal/distrobuted-tmux-controller/internal/agent"
	"github.com/ilmal/distrobuted-tmux-controller/internal/attach"
	"github.com/ilmal/distrobuted-tmux-controller/internal/client"
	"github.com/ilmal/distrobuted-tmux-controller/internal/colors"
	"github.com/ilmal/distrobuted-tmux-controller/internal/config"
	"github.com/ilmal/distrobuted-tmux-controller/internal/hub"
	"github.com/ilmal/distrobuted-tmux-controller/internal/model"
	"github.com/ilmal/distrobuted-tmux-controller/internal/tmux"
	"github.com/ilmal/distrobuted-tmux-controller/internal/tui"
)

const version = "0.5.0"

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "dtc:", err)
	os.Exit(1)
}

func loadConfig() *config.Config {
	cfg, err := config.Load()
	if err != nil {
		fatal(err)
	}
	return cfg
}

func main() {
	if len(os.Args) < 2 {
		cfg := loadConfig()
		if err := tui.Run(cfg); err != nil {
			fatal(err)
		}
		return
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "tui":
		err = tui.Run(loadConfig())
	case "ls":
		err = cmdLs(args)
	case "attach":
		err = cmdAttach(args)
	case "new":
		err = cmdNew(args)
	case "n":
		// `dtc n [HOST] NAME` — host-first shorthand for new, so creating and
		// landing in a session on another machine is one short command.
		err = cmdNewAlias(args)
	case "mirror":
		err = cmdMirror(args)
	case "clusters":
		err = cmdClusters(args)
	case "kill":
		err = cmdKill(args)
	case "color":
		err = cmdColor(args)
	case "agent":
		err = cmdAgent(args)
	case "hub":
		err = cmdHub(args)
	case "init":
		err = cmdInit()
	case "version", "--version":
		fmt.Println("dtc " + version)
	case "help", "--help", "-h":
		usage()
	case "__attach-loop":
		// Hidden: remote attaches exec this instead of ssh directly, so a
		// dropped link reconnects. Before default: bare `dtc <name>` is sugar
		// for attach, and the loop name would otherwise be a session name.
		err = cmdAttachLoop(args)
	default:
		// `dtc <name>` is sugar for attach
		err = cmdAttach([]string{cmd})
	}
	if err != nil {
		fatal(err)
	}
}

func usage() {
	fmt.Print(`dtc — distributed tmux controller

  dtc                 interactive dashboard (TUI)
  dtc ls              fleet table (non-interactive, --group cluster for clusters)
  dtc NAME            connect to NAME (attach-or-create on its host)
  dtc attach NAME     same, spelled out (--print shows the command, --host H skips the lookup)
  dtc new NAME        create NAME on a host and attach (--host, --detach)
  dtc n [HOST] NAME   same, host-first shorthand: dtc n main test
  dtc mirror NAME     open a cluster's sessions as tabs here
  dtc clusters        list window clusters
  dtc kill NAME       kill session
  dtc color NAME C    set session color (see palette below)
  dtc agent [--once]  heartbeat to the hub (daemon mode: systemd/cron)
  dtc hub             run the registry server
  dtc init            write a config template

names are fleet-wide: a name any machine already has cannot be created again,
so dtc NAME always lands in the same session no matter where you run it.

config: ~/.config/dtc/config.toml (see config.example.toml in the repo)
colors: ` + colorNames() + `
`)
}

func colorNames() string {
	var names []string
	for _, d := range colors.Palette {
		names = append(names, d.Name)
	}
	return strings.Join(names, ", ")
}

// ---- ls ----

func cmdLs(args []string) error {
	cfg := loadConfig()
	sortMode := "color"
	all := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--sort", "-s", "--group", "-g":
			i++
			if i < len(args) {
				sortMode = args[i]
			}
		case "--all":
			all = true
		}
	}
	fr, err := client.FetchFleet(cfg)
	if err != nil {
		return err
	}
	// Cluster membership, by session key, so the cluster column and sort do not
	// need to re-scan the cluster list per row.
	clusterOf := map[string]string{}
	clusterPos := map[string]int{}
	for _, c := range fr.Clusters {
		for i, m := range c.Members {
			k := m.Host + "\x1f" + m.Name
			if _, taken := clusterOf[k]; taken {
				continue
			}
			clusterOf[k] = c.Name
			clusterPos[k] = i + 1
		}
	}
	type r struct {
		model.Session
		def     colors.Def
		cluster string
		cpos    int
	}
	var rows []r
	hidden := 0
	shownHosts := 0
	for _, h := range fr.Host {
		if cfg.IsHidden(h.Name) {
			hidden += len(h.Sessions)
			if !all {
				continue
			}
		}
		shownHosts++
		for _, s := range h.Sessions {
			k := h.Name + "\x1f" + s.Name
			rows = append(rows, r{Session: s, def: colors.For(s.Name, s.Color), cluster: clusterOf[k], cpos: clusterPos[k]})
		}
	}
	less := func(a, b r) bool { return a.Name < b.Name }
	switch sortMode {
	case "host":
		less = func(a, b r) bool { return a.Host < b.Host || a.Host == b.Host && a.Name < b.Name }
	case "activity":
		less = func(a, b r) bool { return a.Activity > b.Activity }
	case "created":
		less = func(a, b r) bool { return a.Created > b.Created }
	case "cluster":
		// Clusters by name, unclustered last, then the stored member order — the
		// order the tabs were opened in, which is what the group means.
		less = func(a, b r) bool {
			an, bn := a.cluster, b.cluster
			if (an == "") != (bn == "") {
				return bn == "" // unclustered last
			}
			if an != bn {
				return an < bn
			}
			if a.cpos != b.cpos {
				return a.cpos < b.cpos
			}
			return a.Name < b.Name
		}
	default:
		pi := func(n string) int {
			for i, d := range colors.Palette {
				if d.Name == n {
					return i
				}
			}
			return len(colors.Palette)
		}
		less = func(a, b r) bool {
			return pi(a.def.Name) < pi(b.def.Name) || a.def.Name == b.def.Name && a.Name < b.Name
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return less(rows[i], rows[j]) })

	now := time.Now()
	// The cluster column only exists in cluster mode: adding it everywhere would
	// re-flow a table people read by column position, and a cluster name means
	// nothing when you did not ask for clusters.
	inClusters := sortMode == "cluster"
	header := "%-2s %-24s %-14s %-3s %-5s %-12s %s\n"
	rowFmt := "%-2s %-24s %-14s %-3s %-5s %-12s %s\n"
	if inClusters {
		header = "%-2s %-24s %-14s %-16s %-3s %-5s %-12s %s\n"
		rowFmt = "%-2s %-24s %-14s %-16s %-3s %-5s %-12s %s\n"
		fmt.Printf(header, "", "SESSION", "HOST", "CLUSTER", "ATT", "ACT", "TAG", "PREVIEW")
	} else {
		fmt.Printf(header, "", "SESSION", "HOST", "ATT", "ACT", "TAG", "PREVIEW")
	}
	for _, rw := range rows {
		// An uncolored dot stays bare — see colors.Def.Dot: colouring it would emit
		// the invalid SGR parameter -1 and put a fake colour in the table.
		dot := rw.def.Dot()
		if rw.def.Colored() {
			dot = "\x1b[38;5;" + strconv.Itoa(rw.def.ANSI) + "m" + dot + "\x1b[0m"
		}
		att := "·"
		if rw.Attached {
			att = "\x1b[32m✓\x1b[0m"
		}
		prev := strings.ReplaceAll(rw.Preview, "\n", " ")
		if inClusters {
			cl := rw.cluster
			if cl == "" {
				cl = "–"
			}
			fmt.Printf(rowFmt,
				dot, trunc(rw.Name, 24), trunc(rw.Host, 14), trunc(cl, 16), att, rel(now.Sub(time.Unix(rw.Activity, 0))), trunc(rw.Tag, 12), prev)
			continue
		}
		fmt.Printf(rowFmt,
			dot, trunc(rw.Name, 24), trunc(rw.Host, 14), att, rel(now.Sub(time.Unix(rw.Activity, 0))), trunc(rw.Tag, 12), prev)
	}
	fmt.Printf("\n%d sessions on %d hosts · hub %s\n", len(rows), shownHosts, cfg.HubURL)
	if inClusters {
		fmt.Printf("(%d clusters — dtc mirror NAME to open one here)\n", len(fr.Clusters))
	}
	if hidden > 0 && !all {
		fmt.Printf("(+%d on hidden hosts — dtc ls --all to show)\n", hidden)
	}
	return nil
}

func trunc(s string, w int) string {
	r := []rune(s)
	if len(r) <= w {
		return s
	}
	return string(r[:w-1]) + "…"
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

// ---- attach / new / kill / color ----

func flagValue(args []string, flag string) (string, bool) {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == flag {
			return args[i+1], true
		}
	}
	return "", false
}

// resolve finds where a named session lives: hub first, local fallback.
// Sessions on hosts marked hidden are ignored (the hub-first path only —
// your own machine is never hidden, so the local fallback always applies).
func resolve(cfg *config.Config, name string) (model.Session, bool) {
	if fr, err := client.FetchFleet(cfg); err == nil {
		var best *model.Session
		for _, h := range fr.Host {
			if cfg.IsHidden(h.Name) {
				continue
			}
			for i := range h.Sessions {
				s := h.Sessions[i]
				if s.Name == name && (best == nil || s.Activity > best.Activity) {
					cp := s
					best = &cp
				}
			}
		}
		if best != nil {
			return *best, true
		}
	}
	if sessions, err := tmux.List(); err == nil {
		for _, s := range sessions {
			if s.Name == name {
				s.Host = cfg.Hostname
				return s, true
			}
		}
	}
	return model.Session{}, false
}

func sshTarget(cfg *config.Config, host string) (string, error) {
	if cfg.IsLocal(host) {
		return "", nil
	}
	alias, ok := cfg.SSHFor(host)
	if !ok || alias == "" {
		return "", fmt.Errorf("no ssh route for host %q in config", host)
	}
	return alias, nil
}

// parseAttachArgs parses `dtc attach`'s flags: NAME, --print and --host H.
// --host skips the fleet lookup, so the command works with the hub down.
func parseAttachArgs(args []string) (name, host string, printOnly bool, err error) {
	var names []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--print":
			printOnly = true
		case "--host":
			if i+1 >= len(args) {
				return "", "", false, fmt.Errorf("usage: dtc attach NAME [--print] [--host H]")
			}
			i++
			host = args[i]
		default:
			names = append(names, args[i])
		}
	}
	if len(names) != 1 {
		return "", "", false, fmt.Errorf("usage: dtc attach NAME [--print] [--host H]")
	}
	return names[0], host, printOnly, nil
}

func cmdAttach(args []string) error {
	name, host, printOnly, err := parseAttachArgs(args)
	if err != nil {
		return err
	}
	cfg := loadConfig()
	var sess model.Session
	var ok bool
	if host != "" {
		sess = model.Session{Name: name, Host: host}
		ok = true
	} else {
		sess, ok = resolve(cfg, name)
	}
	if !ok {
		return fmt.Errorf("session %q not found in fleet (is the agent running?)", name)
	}
	alias, err := sshTarget(cfg, sess.Host)
	if err != nil {
		return err
	}

	title := colors.For(sess.Name, sess.Color).Emoji + " " + sess.Name
	if alias != "" {
		title += " · " + sess.Host
	}
	if printOnly {
		fmt.Println(strings.Join(landInSessionCmd(alias, name).Args, " "))
		return nil
	}
	return landInSession(alias, name, title)
}

// landInSessionCmd builds the attach command for `name` via ssh `alias` ("" =
// local) — what --print shows, and what landInSession execs from a bare
// terminal.
func landInSessionCmd(alias, name string) *exec.Cmd {
	if alias == "" {
		return tmux.AttachCmd(name)
	}
	return attach.AttachExecCmd(alias, name)
}

// cmdAttachLoop is the hidden __attach-loop <alias> <name> subcommand: attach
// with a keepalive, and reconnect when the link drops. It deliberately does
// not load the config — a broken config must never block reconnection.
func cmdAttachLoop(args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: dtc __attach-loop <alias> <name>")
	}
	alias, name := args[0], args[1]
	return attach.RunLoop(attach.LoopConfig{
		Alias: alias,
		Name:  name,
		Attach: func(create bool) *exec.Cmd {
			if create {
				return attach.FirstAttemptCmd(alias, name)
			}
			return attach.ReattachCmd(alias, name)
		},
		ProbeFn: func() attach.ProbeResult { return attach.Probe(alias, name) },
		Sleep:   time.Sleep,
	})
}

// landInSession puts the terminal on `name`, whatever the surroundings.
//
// From a bare terminal it execs the attach, replacing this process. From
// inside tmux a local target must switch-client instead: `new-session -A`
// refuses to run nested ("sessions should be nested with care"), which made
// every dtc attach a silent no-op on machines whose terminal starts tmux for
// every window (laptop). A remote target is still exec'd — over ssh it
// becomes a client of this pane, exactly like a tab opened by `o`; its own
// titles never reach the terminal through tmux, so the tab is named from here.
func landInSession(alias, name, title string) error {
	switch {
	case alias == "" && os.Getenv("TMUX") != "":
		return tmux.SwitchClient(name)
	case os.Getenv("TMUX") != "":
		_ = tmux.RetitleCurrentWindow(title)
	default:
		fmt.Fprintf(os.Stdout, "\x1b]2;%s\x07", title)
	}
	cmd := landInSessionCmd(alias, name)
	return syscall.Exec(cmd.Path, cmd.Args, os.Environ())
}

// attachExec lands the terminal on the session `name` on `host` — used by the
// create paths so `dtc new` connects instead of leaving the session detached.
func attachExec(cfg *config.Config, host, name string) error {
	alias, err := sshTarget(cfg, host)
	if err != nil {
		return err
	}
	title := colors.For(name, "").Emoji + " " + name
	if alias != "" {
		title += " · " + host
	}
	return landInSession(alias, name, title)
}

// createSession makes `name` on `host` without attaching, returning the ssh
// alias it used ("" for local) so the caller can kick the agent. Names are
// fleet-wide: a name any machine already has is refused, so `dtc NAME` always
// lands in the same session no matter where it is run.
func createSession(cfg *config.Config, host, name string) (string, error) {
	if holder, taken := nameInUse(cfg, name); taken {
		return "", fmt.Errorf("name %q already in use on %s — dtc names are fleet-wide (connect to it with: dtc %s)", name, holder, name)
	}
	alias, err := sshTarget(cfg, host)
	if err != nil {
		return "", err
	}
	if alias == "" {
		if err := tmux.NewDetached(name); err != nil {
			return "", err
		}
	} else {
		out, e := attach.SSHCmd(alias, "tmux new-session -d -s "+tmux.Quote(name), false).CombinedOutput()
		if e != nil {
			return "", fmt.Errorf("%v: %s", e, strings.TrimSpace(string(out)))
		}
	}
	kickAgent(cfg, host, alias)
	return alias, nil
}

// nameInUse returns the host holding a fleet session called `name`. An
// unreachable hub is not a reason to refuse creation — the target host's own
// tmux still rejects a same-host duplicate on its own.
func nameInUse(cfg *config.Config, name string) (string, bool) {
	fr, err := client.FetchFleet(cfg)
	if err != nil {
		return "", false
	}
	for _, h := range fr.Host {
		for _, s := range h.Sessions {
			if s.Name == name {
				return h.Name, true
			}
		}
	}
	return "", false
}

func cmdNew(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: dtc new NAME [--host H] [--detach]")
	}
	name := args[0]
	cfg := loadConfig()
	host, _ := flagValue(args, "--host")
	if host == "" {
		host = cfg.Hostname
	}
	if _, err := createSession(cfg, host, name); err != nil {
		return err
	}
	if hasFlag(args, "--detach") {
		fmt.Printf("created %s on %s\n", name, host)
		return nil
	}
	fmt.Printf("created %s on %s\n", name, host)
	return attachExec(cfg, host, name)
}

// cmdNewAlias is `dtc n [HOST] NAME` — host-first shorthand. With one argument
// the host is local; with two, the first names the machine.
func cmdNewAlias(args []string) error {
	detach := hasFlag(args, "--detach")
	var pos []string
	for _, a := range args {
		if a != "--detach" {
			pos = append(pos, a)
		}
	}
	var name, host string
	switch len(pos) {
	case 1:
		name = pos[0]
	case 2:
		host, name = pos[0], pos[1]
	default:
		return fmt.Errorf("usage: dtc n [HOST] NAME [--detach]")
	}
	cfg := loadConfig()
	if host == "" {
		host = cfg.Hostname
	} else if _, err := sshTarget(cfg, host); err != nil {
		return err
	}
	if _, err := createSession(cfg, host, name); err != nil {
		return err
	}
	if detach {
		fmt.Printf("created %s on %s\n", name, host)
		return nil
	}
	fmt.Printf("created %s on %s\n", name, host)
	return attachExec(cfg, host, name)
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func cmdKill(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: dtc kill NAME")
	}
	name := args[0]
	cfg := loadConfig()
	host, _ := flagValue(args, "--host")
	alias := ""
	if host == "" {
		sess, ok := resolve(cfg, name)
		if !ok {
			return fmt.Errorf("session %q not found in fleet", name)
		}
		host = sess.Host
	}
	alias, err := sshTarget(cfg, host)
	if err != nil {
		return err
	}
	if alias == "" {
		err = tmux.Kill(name)
	} else {
		out, e := attach.SSHCmd(alias, "tmux kill-session -t "+tmux.Quote(name), false).CombinedOutput()
		err = e
		if err != nil {
			err = fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if err != nil {
		return err
	}
	kickAgent(cfg, host, alias)
	fmt.Printf("killed %s on %s\n", name, host)
	return nil
}

func cmdColor(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: dtc color NAME <color|none>")
	}
	name, color := args[0], args[1]
	// "none" clears the color; there is no automatic one to fall back to.
	if color == "auto" || color == "none" || color == "-" {
		color = ""
	}
	if color != "" {
		if _, ok := colors.ByName(color); !ok {
			return fmt.Errorf("unknown color %q (palette: %s)", color, colorNames())
		}
	}
	cfg := loadConfig()
	host, _ := flagValue(args, "--host")
	if host == "" {
		sess, ok := resolve(cfg, name)
		if !ok {
			return fmt.Errorf("session %q not found in fleet", name)
		}
		host = sess.Host
	}
	alias, err := sshTarget(cfg, host)
	if err != nil {
		return err
	}
	run := func(tmuxArgs ...string) error {
		if alias == "" {
			out, e := exec.Command("tmux", tmuxArgs...).CombinedOutput()
			if e != nil {
				return fmt.Errorf("%v: %s", e, strings.TrimSpace(string(out)))
			}
			return nil
		}
		quoted := make([]string, len(tmuxArgs))
		for i, a := range tmuxArgs {
			quoted[i] = tmux.Quote(a)
		}
		out, e := attach.SSHCmd(alias, "tmux "+strings.Join(quoted, " "), false).CombinedOutput()
		if e != nil {
			return fmt.Errorf("%v: %s", e, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if color == "" {
		err = run("set-option", "-u", "-t", name, "@dtc-color")
	} else {
		err = run("set-option", "-t", name, "@dtc-color", color)
	}
	if err == nil {
		err = run("set-option", "-t", name, "@dtc-title", colors.For(name, color).Title(name))
	}
	if err != nil {
		return err
	}
	kickAgent(cfg, host, alias)
	if color == "" {
		fmt.Printf("color of %s: none\n", name)
		return nil
	}
	fmt.Printf("color of %s: %s\n", name, color)
	return nil
}

// cmdMirror rebuilds a cluster's window layout: one tab per member, in the
// cluster's stored order, in the tmux session dtc is running inside. Members on
// other machines become ssh-attached tabs, the same command `dtc attach` runs.
func cmdMirror(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: dtc mirror CLUSTER")
	}
	name := args[0]
	cfg := loadConfig()
	fr, err := client.FetchFleet(cfg)
	if err != nil {
		return err
	}
	var cluster *model.Cluster
	for i := range fr.Clusters {
		if fr.Clusters[i].Name == name {
			cluster = &fr.Clusters[i]
			break
		}
	}
	if cluster == nil {
		return fmt.Errorf("no cluster %q (see `dtc clusters`)", name)
	}
	if len(cluster.Members) == 0 {
		return fmt.Errorf("cluster %q has no members", name)
	}
	// Resolve each member against the fleet for its color/title. A member whose
	// host is offline still gets a tab if it has an ssh route — ssh is what
	// reaches it, not the hub.
	byKey := map[string]model.Session{}
	for _, h := range fr.Host {
		for _, s := range h.Sessions {
			byKey[h.Name+"\x1f"+s.Name] = s
		}
	}
	var tabs []tmux.Tab
	var firstErr error
	for _, it := range cluster.Members {
		sess := byKey[it.Host+"\x1f"+it.Name]
		sess.Name, sess.Host = it.Name, it.Host
		alias, err := sshTarget(cfg, it.Host)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		var cmd *exec.Cmd
		title := colors.For(sess.Name, sess.Color).Emoji + " " + sess.Name
		if alias == "" {
			cmd = tmux.AttachWindowCmd(sess.Name)
		} else {
			cmd = attach.AttachExecCmd(alias, sess.Name)
			title += " · " + it.Host
		}
		tabs = append(tabs, tmux.Tab{Cmd: cmd, Title: title})
	}
	into, inside := tmux.CurrentSession()
	if !inside {
		return fmt.Errorf("not inside tmux: run dtc mirror from a tmux pane")
	}
	opened, openErr := tmux.OpenTabs(into, tabs)
	if openErr != nil && firstErr == nil {
		firstErr = openErr
	}
	if opened == 0 && firstErr != nil {
		return firstErr
	}
	noun := "tabs"
	if opened == 1 {
		noun = "tab"
	}
	fmt.Printf("mirrored %s — %d %s\n", name, opened, noun)
	if firstErr != nil {
		fmt.Printf("(some failed: %v)\n", firstErr)
	}
	return nil
}

// cmdClusters lists the fleet's window clusters: what dtc opened together, so a
// layout can be found by name and replayed with `dtc mirror`.
func cmdClusters(args []string) error {
	cfg := loadConfig()
	fr, err := client.FetchFleet(cfg)
	if err != nil {
		return err
	}
	if len(fr.Clusters) == 0 {
		fmt.Println("no clusters — open a color group in the TUI (o) to record one")
		return nil
	}
	for _, c := range fr.Clusters {
		fmt.Printf("%s (%d)\n", c.Name, len(c.Members))
		for _, m := range c.Members {
			fmt.Printf("  %-24s %s\n", trunc(m.Name, 24), m.Host)
		}
	}
	return nil
}

func kickAgent(cfg *config.Config, host, alias string) {
	var cmd *exec.Cmd
	if alias == "" {
		self, err := os.Executable()
		if err != nil {
			return
		}
		cmd = exec.Command(self, "agent", "--once")
	} else {
		cmd = attach.SSHCmd(alias, "bash -lc 'dtc agent --once' 2>/dev/null || true", false)
	}
	_ = cmd.Run()
}

// ---- agent / hub / init ----

func cmdAgent(args []string) error {
	cfg := loadConfig()
	once := false
	interval := 30 * time.Second
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--once":
			once = true
		case "--interval":
			i++
			if i < len(args) {
				var err error
				interval, err = time.ParseDuration(args[i])
				if err != nil {
					return err
				}
			}
		}
	}
	return agent.Run(cfg, interval, once)
}

func cmdHub(args []string) error {
	addr := "0.0.0.0:7331"
	data := ""
	token := ""
	tokenFile := ""
	tokensDir := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--addr":
			i++
			addr = args[i]
		case "--data":
			i++
			data = args[i]
		case "--token":
			i++
			token = args[i]
		case "--token-file":
			i++
			tokenFile = args[i]
		case "--tokens-dir":
			i++
			tokensDir = args[i]
		}
	}
	// SEC-OHD-010: --tokens-dir loads one credential per file, named for the
	// machine it speaks for (`token` = the legacy fleet-wide wildcard). The
	// single-token flags keep working and load as that wildcard.
	var creds []hub.Credential
	if tokensDir != "" {
		loaded, err := hub.LoadCredentials(tokensDir)
		if err != nil {
			return err
		}
		creds = append(creds, loaded...)
	}
	if token == "" && tokenFile != "" {
		b, err := os.ReadFile(tokenFile)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(b))
	}
	if token != "" {
		creds = append(creds, hub.Credential{Token: token, Identity: hub.IdentityAny})
	}
	if len(creds) == 0 {
		return fmt.Errorf("hub needs --tokens-dir, --token or --token-file")
	}
	ids := make([]string, 0, len(creds))
	wildcard := false
	for _, c := range creds {
		if c.Identity == hub.IdentityAny {
			wildcard = true
			continue
		}
		ids = append(ids, c.Identity)
	}
	// Log identities only, never token material.
	log.Printf("hub credentials: per-machine %v, legacy wildcard: %v", ids, wildcard)
	if data == "" {
		data = "/var/lib/dtc/state.json"
	}
	if err := os.MkdirAll(dirOf(data), 0o755); err != nil {
		return err
	}
	store, err := hub.NewStore(data)
	if err != nil {
		return err
	}
	srv := &hub.Server{Tokens: creds, Store: store}
	return srv.ListenAndServe(addr)
}

func dirOf(p string) string {
	i := strings.LastIndex(p, "/")
	if i <= 0 {
		return "."
	}
	return p[:i]
}

func cmdInit() error {
	path := config.Path()
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	}
	host, _ := os.Hostname()
	tmpl := fmt.Sprintf(`# dtc config — %s
# hub_url + token are machine-local details; this file is gitignored.
hub_url = "http://HUB-IP-OR-HOST:7331"
# token_file = "token"   # default: token next to this file (mode 0600)

# how to reach each fleet host (keys = agent hostnames)
[hosts.%s]
ssh = ""              # this machine

# Add one table per other machine, keyed by the hostname its agent reports.
# ssh = an ~/.ssh/config alias or user@host; empty means run tmux locally.
# [hosts.other-host]
# ssh = "other-host"
`, host, host)
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(tmpl), 0o600); err != nil {
		return err
	}
	fmt.Printf("wrote %s\nnow put the hub token in %s (mode 0600)\n", path, dirOf(path)+"/token")
	return nil
}
