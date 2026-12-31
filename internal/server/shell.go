package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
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

// The file in a container that tells where its command holds the variables.
const heldInside = "/tmp/.offlap-shell"

// Hold is the command of such a run. It gives its variables, which may be secret, to the shell
// without writing them down.
func Hold(at string) error {
	dir, err := os.MkdirTemp(filepath.Split(socketDirs)) // the path of a socket has to be short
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
		c = exec.Command("podman", "exec", "-it", "offlap-"+id, helperInside, "enter", heldInside)
	} else {
		s, err := held(h.run(id, "shell"))
		if err != nil {
			return err
		}
		c = exec.Command(or(getenv(s.Env, "SHELL"), "/bin/sh"))
		c.Env, c.Dir = append(s.Env, "TERM="+os.Getenv("TERM")), s.Dir
	}
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	os.WriteFile(h.run(id, "attached"), nil, 0o600)
	c.Run()
	return nil
}

// Inside becomes one more command in the container of a run that is going on. coded is the command as
// JSON in base64, so no shell on the way touches it.
func Inside(h Home, id, coded string) error {
	var argv []string
	data, err := base64.StdEncoding.DecodeString(coded)
	if err == nil {
		err = json.Unmarshal(data, &argv)
	}
	if err != nil {
		return err
	}
	if _, err := h.load(id); err != nil {
		return err
	}
	login()
	Become(append([]string{"podman", "exec", "-i", "offlap-" + id}, argv...))
	return nil
}

// held asks the command of the run for its variables. A moment after the start they may not be there.
func held(at string) (s surroundings, err error) {
	for range 50 {
		var path []byte
		if path, err = os.ReadFile(at); err == nil && len(path) > 0 {
			var c net.Conn
			if c, err = net.Dial("unix", string(path)); err == nil {
				err = json.NewDecoder(c).Decode(&s)
				c.Close()
				return s, err
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return s, or2(err, errors.New("the shell of the run is not ready"))
}

// Enter becomes a shell inside a container.
func Enter(at string) error {
	s, err := held(at)
	if err != nil {
		return err
	}
	term := os.Getenv("TERM")
	os.Clearenv()
	for _, kv := range append(s.Env, "TERM="+term) {
		k, v, _ := strings.Cut(kv, "=")
		os.Setenv(k, v)
	}
	if err := os.Chdir(s.Dir); err != nil {
		return err
	}
	if _, err := exec.LookPath("bash"); err == nil {
		Become([]string{"bash"})
	}
	Become([]string{"sh"})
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
