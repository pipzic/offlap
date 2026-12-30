package files

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pipzic/offlap/internal/wire"
)

// Copy makes a new file with the same bytes, sharing them on disk where the file system can.
func Copy(from, to string) error {
	if clone(from, to) == nil {
		return nil
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Check refuses paths that would leave the directory of the project.
func (m Manifest) Check() error {
	for _, f := range m {
		if !filepath.IsLocal(f.Path) || path.Clean(f.Path) != f.Path {
			return fmt.Errorf("bad path %q", f.Path)
		}
	}
	return nil
}

// Layout brings dir to the state of the manifest: writes what is missing or different, removes the
// rest, leaves alone what keep covers. was is the manifest laid out there before, nil if unknown.
func (s Store) Layout(dir string, m, was Manifest, keep Globs) error {
	if err := m.Check(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	want := make(map[string]wire.File, len(m))
	dirs := map[string]bool{".": true}
	for _, f := range m {
		want[f.Path] = f
		for d := path.Dir(f.Path); !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	before := make(map[string]string, len(was))
	for _, f := range was {
		before[f.Path] = f.Hash
	}
	there := map[string]bool{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		f, wanted := want[rel]
		switch {
		case wanted && !d.IsDir() && same(p, f, before):
			there[rel] = true
			return nil
		case d.IsDir() && dirs[rel]:
			return nil
		case !wanted && keep.Match(rel):
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err := Remove(p); err != nil {
			return err
		}
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return err
	}
	for d := range dirs {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return err
		}
	}
	for _, f := range m {
		if there[f.Path] {
			continue
		}
		if err := s.write(filepath.Join(dir, f.Path), f); err != nil {
			return err
		}
	}
	return nil
}

func same(p string, f wire.File, before map[string]string) bool {
	if hash, ok := before[f.Path]; !ok || hash != f.Hash {
		return false
	}
	st, err := os.Lstat(p)
	if err != nil {
		return false
	}
	if f.Link != "" {
		target, err := os.Readlink(p)
		return err == nil && target == f.Link
	}
	return st.Mode().IsRegular() && st.Size() == f.Size && st.ModTime().UnixNano() == f.Time &&
		uint32(st.Mode().Perm()) == f.Mode
}

func (s Store) write(p string, f wire.File) error {
	if f.Link != "" {
		return os.Symlink(f.Link, p)
	}
	if !valid(f.Hash) {
		return fmt.Errorf("bad hash of %q", f.Path)
	}
	if err := Copy(s.path(f.Hash), p); err != nil {
		return err
	}
	if err := os.Chmod(p, fs.FileMode(f.Mode)); err != nil {
		return err
	}
	t := time.Unix(0, f.Time)
	return os.Chtimes(p, t, t)
}

// Remove deletes a tree, also one with directories that are closed for writing (the Go module
// cache makes such).
func Remove(p string) error {
	if err := os.RemoveAll(p); err == nil {
		return nil
	}
	filepath.WalkDir(p, func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(p)
}

// Collect copies the files of dir that the patterns match into to and describes them.
func Collect(dir, to string, patterns []string) (found []wire.File, unmatched []string, err error) {
	hit := make([]bool, len(patterns))
	globs := NewGlobs(rooted(patterns))
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		ok := false
		for i, re := range globs {
			if re.MatchString(rel) {
				hit[i], ok = true, true
			}
		}
		if !ok {
			return nil
		}
		f, err := Describe(p, rel)
		if err != nil || f == nil {
			return err
		}
		target := filepath.Join(to, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if f.Link != "" {
			err = os.Symlink(f.Link, target)
		} else {
			err = Copy(p, target)
		}
		found = append(found, *f)
		return err
	})
	for i, ok := range hit {
		if !ok {
			unmatched = append(unmatched, patterns[i])
		}
	}
	return found, unmatched, err
}

// rooted makes patterns relative to the project: "dist" is ./dist and not any dist inside.
func rooted(patterns []string) []string {
	out := make([]string, len(patterns))
	for i, p := range patterns {
		out[i] = "/" + strings.TrimPrefix(strings.TrimPrefix(p, "./"), "/")
	}
	return out
}

// Describe reads what a manifest says about one file. Sockets, devices and the like give nil.
func Describe(p, rel string) (*wire.File, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		link, err := os.Readlink(p)
		return &wire.File{Path: rel, Link: link}, err
	}
	if !st.Mode().IsRegular() {
		return nil, nil
	}
	hash, err := HashFile(p)
	if err != nil {
		return nil, err
	}
	return &wire.File{Path: rel, Mode: uint32(st.Mode().Perm()), Size: st.Size(),
		Time: st.ModTime().UnixNano(), Hash: hash}, nil
}

func (m Manifest) Sort() { sort.Slice(m, func(i, j int) bool { return m[i].Path < m[j].Path }) }

// Size is how many bytes the files under a directory take.
func Size(dir string) (sum int64) {
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if st, err := d.Info(); err == nil {
				sum += st.Size()
			}
		}
		return nil
	})
	return sum
}

// Move makes a tree of the files of the manifest and takes them out of the store: big files are
// not kept twice. Nobody is meant to write to them; Intact finds out when somebody did.
func (s Store) Move(dir string, m Manifest) error {
	if err := m.Check(); err != nil {
		return err
	}
	first := map[string]string{}
	for _, f := range m {
		p := filepath.Join(dir, f.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if f.Link != "" {
			if err := os.Symlink(f.Link, p); err != nil {
				return err
			}
			continue
		}
		if !valid(f.Hash) {
			return fmt.Errorf("bad hash of %q", f.Path)
		}
		var err error
		if twin, ok := first[f.Hash]; ok {
			err = Copy(twin, p)
		} else {
			err = os.Rename(s.path(f.Hash), p)
			first[f.Hash] = p
		}
		if err != nil {
			return err
		}
		t := time.Unix(0, f.Time)
		if err := os.Chtimes(p, t, t); err != nil {
			return err
		}
		if err := os.Chmod(p, 0o444|fs.FileMode(f.Mode)&0o111); err != nil {
			return err
		}
	}
	return nil
}

// Intact tells whether the files that Move put there are as they were.
func (m Manifest) Intact(dir string) bool {
	for _, f := range m {
		st, err := os.Lstat(filepath.Join(dir, f.Path))
		if err != nil || f.Link == "" && (st.Size() != f.Size || st.ModTime().UnixNano() != f.Time) {
			return false
		}
	}
	return true
}
