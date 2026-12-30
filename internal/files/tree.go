package files

import (
	"errors"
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

// Keep is what stays in a directory though the manifest does not have it: what the patterns match
// and the paths with everything in them.
type Keep struct {
	Globs Globs
	Paths []string
}

// index lists the paths of the manifest and the directories they are in.
func (m Manifest) index() (want map[string]wire.File, dirs map[string]bool) {
	want, dirs = make(map[string]wire.File, len(m)), map[string]bool{".": true}
	for _, f := range m {
		want[f.Path] = f
		for d := path.Dir(f.Path); !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	return want, dirs
}

// Extra lists what dir has beside the files of the manifest: the topmost paths, not what is in them.
func (m Manifest) Extra(dir string) (extra []string) {
	want, dirs := m.index()
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(dir, p)
		if _, ok := want[rel]; ok || err != nil || d.IsDir() && dirs[rel] {
			return nil
		}
		extra = append(extra, rel)
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	return extra
}

// Layout brings dir to the state of the manifest: writes what is missing or different, removes the
// rest, leaves alone what keep covers. was is the manifest laid out there before, nil if unknown.
func (s Store) Layout(dir string, m, was Manifest, keep Keep) error {
	if err := m.Check(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	want, dirs := m.index()
	before := make(map[string]string, len(was))
	look := map[string]bool{} // directories to look into though the project does not have them
	given := map[string]bool{}
	stays := func(p string) bool {
		for d := p; d != "."; d = path.Dir(d) {
			if given[d] {
				return true
			}
		}
		return keep.Globs.Match(p)
	}
	for _, p := range keep.Paths {
		given[p] = true
		for d := path.Dir(p); d != "." && !look[d]; d = path.Dir(d) {
			look[d] = true
		}
	}
	for _, f := range was {
		before[f.Path] = f.Hash
		if stays(f.Path) { // files of the project were in a directory that is kept
			for d := path.Dir(f.Path); d != "." && !look[d]; d = path.Dir(d) {
				look[d] = stays(d)
			}
		}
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
		hash, ours := before[rel]
		switch {
		case wanted && ours && !d.IsDir() && hash == f.Hash && same(p, f) && (f.Link != "" || mode(p) == f.Mode):
			there[rel] = true
			return nil
		case d.IsDir() && dirs[rel]:
			return nil
		case !wanted && d.IsDir() && look[rel]:
			return nil
		case !wanted && !ours && stays(rel):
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

// same tells whether the file at p was not touched since it was put there.
func same(p string, f wire.File) bool {
	st, err := os.Lstat(p)
	if err != nil {
		return false
	}
	if f.Link != "" {
		target, err := os.Readlink(p)
		return err == nil && target == f.Link
	}
	return st.Mode().IsRegular() && st.Size() == f.Size && st.ModTime().UnixNano() == f.Time
}

func mode(p string) uint32 {
	st, err := os.Lstat(p)
	if err != nil {
		return 0
	}
	return uint32(st.Mode().Perm())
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

// Collect copies the files of dir that the patterns match into to and describes them. The notes
// tell what could not be brought.
func Collect(dir, to string, patterns []string) (found []wire.File, notes []string, err error) {
	hit := make([]bool, len(patterns))
	globs := Rooted(patterns)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(dir, p)
		if errors.Is(err, fs.ErrPermission) && rel != "." {
			// A command may close what it made, even for us when it was another user in a container.
			if globs.Match(rel) {
				notes = append(notes, rel+" is closed for reading, it was not brought back")
			}
			return fs.SkipDir
		}
		if err != nil || d.IsDir() {
			return err
		}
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
		if errors.Is(err, fs.ErrPermission) {
			notes = append(notes, rel+" is closed for reading, it was not brought back")
			return nil
		}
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
		if !ok && err == nil {
			notes = append(notes, fmt.Sprintf("no file matches %q, nothing to bring back for it", patterns[i]))
		}
	}
	return found, notes, err
}

// Rooted makes patterns relative to the project: "dist" is ./dist and not any dist inside.
func Rooted(patterns []string) Globs {
	out := make([]string, len(patterns))
	for i, p := range patterns {
		out[i] = "/" + strings.TrimPrefix(strings.TrimPrefix(p, "./"), "/")
	}
	return NewGlobs(out)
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

// Move makes a tree of the files of the manifest and takes them out of the store, so that big
// files are not kept twice; those that needed names stay there. Nobody is meant to write to the
// tree; Intact finds out when somebody did.
func (s Store) Move(dir string, m Manifest, needed map[string]bool) error {
	if err := m.Check(); err != nil {
		return err
	}
	var dirs []string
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
		from, again := first[f.Hash]
		if !again {
			from = s.path(f.Hash)
		}
		var err error
		if again || needed[f.Hash] {
			err = Copy(from, p)
		} else {
			err = os.Rename(from, p)
			first[f.Hash] = p
		}
		if err != nil {
			return err
		}
		if err := os.Chmod(p, 0o444|fs.FileMode(f.Mode)&0o111); err != nil {
			return err
		}
		t := time.Unix(0, f.Time)
		if err := os.Chtimes(p, t, t); err != nil {
			return err
		}
	}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && p != dir { // the time of the top one tells when it was used
			dirs = append(dirs, p)
		}
		return err
	})
	for _, d := range dirs {
		if err := os.Chmod(d, 0o555); err != nil {
			return err
		}
	}
	return nil
}

// Intact tells whether the files that Move put there are as they were. A tool may leave files of
// its own beside them.
func (m Manifest) Intact(dir string) bool {
	for _, f := range m {
		if !same(filepath.Join(dir, f.Path), f) {
			return false
		}
	}
	return true
}
