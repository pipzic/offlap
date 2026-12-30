package files

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pipzic/offlap/internal/wire"
)

func TestGlobs(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"*.whl", "dist/a.whl", true},
		{"*.whl", "a.whl.txt", false},
		{"dist/*.whl", "dist/a.whl", true},
		{"dist/*.whl", "dist/x/a.whl", false},
		{"dist/*.whl", "sub/dist/a.whl", false},
		{"dist/**/*.whl", "dist/a.whl", true},
		{"dist/**/*.whl", "dist/x/y/a.whl", true},
		{"/dist", "dist/x/y", true},
		{"/dist", "sub/dist/x", false},
		{"dist/", "sub/dist/x", true},
		{"./dist/x", "dist/x", true},
		{".env", "sub/.env", true},
		{".env", "sub/.environment", false},
		{"a?c", "abc", true},
		{"a?c", "a/c", false},
		{"a.c", "abc", false},
		{"[x]", "[x]", true},
		{"папка/*.txt", "папка/ü.txt", true},
	} {
		if got := NewGlobs([]string{c.pattern}).Match(c.path); got != c.want {
			t.Errorf("%q on %q: %v", c.pattern, c.path, got)
		}
	}
}

func TestPut(t *testing.T) {
	s := Store{t.TempDir()}
	text := "hello, world"
	hash := HashBytes([]byte(text))
	if err := s.Put(hash, 0, 12, strings.NewReader("hello")); err == nil || s.Has(hash) || s.Offset(hash) != 5 {
		t.Fatalf("an interrupted file: %v, has %v, offset %d", err, s.Has(hash), s.Offset(hash))
	}
	if err := s.Put(hash, 5, 7, strings.NewReader(text[5:])); err != nil || !s.Has(hash) {
		t.Fatalf("the rest: %v", err)
	}
	if got, _ := s.Read(hash); string(got) != text {
		t.Errorf("got %q", got)
	}
	other := HashBytes([]byte("other"))
	r := strings.NewReader("wrongNEXT")
	if err := s.Put(other, 0, 5, r); !errors.Is(err, ErrChanged) || s.Has(other) || s.Offset(other) != 0 {
		t.Errorf("wrong content was taken: %v", err)
	}
	if r.Len() != 4 {
		t.Errorf("%d bytes of the next file are left, want 4", r.Len())
	}
	if err := s.Put("../../x", 0, 4, r); err == nil || r.Len() != 0 {
		t.Errorf("a bad hash: %v", err)
	}
}

func TestLayout(t *testing.T) {
	s, dir := Store{t.TempDir()}, filepath.Join(t.TempDir(), "work")
	file := func(path, text string) wire.File {
		hash := HashBytes([]byte(text))
		if err := s.Put(hash, 0, int64(len(text)), strings.NewReader(text)); err != nil {
			t.Fatal(err)
		}
		return wire.File{Path: path, Hash: hash, Size: int64(len(text)), Mode: 0o644, Time: time.Unix(1e9, 0).UnixNano()}
	}
	write := func(path, text string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		var got []string
		filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
			if !d.IsDir() {
				rel, _ := filepath.Rel(dir, p)
				data, _ := os.ReadFile(p)
				got = append(got, rel+"="+string(data))
			}
			return nil
		})
		if strings.Join(got, " ") != want {
			t.Errorf("got %q, want %q", strings.Join(got, " "), want)
		}
	}
	keep := NewGlobs([]string{"node_modules"})
	one := Manifest{file("a", "1"), file("d/b", "2"), {Path: "link", Link: "a"}}
	if err := s.Layout(dir, one, nil, keep); err != nil {
		t.Fatal(err)
	}
	check("a=1 d/b=2 link=1")
	write("a", "changed by the run")
	write("d/junk", "x")
	write("node_modules/m", "kept")
	// "d" was a directory and is a file now, "e" is new.
	two := Manifest{file("a", "1"), file("d", "3"), file("e/f", "4")}
	if err := s.Layout(dir, two, one, keep); err != nil {
		t.Fatal(err)
	}
	check("a=1 d=3 e/f=4 node_modules/m=kept")
	if err := s.Layout(dir, Manifest{file("../out", "x")}, nil, nil); err == nil {
		t.Error("a path outside the directory was taken")
	}
}

func TestCollect(t *testing.T) {
	dir, to := t.TempDir(), t.TempDir()
	for _, p := range []string{"dist/a", "dist/x/b", "sub/dist/c", "r.xml"} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), []byte(p), 0o644)
	}
	found, unmatched, err := Collect(dir, to, []string{"dist", "*.xml", "no/*"})
	var got []string
	for _, f := range found {
		got = append(got, f.Path)
	}
	if err != nil || strings.Join(got, " ") != "dist/a dist/x/b r.xml" || strings.Join(unmatched, " ") != "no/*" {
		t.Errorf("%v %v %v", got, unmatched, err)
	}
}
