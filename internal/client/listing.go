package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// Files that hold secrets are not sent even when git tracks them, unless `include` names them.
var secret = files.NewGlobs([]string{
	".env", ".env.*", "*.pem", "*.key", "*.ppk", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.kdbx", "*.token",
	"id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*", ".netrc", ".npmrc", ".pypirc", ".git-credentials",
	"*credentials*.json", "client_secret*.json", "service-account*.json", "*.tfstate", "*.tfstate.*",
	".aws", ".ssh", ".kube", "kubeconfig", "*.kubeconfig", "**/.docker/config.json",
})

var notSecret = files.NewGlobs([]string{".env.example", ".env.sample", ".env.template", ".env.dist", "*.pub"})

// looksSecret looks at the name of a file. A key of SSH can have any name after "id_".
func looksSecret(p string) bool {
	p = strings.ToLower(p)
	name := p[strings.LastIndexByte(p, '/')+1:]
	key := strings.HasPrefix(name, "id_") && !strings.Contains(name, ".")
	return (key || secret.Match(p)) && !notSecret.Match(p)
}

var pemBlock = regexp.MustCompile(`-----BEGIN ([^-]*)-----`)

// publicPEM tells whether only public keys and certificates are in a file.
func publicPEM(path string) bool {
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 || !strings.HasSuffix(strings.ToLower(path), ".pem") {
		return false
	}
	text, err := os.ReadFile(path)
	blocks := pemBlock.FindAllSubmatch(text, -1)
	for _, b := range blocks {
		if kind := string(b[1]); kind != "PUBLIC KEY" && kind != "RSA PUBLIC KEY" && kind != "CERTIFICATE" {
			return false
		}
	}
	return err == nil && len(blocks) > 0 && !bytes.Contains(text, []byte("PRIVATE"))
}

// Files that only make sense on the machine that made them. Sent only when git tracks them.
var local = files.NewGlobs([]string{
	".git", ".DS_Store", "node_modules", ".venv", "venv", "__pycache__", ".pytest_cache", ".mypy_cache",
	".ruff_cache", ".tox", ".nox", ".terraform", ".gradle",
})

type Listing struct {
	Files   files.Manifest
	Secrets []string // tracked by git, but not sent

	root string
	from map[string]string // files that are not under the root
}

// Source tells where on the laptop a file is.
func (l *Listing) Source(path string) string {
	if p, ok := l.from[path]; ok {
		return p
	}
	return filepath.Join(l.root, path)
}

// Absent finds words of a command that name files of the project which stay on the laptop. expected
// are patterns of files the run has anyway or makes itself.
func (l *Listing) Absent(dir string, words, expected []string) (all []string) {
	sent, known := map[string]bool{}, files.NewGlobs(append([]string{"target"}, expected...))
	for _, f := range l.Files {
		sent[f.Path] = true
	}
	for _, w := range words {
		p := filepath.ToSlash(filepath.Join(dir, w))
		if filepath.IsAbs(w) || !filepath.IsLocal(p) || sent[p] || local.Match(p) || known.Match(p) || slices.Contains(all, p) {
			continue
		}
		if st, err := os.Stat(filepath.Join(l.root, p)); err == nil && st.Mode().IsRegular() {
			all = append(all, p)
		}
	}
	return all
}

// Secret tells whether a file looks like one that holds secrets.
func Secret(path string) bool { return looksSecret(path) }

// List finds the files of the project that go to the server: what git would commit now, tracked or
// not, without secrets.
func List(root string, include, exclude []string, history bool) (*Listing, error) {
	tracked, others, err := gitFiles(root)
	if err != nil {
		return nil, err
	}
	in, out := files.NewGlobs(include), files.NewGlobs(exclude)
	l := &Listing{root: root, from: map[string]string{}}
	seen := map[string]bool{}
	var paths []string
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, p := range tracked {
		switch {
		case in.Match(p):
			add(p)
		case out.Match(p):
		case looksSecret(p) && !publicPEM(filepath.Join(root, p)):
			l.Secrets = append(l.Secrets, p)
		default:
			add(p)
		}
	}
	for _, p := range others {
		if in.Match(p) || !out.Match(p) && !local.Match(p) && !looksSecret(p) {
			add(p)
		}
	}
	named, err := included(root, include)
	if err != nil {
		return nil, err
	}
	for _, p := range named {
		add(p)
	}
	if l.Files, err = hashAll(root, paths); err == nil && history {
		err = l.addGit(root)
	}
	return l, err
}

// included finds the files `include` names, also those git ignores.
func included(root string, include []string) ([]string, error) {
	var found, walk []string
	for _, p := range include {
		if strings.ContainsAny(p, "*?") {
			walk = append(walk, p)
			continue
		}
		p = strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/")
		if !filepath.IsLocal(p) {
			return nil, fmt.Errorf("include: %q is outside the project; files from other places go through `data`", p)
		}
		for d := filepath.Dir(p); d != "."; d = filepath.Dir(d) {
			if st, err := os.Lstat(filepath.Join(root, d)); err == nil && st.Mode()&fs.ModeSymlink != 0 {
				return nil, fmt.Errorf("include: %q goes through the link %q; name the place it leads to", p, d)
			}
		}
		err := filepath.WalkDir(filepath.Join(root, p), func(q string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				rel, _ := filepath.Rel(root, q)
				found = append(found, rel)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(walk) == 0 {
		return found, nil
	}
	globs, all := files.NewGlobs(walk), strings.Join(walk, "\n")
	err := filepath.WalkDir(root, func(q string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, q)
		if d.IsDir() {
			if rel != "." && local.Match(d.Name()) && !strings.Contains(all, d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if globs.Match(rel) {
			found = append(found, rel)
		}
		return nil
	})
	return found, err
}

func git(dir string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir = dir
	// Looking at a repository must not change it.
	c.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	var errs bytes.Buffer
	c.Stderr = &errs
	out, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errs.String()))
	}
	return string(out), nil
}

func split(out string) []string {
	return slices.DeleteFunc(strings.Split(out, "\x00"), func(s string) bool { return s == "" })
}

func gitFiles(root string) (tracked, others []string, err error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, nil, fmt.Errorf("git is not installed; offlap uses it to find the files of a project")
	}
	if _, err := git(root, "rev-parse", "--git-dir"); err != nil {
		return plainFiles(root)
	}
	out, err := git(root, "ls-files", "-z", "--cached")
	if err != nil {
		return nil, nil, err
	}
	tracked = split(out)
	if out, err = git(root, "ls-files", "-z", "--others", "--exclude-standard"); err != nil {
		return nil, nil, err
	}
	others = split(out)
	// A submodule or a repository inside this one is listed as a directory.
	expand := func(list []string) (files []string, err error) {
		for _, p := range list {
			p = strings.TrimSuffix(p, "/")
			st, err := os.Lstat(filepath.Join(root, p))
			if err != nil {
				continue // deleted, but still in the index
			}
			if !st.IsDir() {
				files = append(files, p)
				continue
			}
			if _, err := os.Stat(filepath.Join(root, p, ".git")); err != nil {
				continue // a submodule that was not checked out
			}
			a, b, err := gitFiles(filepath.Join(root, p))
			if err != nil {
				return nil, err
			}
			for _, q := range append(a, b...) {
				files = append(files, p+"/"+q)
			}
		}
		return files, nil
	}
	if tracked, err = expand(tracked); err != nil {
		return nil, nil, err
	}
	others, err = expand(others)
	return tracked, others, err
}

// plainFiles lists a directory without a repository. An empty one beside it makes git follow
// .gitignore there too.
func plainFiles(root string) (tracked, others []string, err error) {
	tmp, err := os.MkdirTemp("", "offlap-git-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmp)
	if _, err := git(tmp, "init", "-q", "--bare"); err != nil {
		return nil, nil, err
	}
	out, err := git(root, "--git-dir="+tmp, "--work-tree=.", "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, nil, err
	}
	for _, p := range split(out) {
		if !strings.HasSuffix(p, "/") {
			others = append(others, p)
			continue
		}
		a, b, err := gitFiles(filepath.Join(root, p))
		if err != nil {
			return nil, nil, err
		}
		for _, q := range append(a, b...) {
			others = append(others, p+q)
		}
	}
	return nil, others, nil
}

// known is what the cache remembers of a file: when none of it changed, the content did not.
type known struct {
	Size, Time, Change int64
	Inode              uint64
	Hash               string
}

func hashAll(root string, paths []string) (files.Manifest, error) {
	cacheFile := ""
	if dir, err := os.UserCacheDir(); err == nil {
		cacheFile = filepath.Join(dir, "offlap", "hashes-"+files.HashBytes([]byte(root))[:16]+".json")
	}
	old := map[string]known{}
	if data, err := os.ReadFile(cacheFile); err == nil {
		json.Unmarshal(data, &old)
	}
	found := make([]*wire.File, len(paths))
	marks := make([]known, len(paths))
	errs := make([]error, len(paths))
	var wg sync.WaitGroup
	next := make(chan int)
	for range runtime.NumCPU() {
		wg.Go(func() {
			for i := range next {
				found[i], marks[i], errs[i] = describe(root, paths[i], old[paths[i]])
			}
		})
	}
	for i := range paths {
		next <- i
	}
	close(next)
	wg.Wait()

	var m files.Manifest
	fresh := make(map[string]known, len(paths))
	recent := time.Now().Add(-2 * time.Second).UnixNano()
	for i, f := range found {
		if errs[i] != nil {
			return nil, fmt.Errorf("%w (leave the file out with --exclude)", errs[i])
		}
		if f == nil {
			continue
		}
		m = append(m, *f)
		// A file that was changed a moment ago can change again within one tick of the clock.
		if f.Hash != "" && marks[i].Change < recent {
			fresh[f.Path] = marks[i]
		}
	}
	m.Sort()
	if data, err := json.Marshal(fresh); err == nil && cacheFile != "" {
		os.MkdirAll(filepath.Dir(cacheFile), 0o700)
		writeFile(cacheFile, data)
	}
	return m, nil
}

func describe(root, rel string, was known) (*wire.File, known, error) {
	p := filepath.Join(root, rel)
	st, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return nil, known{}, nil
	}
	if err != nil {
		return nil, known{}, err
	}
	now := known{Size: st.Size(), Time: st.ModTime().UnixNano()}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		now.Inode, now.Change = uint64(sys.Ino), changed(sys)
	}
	now.Hash = was.Hash
	if st.Mode().IsRegular() && was.Hash != "" && now == was {
		return &wire.File{Path: rel, Mode: uint32(st.Mode().Perm()), Size: now.Size, Time: now.Time, Hash: was.Hash}, now, nil
	}
	f, err := files.Describe(p, rel)
	if f != nil {
		now.Hash = f.Hash
	}
	return f, now, err
}

// writeFile replaces a file at once, so that two offlaps do not mix their halves.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Guarded tells which files in dir a result must not replace: those of the project and those that
// look like secrets. included are patterns of files that git ignores and the project needs all the
// same. In another directory, one the caller named, only what git tracks belongs to a project.
func Guarded(dir string, named bool, included []string) (func(path string) bool, error) {
	mine := map[string]bool{}
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		inside := true
		if named {
			_, err := git(dir, "rev-parse", "--git-dir")
			inside = err == nil
		}
		if inside {
			tracked, others, err := gitFiles(dir)
			if err != nil {
				return nil, err
			}
			if named {
				others = nil
			}
			for _, p := range append(tracked, others...) {
				mine[strings.ToLower(p)] = true // two spellings can be one file
			}
		}
	}
	more := files.NewGlobs(included)
	return func(p string) bool { return mine[strings.ToLower(p)] || looksSecret(p) || !named && more.Match(p) }, nil
}
