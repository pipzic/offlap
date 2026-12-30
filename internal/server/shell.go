package server

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pipzic/offlap/internal/wire"
)

// A shell is a run whose command only waits. A person gets into it with a terminal of their own,
// and the run ends with the shell.

type surroundings struct {
	Env []string
	Dir string
}

// waiting is the command of such a run in a container.
var waiting = []string{"sh", "-c", "trap 'exit 0' TERM; while :; do sleep 1; done"}

// Hold is the command of such a run on the machine itself. It gives its variables, which may be
// secret, to the shell without writing them down.
func Hold(at string) error {
	dir, err := os.MkdirTemp("/tmp", "offlap") // the path of a socket has to be short
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.WriteFile(at, []byte(path), 0o600); err != nil {
		return err
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		l.Close()
	}()
	for {
		c, err := l.Accept()
		if err != nil {
			return nil
		}
		wd, _ := os.Getwd()
		json.NewEncoder(c).Encode(surroundings{os.Environ(), wd})
		c.Close()
	}
}

// Attach opens the shell in the terminal of ssh.
func Attach(h Home, id string) error {
	st, err := h.load(id)
	if err != nil {
		return err
	}
	if st.State != wire.Running || !st.Spec.Shell {
		return errors.New("there is no shell in this run")
	}
	defer h.stop(id)
	// When the connection breaks the shell goes, and the run after it.
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT)
	var c *exec.Cmd
	if st.Spec.InPodman() {
		login()
		c = exec.Command("podman", "exec", "-it", "offlap-"+id, "sh", "-c", "command -v bash >/dev/null && exec bash; exec sh")
	} else {
		path, err := os.ReadFile(h.run(id, "shell"))
		if err != nil {
			return err
		}
		conn, err := net.Dial("unix", string(path))
		if err != nil {
			return err
		}
		var s surroundings
		err = json.NewDecoder(conn).Decode(&s)
		conn.Close()
		if err != nil {
			return err
		}
		c = exec.Command(or(getenv(s.Env, "SHELL"), "/bin/sh"))
		c.Env, c.Dir = append(s.Env, "TERM="+os.Getenv("TERM")), s.Dir
	}
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	c.Run()
	return nil
}

// Awake lasts as long as a run goes here or somebody is connected. A Mac calls it in the virtual
// machine of Podman and does not fall asleep before it ends.
func Awake(h Home) {
	l, err := lock(h.path("awake.lock"), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return // another one is on duty
	}
	defer l.Close()
	for idle := 0; idle < 3; idle++ {
		time.Sleep(10 * time.Second)
		free, err := lock(h.path("serving.lock"), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			free.Close()
		}
		if err != nil || len(h.active()) > 0 {
			idle = -1
		}
	}
}
