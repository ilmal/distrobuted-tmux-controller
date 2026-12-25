package attach

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestSSHArgvShape(t *testing.T) {
	got := SSHArgv("main", "tmux ls", true)
	want := []string{
		"ssh", "-t", "-o", "ConnectTimeout=8",
		"-o", "ServerAliveInterval=5",
		"-o", "ServerAliveCountMax=3",
		"-o", "TCPKeepAlive=yes",
		"main", "tmux ls",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("SSHArgv = %q, want %q", got, want)
	}
	if got := SSHCmd("main", "tmux ls", false).Args; strings.Contains(strings.Join(got, " "), "-t") {
		t.Fatalf("tty=false still passed -t: %q", got)
	}
	for _, a := range SSHCmdContext(t.Context(), "main", "tmux ls", true).Args {
		_ = a
	}
	if ctxArgs := SSHCmdContext(t.Context(), "main", "true", false).Args; !strings.Contains(strings.Join(ctxArgs, " "), "ServerAliveInterval=5") {
		t.Fatalf("SSHCmdContext missing keepalive: %q", ctxArgs)
	}
}

func TestAttachCommands(t *testing.T) {
	first := FirstAttemptCmd("box", "my sess")
	if tail := first.Args[len(first.Args)-1]; tail != "tmux new-session -A -s 'my sess'" {
		t.Fatalf("FirstAttemptCmd remote = %q", tail)
	}
	if !strings.Contains(strings.Join(first.Args, " "), "-t") {
		t.Fatalf("FirstAttemptCmd missing -t: %q", first.Args)
	}
	if !strings.Contains(strings.Join(first.Args, " "), "ServerAliveInterval=5") {
		t.Fatalf("FirstAttemptCmd missing keepalive: %q", first.Args)
	}

	re := ReattachCmd("box", "s")
	joined := strings.Join(re.Args, " ")
	if tail := re.Args[len(re.Args)-1]; tail != "tmux attach -t s" {
		t.Fatalf("ReattachCmd remote = %q", tail)
	}
	if strings.Contains(joined, "new-session") || strings.Contains(joined, "-A") {
		t.Fatalf("ReattachCmd must never create a session: %q", joined)
	}
}

func TestProbeCmd(t *testing.T) {
	args := ProbeCmd("box", "s").Args
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "ssh -t") || strings.HasPrefix(strings.Join(args, " "), "ssh -t") {
		t.Fatalf("probe must not take the terminal: %q", args)
	}
	if !strings.Contains(joined, "-o BatchMode=yes") || !strings.Contains(joined, "-o ConnectTimeout=5") {
		t.Fatalf("probe options wrong: %q", args)
	}
	if tail := args[len(args)-1]; tail != "tmux has-session -t s" {
		t.Fatalf("probe remote = %q", tail)
	}
}

func runExit(code int) error {
	return exec.Command("sh", "-c", fmt.Sprintf("exit %d", code)).Run()
}

func TestProbeClassification(t *testing.T) {
	if got := classifyProbe(nil); got != ProbeExists {
		t.Fatalf("nil -> %v, want ProbeExists", got)
	}
	if got := classifyProbe(runExit(255)); got != ProbeUnreachable {
		t.Fatalf("rc 255 -> %v, want ProbeUnreachable", got)
	}
	if got := classifyProbe(runExit(1)); got != ProbeGone {
		t.Fatalf("rc 1 -> %v, want ProbeGone", got)
	}
	if got := classifyProbe(exec.Command("/nonexistent/dtc-test-ssh").Run()); got != ProbeGone {
		t.Fatalf("start error -> %v, want ProbeGone", got)
	}
}

func signalErr() error {
	return exec.Command("sh", "-c", "kill -TERM $$").Run()
}

func TestRunLoopDecisionTable(t *testing.T) {
	cases := []struct {
		name    string
		rc      int
		signal  bool
		probes  []ProbeResult
		wantErr string
		wantOut []string
		sleeps  int
		calls   int
	}{
		{name: "rc0 clean detach", rc: 0, calls: 1},
		{name: "rc255 session alive reconnects",
			rc: 255, probes: []ProbeResult{ProbeExists, ProbeGone},
			wantOut: []string{"dtc: link dropped — reconnecting to s…"}, sleeps: 1, calls: 2},
		{name: "rc1 session alive reconnects",
			rc: 1, probes: []ProbeResult{ProbeExists, ProbeGone},
			wantOut: []string{"link dropped"}, sleeps: 1, calls: 2},
		{name: "rc1 session gone stops",
			rc: 1, probes: []ProbeResult{ProbeGone},
			wantOut: []string{"dtc: session s is gone on box"}, calls: 1},
		{name: "rc255 host unreachable waits then reconnects",
			rc: 255, probes: []ProbeResult{ProbeUnreachable, ProbeExists, ProbeGone},
			wantOut: []string{"dtc: box unreachable — waiting for the network (Ctrl-C to stop)…", "link dropped"},
			sleeps:  2, calls: 3},
		{name: "other rc stops with error",
			rc: 2, wantErr: "attach exited with status 2", calls: 1},
		{name: "signalled stops with error",
			signal: true, wantErr: "attach exited with status -1", calls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			var sleeps []time.Duration
			calls := 0
			probes := 0
			err := RunLoop(LoopConfig{
				Alias: "box",
				Name:  "s",
				Attach: func(create bool) *exec.Cmd {
					calls++
					if calls == 1 && !create {
						t.Fatal("first attach must create")
					}
					if calls > 1 && create {
						t.Fatal("reconnect must use attach -t, not create")
					}
					if tc.signal {
						return exec.Command("sh", "-c", "kill -TERM $$")
					}
					return exec.Command("sh", "-c", fmt.Sprintf("exit %d", tc.rc))
				},
				ProbeFn: func() ProbeResult {
					probes++
					if probes > 1 && probes > len(tc.probes) {
						return ProbeGone
					}
					if len(tc.probes) == 0 {
						t.Fatal("probe called on a path that must not probe")
					}
					return tc.probes[probes-1]
				},
				Sleep: func(d time.Duration) {
					if d <= 0 {
						t.Fatalf("non-positive sleep %v", d)
					}
					sleeps = append(sleeps, d)
				},
				Out: &out,
			})
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			for _, w := range tc.wantOut {
				if !strings.Contains(out.String(), w) {
					t.Fatalf("output %q missing %q", out.String(), w)
				}
			}
			if calls != tc.calls {
				t.Fatalf("attach calls = %d, want %d", calls, tc.calls)
			}
			if len(sleeps) != tc.sleeps {
				t.Fatalf("sleeps = %v, want %d", sleeps, tc.sleeps)
			}
		})
	}
}

func TestLoopArgvAndAttachExecCmd(t *testing.T) {
	got := LoopArgv("/usr/bin/dtc", "box", "s")
	want := []string{"/usr/bin/dtc", "__attach-loop", "box", "s"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("LoopArgv = %q", got)
	}
	if Self() == "" {
		t.Skip("os.Executable unavailable")
	}
	cmd := AttachExecCmd("box", "s")
	if cmd.Args[1] != "__attach-loop" || cmd.Args[2] != "box" || cmd.Args[3] != "s" {
		t.Fatalf("AttachExecCmd = %q", cmd.Args)
	}
}
