package client

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/pipzic/offlap/internal/files"
)

// Config is personal: it lives outside of projects and never gets into git.
type Config struct {
	Servers map[string]Server `toml:"servers"`
}

func userDir(variable, fallback string) string {
	if dir := os.Getenv(variable); filepath.IsAbs(dir) {
		return filepath.Join(dir, "offlap")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, fallback, "offlap")
}

// ConfigPath is where the servers are written down.
func ConfigPath() string { return filepath.Join(userDir("XDG_CONFIG_HOME", ".config"), "config.toml") }

func stateDir() string { return userDir("XDG_STATE_HOME", ".local/state") }

func LoadConfig() (*Config, error) {
	c := &Config{Servers: map[string]Server{}}
	_, err := toml.DecodeFile(ConfigPath(), c)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", ConfigPath(), err)
	}
	for name, s := range c.Servers {
		s.Name = name
		c.Servers[name] = s
	}
	return c, nil
}

func (c *Config) Save() error {
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(c); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(ConfigPath()), 0o700); err != nil {
		return err
	}
	return writeFile(ConfigPath(), b.Bytes())
}

func (c *Config) Names() []string {
	var names []string
	for n := range c.Servers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ErrChoose means there are several servers and the caller has to name one.
var ErrChoose = errors.New("several servers are known, name one with --on")

// Pick returns the server the caller asked for. offlap never chooses between servers by itself.
func (c *Config) Pick(name string) (Server, error) {
	if name == "" {
		name = os.Getenv("OFFLAP_ON")
	}
	if s, ok := c.Servers[name]; ok {
		return s, nil
	}
	if strings.Contains(name, "@") {
		return Server{Name: name, Address: name}, nil
	}
	if name != "" {
		return Server{}, fmt.Errorf("there is no server %q; known: %s; add it with: offlap server add %s user@host", name, orNone(c.Names()), name)
	}
	switch len(c.Servers) {
	case 0:
		return Server{}, errors.New("no server yet; add one with: offlap server add NAME user@host")
	case 1:
		return c.Servers[c.Names()[0]], nil
	}
	return Server{}, ErrChoose
}

func orNone(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}

const letters = "abcdefghjkmnpqrstvwxyz23456789"

func randomName(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		set := letters
		if i == 0 {
			set = letters[:22] // a letter first, so that it never looks like a number
		}
		b[i] = set[int(b[i])%len(set)]
	}
	return string(b)
}

// NewID names a run. The laptop makes the name, so a repeated request cannot start a run twice.
func NewID() string { return randomName(6) }

// laptop is a constant name of this machine, to tell equal paths on two laptops apart.
func laptop() string {
	p := filepath.Join(stateDir(), "laptop")
	if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
		return string(data)
	}
	id := randomName(12)
	os.MkdirAll(stateDir(), 0o700)
	if writeFile(p, []byte(id)) != nil {
		return "laptop"
	}
	return id
}

var odd = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// projectKey names the project on a server. Two working copies have different keys.
func projectKey(root, name string) string {
	name = strings.Trim(odd.ReplaceAllString(name, "-"), "-.")
	if len(name) > 60 {
		name = name[:60]
	}
	if name == "" {
		name = "project"
	}
	return name + "-" + files.HashBytes([]byte(laptop() + "\x00" + root))[:8]
}

// Record is what the laptop remembers of a run: where it went.
type Record struct {
	ID      string    `json:"id"`
	Server  string    `json:"server"`
	Address string    `json:"address"`
	Inside  bool      `json:"inside,omitempty"` // in the virtual machine of Podman on that Mac
	Root    string    `json:"root"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	// Where the tunnels of the run lead. The server is not asked: it must not choose what to open here.
	Tunnels map[string]string `json:"tunnels,omitempty"`
	Get     []string          `json:"get,omitempty"`     // results that were asked for
	Include []string          `json:"include,omitempty"` // files of the project that git ignores
	Refused bool              `json:"refused,omitempty"` // the server did not take it
}

func recordsPath() string { return filepath.Join(stateDir(), "runs.jsonl") }

// Alone calls f while no other offlap on this laptop changes the servers or the records.
func Alone(f func() error) error {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	l, err := os.OpenFile(filepath.Join(stateDir(), "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := syscall.Flock(int(l.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return f()
}

func Remember(r Record) error { return Alone(func() error { return remember(r) }) }

func remember(r Record) error {
	if old := Records(); len(old) > 1000 {
		var b bytes.Buffer
		for _, r := range old[len(old)-500:] {
			line, _ := json.Marshal(r)
			b.Write(append(line, '\n'))
		}
		writeFile(recordsPath(), b.Bytes())
	}
	f, err := os.OpenFile(recordsPath(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	line, _ := json.Marshal(r)
	_, err = f.Write(append(line, '\n'))
	return err
}

// Records returns the runs this laptop started, the newest last.
func Records() []Record {
	data, _ := os.ReadFile(recordsPath())
	var all []Record
	for line := range bytes.Lines(data) {
		var r Record
		if json.Unmarshal(line, &r) != nil || r.ID == "" {
			continue
		}
		if r.Refused {
			all = slices.DeleteFunc(all, func(o Record) bool { return o.ID == r.ID })
			continue
		}
		all = append(all, r)
	}
	return all
}

// Last finds the newest run of the project, or of any project when root is empty.
func Last(root string) *Record {
	all := Records()
	for i := len(all) - 1; i >= 0; i-- {
		if root == "" || all[i].Root == root {
			return &all[i]
		}
	}
	return nil
}

// Known finds a run by its name.
func Known(id string) *Record {
	all := Records()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].ID == id {
			return &all[i]
		}
	}
	return nil
}
