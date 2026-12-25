// Package attach is the single place every dtc ssh argv is built, and the
// reconnect loop that keeps a remote attach alive across dropped links.
package attach

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/ilmal/distrobuted-tmux-controller/internal/tmux"
)

// Keepalive rides on every ssh call this package builds: ServerAlive notices
// a half-open socket in ~15 s instead of hanging until the kernel gives up.
var Keepalive = []string{
	"-o", "ServerAliveInterval=5",
	"-o", "ServerAliveCountMax=3",
	"-o", "TCPKeepAlive=yes",
}

// ProbeOpts keep the probe non-interactive: no password or host-key prompt may
// steal a keystroke meant for the attach.
var ProbeOpts = []string{
	"-o", "BatchMode=yes",
	"-o", "ConnectTimeout=5",
}

// SSHArgv builds the ssh argv that runs remote on alias. tty adds -t.
func SSHArgv(alias, remote string, tty bool) []string {
	argv := make([]string, 0, 12+len(remote))
	argv = append(argv, "ssh")
	if tty {
		argv = append(argv, "-t")
	}
	argv = append(argv, "-o", "ConnectTimeout=8")
	argv = append(argv, Keepalive...)
	argv = append(argv, alias, remote)
	return argv
}

// SSHCmd builds the ssh command for remote on alias.
func SSHCmd(alias, remote string, tty bool) *exec.Cmd {
	argv := SSHArgv(alias, remote, tty)
	return exec.Command(argv[0], argv[1:]...)
}

// SSHCmdContext is SSHCmd bound to ctx.
func SSHCmdContext(ctx context.Context, alias, remote string, tty bool) *exec.Cmd {
	argv := SSHArgv(alias, remote, tty)
	return exec.CommandContext(ctx, argv[0], argv[1:]...)
}

// FirstAttemptCmd is the initial attach: join the session, creating it if it
// does not exist yet.
func FirstAttemptCmd(alias, name string) *exec.Cmd {
	return SSHCmd(alias, "tmux new-session -A -s "+tmux.Quote(name), true)
}

// ReattachCmd reconnects to an existing session. It never uses new-session -A:
// a session that died while the link was down must be reported, not papered
// over with a fresh empty one.
func ReattachCmd(alias, name string) *exec.Cmd {
	return SSHCmd(alias, "tmux attach -t "+tmux.Quote(name), true)
}

// ProbeCmd checks whether session name exists on alias without taking the
// terminal.
func ProbeCmd(alias, name string) *exec.Cmd {
	argv := []string{"ssh"}
	argv = append(argv, ProbeOpts...)
	argv = append(argv, alias, "tmux has-session -t "+tmux.Quote(name))
	return exec.Command(argv[0], argv[1:]...)
}

// ProbeResult is the outcome of a session probe.
type ProbeResult int

const (
	// ProbeExists: the host answered and the session is alive.
	ProbeExists ProbeResult = iota
	// ProbeGone: the host answered and the session does not exist.
	ProbeGone
	// ProbeUnreachable: ssh could not reach the host (exit 255).
	ProbeUnreachable
)

// Probe classifies the session state on alias.
func Probe(alias, name string) ProbeResult {
	cmd := ProbeCmd(alias, name)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	return classifyProbe(cmd.Run())
}

func classifyProbe(err error) ProbeResult {
	if err == nil {
		return ProbeExists
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 255 {
		return ProbeUnreachable
	}
	return ProbeGone
}

// Self is the running dtc binary's path, or "" if it cannot be resolved.
func Self() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	return p
}

// LoopArgv is the argv for the hidden reconnect-loop subcommand.
func LoopArgv(self, alias, name string) []string {
	return []string{self, "__attach-loop", alias, name}
}

// AttachExecCmd is the command a remote attach runs: dtc's hidden reconnect
// loop, or a plain one-shot attach when the executable path is unavailable.
func AttachExecCmd(alias, name string) *exec.Cmd {
	self := Self()
	if self == "" {
		return FirstAttemptCmd(alias, name)
	}
	argv := LoopArgv(self, alias, name)
	return exec.Command(argv[0], argv[1:]...)
}

// LoopConfig drives RunLoop. All fields except Alias and Name have defaults.
type LoopConfig struct {
	Alias      string
	Name       string
	Attach     func(create bool) *exec.Cmd
	ProbeFn    func() ProbeResult
	Sleep      func(time.Duration)
	Out        io.Writer
	RetryDelay time.Duration
	WaitDelay  time.Duration
}

func (c LoopConfig) retryDelay() time.Duration {
	if c.RetryDelay > 0 {
		return c.RetryDelay
	}
	return time.Second
}

func (c LoopConfig) waitDelay() time.Duration {
	if c.WaitDelay > 0 {
		return c.WaitDelay
	}
	return 2 * time.Second
}

func (c LoopConfig) out() io.Writer {
	if c.Out != nil {
		return c.Out
	}
	return os.Stderr
}

// RunLoop attaches until the user detaches or the session is gone. The ssh
// exit status decides, not "does the session exist": rc 0 is a clean detach;
// rc 255 (transport) and rc 1 (no such session) are re-classified by the
// probe; anything else stops with an error.
func RunLoop(cfg LoopConfig) error {
	create := true
	for {
		cmd := cfg.Attach(create)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		rc := exitCode(cmd.Run())
		if rc == 0 {
			return nil
		}
		if rc != 255 && rc != 1 {
			return fmt.Errorf("attach exited with status %d", rc)
		}
		switch cfg.ProbeFn() {
		case ProbeExists:
			fmt.Fprintf(cfg.out(), "dtc: link dropped — reconnecting to %s…\n", cfg.Name)
			cfg.Sleep(cfg.retryDelay())
		case ProbeGone:
			fmt.Fprintf(cfg.out(), "dtc: session %s is gone on %s\n", cfg.Name, cfg.Alias)
			return nil
		case ProbeUnreachable:
			fmt.Fprintf(cfg.out(), "dtc: %s unreachable — waiting for the network (Ctrl-C to stop)…\n", cfg.Alias)
			cfg.Sleep(cfg.waitDelay())
		}
		create = false
	}
}

// exitCode maps a Run error to the process exit status: 0 on success, -1 when
// signalled, -2 when the command could not be started.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -2
}
