// Package client is the part of offlap that works on the laptop.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/term"

	"github.com/pipzic/offlap/helpers"
	"github.com/pipzic/offlap/internal/wire"
)

// Server is a machine to run on. Address is whatever ssh accepts: user@host, a name from
// ~/.ssh/config or ssh://user@host:port.
type Server struct {
	Name    string `toml:"-" json:"name"`
	Address string `toml:"address" json:"address"`
	Admin   string `toml:"admin,omitempty" json:"admin,omitempty"`   // the address of who set it up, when Address leads to the own user of the runs
	System  string `toml:"system,omitempty" json:"system,omitempty"` // linux, darwin; empty when not known yet
	// Inside means the virtual machine of Podman on a Mac. For offlap it is one more Linux server
	// behind the first one, with its own ~/.offlap.
	Inside bool `toml:"-" json:"inside,omitempty"`
	Asleep bool `toml:"-" json:"-"` // do not start the virtual machine only to look into it
	Quiet  bool `toml:"-" json:"-"` // ssh asks nothing, even when a person is there
}

// Own is the same server entered as the user offlap makes there for the runs.
func (s Server) Own() Server {
	s.Admin = s.Administrator().Address
	scheme, rest := "", s.Address
	if after, ok := strings.CutPrefix(rest, "ssh://"); ok {
		scheme, rest = "ssh://", after
	}
	s.Address = scheme + wire.User + "@" + rest[strings.LastIndex(rest, "@")+1:]
	return s
}

// Administrator is the same server entered as the one who sets it up.
func (s Server) Administrator() Server {
	if s.Admin != "" {
		s.Address, s.Admin = s.Admin, ""
	}
	return s
}

// inside is what comes before a script that runs in the virtual machine.
const inside = `PATH="$PATH:/opt/homebrew/bin:/usr/local/bin:/opt/podman/bin:$HOME/.local/bin"; ` +
	`no() { echo "` + wire.No + ` $1"; exit 1; }; ` +
	`m() { podman machine inspect --format "{{.State}} {{.SSHConfig.Port}} {{.SSHConfig.RemoteUsername}} {{.SSHConfig.IdentityPath}}" 2>/dev/null; }; ` +
	`command -v podman >/dev/null || no "Podman is not installed on this Mac; see: offlap doctor"; ` +
	`s="$(m)" || no "Podman has no virtual machine on this Mac yet; see: offlap setup"; ` +
	`case "$s" in running*) ;; *) %s podman machine start >/dev/null 2>&1; s="$(m)"; ` +
	`for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do case "$s" in starting*) sleep 3; s="$(m)";; *) break;; esac; done; ` +
	`case "$s" in running*) ;; *) no "the virtual machine of Podman does not start; try there: podman machine start";; esac;; esac; ` +
	`set -- $s; at="$3@127.0.0.1"; o="-i $4 -p $2 -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR"; `

const (
	asleep = `no "the virtual machine of Podman is off";`
	// While a run goes in the machine or somebody is connected, the Mac must not fall asleep.
	awake = `(trap "" HUP; exec caffeinate -i ssh -n $o "$at" "$(echo %s | base64 -d)") </dev/null >/dev/null 2>&1 & `
)

func coded(script string) string { return base64.StdEncoding.EncodeToString([]byte(script)) }

func (s Server) wrap(extra []string, script string) string {
	if !s.Inside {
		return script
	}
	wake := ""
	if s.Asleep {
		wake = asleep
	}
	return fmt.Sprintf(inside, wake) + fmt.Sprintf(awake, coded(fmt.Sprintf(place+`exec "$h/offlap-helper-%s" awake`, helpers.Version()))) +
		`exec ssh ` + strings.Join(extra, " ") + ` $o "$at" "$(echo ` + coded(script) + ` | base64 -d)"`
}

// sshBin can be replaced in tests.
func sshBin() string {
	if p := os.Getenv("OFFLAP_SSH"); p != "" {
		return p
	}
	return "ssh"
}

// Interactive tells whether a person can answer a question of ssh.
func Interactive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

func (s Server) ssh(ctx context.Context, extra []string, script string) *exec.Cmd {
	args := []string{"-T", "-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=3",
		"-o", "Compression=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
		"-o", "ControlPath=none", "-o", "LogLevel=ERROR"}
	if s.Quiet || !Interactive() {
		args = append(args, "-o", "BatchMode=yes")
	}
	args = append(append(args, extra...), s.Address, "sh -c '"+s.wrap(extra, script)+"'")
	return exec.CommandContext(ctx, sshBin(), args...)
}

// The scripts go inside single quotes, whatever shell the user has on the server.
const (
	place = `h="${OFFLAP_HOME:-$HOME/.offlap}/bin"; `

	enter = place + `if [ -x "$h/offlap-helper-%[1]s" ]; then exec "$h/offlap-helper-%[1]s" serve; fi; ` +
		`echo "` + wire.Need + ` $(uname -s) $(uname -m) $(sysctl -n hw.optional.arm64 2>/dev/null)"`

	deliver = place + `set -e; umask 077; mkdir -p "$h"; t="$h/.new.$$"; trap "rm -f \"$t\"" EXIT; cat > "$t"; ` +
		`[ $(($(wc -c < "$t"))) -eq %[2]d ] || { echo "the helper arrived in part" >&2; exit 1; }; ` +
		`chmod 700 "$t"; mv -f "$t" "$h/offlap-helper-%[1]s"`
)

// ErrConnect is a failure to reach the server that a repeat will hardly mend.
var ErrConnect = errors.New("no connection")

type sshConn struct {
	io.Reader
	io.WriteCloser
	cmd  *exec.Cmd
	once sync.Once
}

func (c *sshConn) Close() error {
	c.once.Do(func() {
		c.WriteCloser.Close()
		c.cmd.Process.Kill()
		c.cmd.Wait()
	})
	return nil
}

// dial opens one connection and brings the helper to the server when it is not there.
func (s Server) dial(ctx context.Context) (*wire.Session, error) {
	for try := 0; ; try++ {
		ses, need, err := s.enter(ctx)
		if err != nil || ses != nil {
			return ses, err
		}
		if try > 0 {
			return nil, fmt.Errorf("%w: the helper does not start on %s", ErrConnect, s.Name)
		}
		if err := s.deliver(ctx, need); err != nil {
			return nil, err
		}
	}
}

func (s Server) enter(ctx context.Context) (ses *wire.Session, need []string, err error) {
	cmd := s.ssh(ctx, nil, fmt.Sprintf(enter, helpers.Version()))
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	var errs tailBuffer
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrConnect, err)
	}
	conn := &sshConn{Reader: bufio.NewReaderSize(out, 64<<10), WriteCloser: in, cmd: cmd}
	// A server that accepts the connection and then keeps silent.
	patience := 45 * time.Second
	if s.Inside {
		patience = 3 * time.Minute // the virtual machine may have to start first
	}
	timer := time.AfterFunc(patience, func() {
		if s.Quiet || !Interactive() {
			cmd.Process.Kill()
		}
	})
	defer timer.Stop()
	for {
		line, err := conn.Reader.(*bufio.Reader).ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if system, ok := strings.CutPrefix(line, wire.Magic); ok {
			ses, err := wire.NewSession(conn, true)
			if err == nil {
				ses.System = strings.TrimSpace(system)
			}
			return ses, nil, err
		}
		if why, ok := strings.CutPrefix(line, wire.No+" "); ok {
			conn.Close()
			return nil, nil, wire.Errorf(wire.KindBad, "%s: %s", s.Name, why)
		}
		if f := strings.Fields(line); len(f) >= 3 && f[0] == wire.Need {
			conn.Close()
			return nil, f[1:], nil
		}
		if err != nil {
			in.Close()
			werr := cmd.Wait()
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			text := strings.TrimSpace(errs.String())
			if text == "" && werr != nil {
				text = werr.Error()
			}
			return nil, nil, fmt.Errorf("%w with %s (%s): %s%s", ErrConnect, s.Name, s.Address, text, s.advice(text))
		}
	}
}

// Shell runs a script on the server with the terminal of the caller, as root when asked.
func (s Server) Shell(ctx context.Context, script string, root bool) error {
	text := base64.StdEncoding.EncodeToString([]byte(script))
	line := `s="$(echo ` + text + ` | base64 -d)"; `
	var extra []string
	switch {
	case !root:
		line += `sh -c "$s"`
	case Interactive():
		extra = []string{"-t"}
		line += `[ "$(id -u)" = 0 ] && exec sh -c "$s"; exec sudo sh -c "$s"`
	default:
		line += `[ "$(id -u)" = 0 ] && exec sh -c "$s"; exec sudo -n sh -c "$s"`
	}
	c := s.ssh(ctx, extra, line)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stderr, os.Stderr
	return c.Run()
}

// Attach gives the terminal to the shell of a run.
func (s Server) Attach(ctx context.Context, id string) error {
	c := s.ssh(ctx, []string{"-tt"}, place+`exec "$h/offlap-helper-`+helpers.Version()+`" attach `+id)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

// Exec runs a command in the container of a run that is going on, with the input and output of the
// caller, and returns its code.
func (s Server) Exec(ctx context.Context, id string, argv []string) (int, error) {
	text, err := json.Marshal(argv)
	if err != nil {
		return 0, err
	}
	c := s.ssh(ctx, nil, place+`exec "$h/offlap-helper-`+helpers.Version()+`" inside `+id+" "+base64.StdEncoding.EncodeToString(text))
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = c.Run()
	var ended *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return 0, ctx.Err()
	case errors.As(err, &ended) && ended.ExitCode() == 255: // of ssh itself
		return 0, fmt.Errorf("%w with %s any more, or the command ended with code 255", ErrConnect, s.Name)
	case errors.As(err, &ended):
		return ended.ExitCode(), nil
	}
	return 0, err
}

func (s Server) advice(text string) string {
	switch {
	case strings.Contains(text, "Host key verification failed"):
		return "\nlog in once by hand to check and accept the key of the server: ssh " + s.Address
	case strings.Contains(text, "Permission denied"):
		return "\nssh must let you in without a question: load your key into ssh-agent and check with: ssh " + s.Address
	case strings.Contains(text, "Could not resolve"):
		return "\ncheck the address with: offlap server list"
	}
	return ""
}

func (s Server) deliver(ctx context.Context, need []string) error {
	system, arch := strings.ToLower(need[0]), need[1]
	switch arch {
	case "x86_64":
		arch = "amd64"
	case "aarch64":
		arch = "arm64"
	}
	if len(need) > 2 && need[2] == "1" { // a Mac on ARM whose shell runs under Rosetta
		arch = "arm64"
	}
	bin, err := helpers.For(system, arch)
	if err != nil {
		return err
	}
	cmd := s.ssh(ctx, nil, fmt.Sprintf(deliver, helpers.Version(), len(bin)))
	cmd.Stdin = bytes.NewReader(bin)
	var errs tailBuffer
	cmd.Stderr = &errs
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: sending the helper to %s: %v: %s", wire.ErrLost, s.Name, err, strings.TrimSpace(errs.String()))
	}
	return nil
}

// tailBuffer keeps the end of what is written to it.
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = t.b[len(t.b)-4096:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// Link is a connection that comes back by itself.
type Link struct {
	Server Server
	// Patience is how long to try again before giving up.
	Patience time.Duration
	// Say reports what happens with the connection.
	Say func(format string, a ...any)

	mu  sync.Mutex
	ses *wire.Session

	progress atomic.Int64
}

func (l *Link) session(ctx context.Context) (*wire.Session, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ses != nil {
		select {
		case <-l.ses.Done():
			l.ses.Close()
			l.ses = nil
		default:
			return l.ses, nil
		}
	}
	ses, err := l.Server.dial(ctx)
	if ses != nil {
		l.ses, l.Server.System = ses, ses.System
	}
	return ses, err
}

// System tells what the server runs on, asking it when nobody knows yet.
func (l *Link) System(ctx context.Context) (string, error) {
	if l.Server.System != "" {
		return l.Server.System, nil
	}
	err := l.Do(ctx, func(s *wire.Session) error { return nil })
	return l.Server.System, err
}

func (l *Link) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ses != nil {
		l.ses.Close()
		l.ses = nil
	}
}

// Do calls f with a connection, again and again while it breaks. f must be safe to repeat.
func (l *Link) Do(ctx context.Context, f func(*wire.Session) error) error {
	var since time.Time // of the first failure without any progress after it
	down, ever := false, false
	for pause := time.Second; ; pause = min(pause*2, 15*time.Second) {
		ses, err := l.session(ctx)
		if err == nil {
			if down {
				l.Say("the connection with %s is back", l.Server.Name)
			}
			down, ever, pause = false, true, time.Second
			// The connection may be older than ctx and know nothing of its end.
			stop := context.AfterFunc(ctx, func() { ses.Close() })
			err = f(ses)
			stop()
		}
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		// At the first contact a refusal is an answer, later it is a part of a bad connection.
		if err == nil || !errors.Is(err, wire.ErrLost) && !(ever && errors.Is(err, ErrConnect)) {
			return err
		}
		if since.IsZero() || l.progress.Load() > since.UnixNano() {
			since = time.Now()
		}
		if !down {
			down = true
			l.Say("the connection with %s is lost, trying again", l.Server.Name)
		}
		if time.Since(since) > l.Patience {
			if errors.Is(err, ErrConnect) {
				return err
			}
			return fmt.Errorf("%w: %v", ErrConnect, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// Progress tells that something useful arrived, so the patience starts anew.
func (l *Link) Progress() { l.progress.Store(time.Now().UnixNano()) }

// Call is one simple request.
func (l *Link) Call(ctx context.Context, method string, params, result any) error {
	return l.Do(ctx, func(s *wire.Session) error { return s.Call(method, params, result) })
}
