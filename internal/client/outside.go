package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/pipzic/offlap/internal/files"
)

// Files of tools that hold a login and lie among ordinary data.
var tokens = files.NewGlobs([]string{"token", "stored_tokens", "credentials", "auth.json"})

func home(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		dir, _ := os.UserHomeDir()
		return filepath.Join(dir, rest)
	}
	return path
}

// ListData finds the files of a directory from outside the project, or the one file. root is where
// their paths begin.
func ListData(path string) (root, file string, list files.Manifest, err error) {
	path, err = filepath.EvalSymlinks(home(path))
	if err != nil {
		return "", "", nil, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", "", nil, err
	}
	if !st.IsDir() {
		root, file = filepath.Split(path)
		list, err = hashAll(filepath.Clean(root), []string{file})
		return filepath.Clean(root), file, list, err
	}
	var paths []string
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(path, p)
		hidden := rel != "." && (looksSecret(rel) || tokens.Match(rel) || d.Name() == ".DS_Store")
		if d.IsDir() {
			if hidden {
				return fs.SkipDir
			}
			return nil
		}
		if !hidden {
			paths = append(paths, rel)
		}
		return nil
	})
	if err != nil {
		return "", "", nil, err
	}
	list, err = hashAll(path, paths)
	return path, "", list, err
}

// addGit adds the history of the project to the listing. A second working tree of a repository
// has only its own HEAD and index, the rest is in the main one.
func (l *Listing) addGit(root string) error {
	out, err := git(root, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--show-toplevel")
	if err != nil {
		return errors.New("git = true: the project is not in a git repository")
	}
	f := strings.Split(strings.TrimSpace(out), "\n")
	own, common, top := f[0], f[1], f[2]
	if top != root {
		return fmt.Errorf("git = true: the root of the repository is %s, not %s", top, root)
	}
	if _, err := os.Stat(filepath.Join(common, "objects/info/alternates")); err == nil {
		return errors.New("git = true: this repository borrows objects from another one; make it whole with: git repack -a -d")
	}
	add := func(dir string, paths []string) error {
		m, err := hashAll(dir, paths)
		for _, f := range m {
			from := filepath.Join(dir, f.Path)
			f.Path = ".git/" + f.Path
			l.from[f.Path] = from
			l.Files = append(l.Files, f)
		}
		return err
	}
	if err := add(own, []string{"HEAD", "index"}); err != nil {
		return err
	}
	paths := []string{"packed-refs", "shallow"}
	for _, dir := range []string{"objects", "refs"} {
		filepath.WalkDir(filepath.Join(common, dir), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && !strings.HasPrefix(d.Name(), "tmp_") && !strings.HasSuffix(d.Name(), ".lock") {
				rel, _ := filepath.Rel(common, p)
				paths = append(paths, rel)
			}
			return nil
		})
	}
	if err := add(common, paths); err != nil {
		return err
	}
	l.Files.Sort()
	return nil
}

// Wishes lists what the project file asks from this laptop. A project can come from anywhere, so a
// person has to agree once.
func (p *Project) Wishes() []string {
	var all []string
	see := func(s Settings) {
		for name, at := range s.Tunnels {
			all = append(all, fmt.Sprintf("connect the command with %s from this laptop (%s)", at, name))
		}
		for name, path := range s.Data {
			// The place itself, not only its name in the file: a link can lead elsewhere tomorrow.
			if real, err := filepath.EvalSymlinks(home(path)); err == nil {
				path = real
			}
			all = append(all, fmt.Sprintf("send %s to the server (%s)", path, name))
		}
		for _, pattern := range s.Include {
			all = append(all, fmt.Sprintf("send %s from the project, also what git ignores or what looks like a secret", pattern))
		}
		if s.Git {
			all = append(all, "send the whole history of the repository, with every file that was ever in it")
		}
		for _, name := range s.Secrets {
			all = append(all, fmt.Sprintf("give the command the variable %s of this laptop", name))
		}
	}
	see(p.Settings)
	for _, t := range p.Tasks {
		see(t)
	}
	for i, w := range all {
		// Nothing in the file may hide a line of this list on the screen.
		if strings.ContainsFunc(w, func(r rune) bool { return !unicode.IsPrint(r) }) {
			all[i] = strconv.Quote(w)
		}
	}
	sort.Strings(all)
	return slices.Compact(all)
}

func (p *Project) wishMark() string {
	data, _ := json.Marshal(p.Wishes())
	return files.HashBytes(append([]byte(p.Root+"\x00"), data...))
}

func allowedPath() string { return filepath.Join(stateDir(), "allowed") }

func (p *Project) Allowed() bool {
	data, _ := os.ReadFile(allowedPath())
	return len(p.Wishes()) == 0 || slices.Contains(strings.Fields(string(data)), p.wishMark())
}

func (p *Project) Allow() error {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(allowedPath(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(p.wishMark() + "\n")
	return err
}
