package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// Sent tells how much of the project had to go to the server.
type Sent struct {
	Files int
	Bytes int64
}

// Send brings the project to the server: only the files that are not there. The hash names the
// list of files.
func (l *Link) Send(ctx context.Context, list files.Manifest, data bool, source func(path string) string) (hash string, sent Sent, err error) {
	text, hash := list.Encode()
	where := map[string]wire.File{}
	for _, f := range list {
		where[f.Hash] = f
	}
	counted := map[string]bool{}
	err = l.Do(ctx, func(s *wire.Session) error {
		var have wire.HaveReply
		if err := s.Call(wire.Have, wire.HaveRequest{Manifest: hash, Data: data}, &have); err != nil || have.Have {
			return err
		}
		var want []wire.Want
		if err := s.Call(wire.Missing, list, &want); err != nil {
			return err
		}
		st, err := s.Open(wire.Put, wire.Empty{})
		if err != nil {
			return err
		}
		defer st.Close()
		for _, w := range want {
			f, ok := where[w.Hash]
			if !ok {
				return fmt.Errorf("the server asks for a file that is not in the project")
			}
			if !counted[w.Hash] {
				counted[w.Hash] = true
				sent.Files++
			}
			n, err := sendFile(st, source(f.Path), f, w.Offset)
			sent.Bytes += n
			if err != nil {
				return err
			}
			l.Progress()
		}
		// The list goes last: a server that has it has everything.
		if err := st.Put(wire.BlobHead{Hash: hash, Size: int64(len(text))}); err != nil {
			return err
		}
		if _, err := st.Write(text); err != nil {
			return err
		}
		if err := st.Send(wire.BlobHead{}); err != nil {
			return err
		}
		return st.Result(nil)
	})
	if wire.IsKind(err, wire.KindChanged) {
		err = ErrChanging
	}
	return hash, sent, err
}

// ErrChanging means a file changed while it was being sent; the list has to be made again.
var ErrChanging = errors.New("a file changed while it was being sent")

func sendFile(st *wire.Stream, path string, f wire.File, offset int64) (int64, error) {
	in, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrChanging, err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil || info.Size() != f.Size || info.ModTime().UnixNano() != f.Time {
		return 0, fmt.Errorf("%w: %s", ErrChanging, f.Path)
	}
	if _, err := in.Seek(offset, io.SeekStart); err != nil {
		return 0, err
	}
	size := f.Size - offset
	if err := st.Put(wire.BlobHead{Hash: f.Hash, Offset: offset, Size: size}); err != nil {
		return 0, err
	}
	n, err := io.CopyN(st, in, size)
	if errors.Is(err, io.EOF) {
		return n, fmt.Errorf("%w: %s", ErrChanging, f.Path)
	}
	return n, err
}

// Fetched is a result that came to the laptop, or did not and why.
type Fetched struct {
	Path string `json:"path"`
	Size int64  `json:"size,omitempty"`
	Hash string `json:"sha256,omitempty"`
	Left string `json:"left,omitempty"` // why it was not written
}

// Take says which results may be written.
type Take struct {
	Get     []string               // what the caller asked for; nil when this laptop does not know
	Guarded func(path string) bool // what must not be replaced; nil: everything may be
}

// ofGit tells that a path belongs to git itself. A hook or a setting written there would be a
// program that runs on the laptop.
func ofGit(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}

// leads tells where a path leads when there are links among its directories. The rules for results
// are about that place too.
func leads(dir, p string) (string, error) {
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	parent, rest := filepath.Dir(p), filepath.Base(p)
	for {
		at, err := filepath.EvalSymlinks(filepath.Join(base, parent))
		if err == nil {
			rel, err := filepath.Rel(base, at)
			return filepath.Join(rel, rest), err
		}
		if !errors.Is(err, fs.ErrNotExist) || parent == "." {
			return "", err
		}
		parent, rest = filepath.Dir(parent), filepath.Join(filepath.Base(parent), rest)
	}
}

// Fetch writes the results of a run into dir.
func (l *Link) Fetch(ctx context.Context, id, dir string, results []wire.File, take Take) ([]Fetched, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	// The server decides on the paths, so nothing may leave the directory.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var all []Fetched
	for _, f := range results {
		got := Fetched{Path: f.Path, Size: f.Size, Hash: f.Hash}
		if !filepath.IsLocal(f.Path) || filepath.Clean(f.Path) != f.Path {
			return all, fmt.Errorf("the server gave the bad path %q", f.Path)
		}
		at, err := leads(dir, f.Path)
		if err != nil {
			return all, err
		}
		if ofGit(f.Path) || ofGit(at) {
			got.Left = "nothing is written into .git"
			all = append(all, got)
			continue
		}
		if take.Get != nil && !files.Rooted(take.Get).Match(f.Path) {
			got.Left = "nobody asked for it"
			all = append(all, got)
			continue
		}
		if old, err := files.Describe(filepath.Join(dir, f.Path), f.Path); err == nil && old != nil {
			if old.Hash == f.Hash && old.Link == f.Link {
				all = append(all, got)
				continue
			}
			if take.Guarded != nil && (take.Guarded(f.Path) || take.Guarded(at)) {
				got.Left = "it is a file of the project; use --overwrite or --to"
				all = append(all, got)
				continue
			}
		}
		if err := l.fetch(ctx, id, root, f); err != nil {
			return all, fmt.Errorf("%s: %w", f.Path, err)
		}
		all = append(all, got)
	}
	return all, nil
}

func (l *Link) fetch(ctx context.Context, id string, root *os.Root, f wire.File) error {
	if err := root.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
		return err
	}
	if f.Link != "" {
		root.Remove(f.Path)
		return root.Symlink(f.Link, f.Path)
	}
	tmp := f.Path + ".offlap-" + randomName(6) // somebody else may wait for the same run
	out, err := root.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	defer out.Close()
	at := int64(0)
	err = l.Do(ctx, func(s *wire.Session) error {
		st, err := s.Open(wire.Get, wire.GetRequest{ID: id, Path: f.Path, Offset: at})
		if err != nil {
			return err
		}
		defer st.Close()
		if err := st.Result(nil); err != nil {
			return err
		}
		n, err := io.Copy(out, io.LimitReader(st, f.Size-at))
		at += n
		if n > 0 {
			l.Progress()
		}
		if err == nil && at < f.Size {
			return fmt.Errorf("%w: the file ended early", wire.ErrLost)
		}
		return err
	})
	if err != nil {
		return err
	}
	if hash, err := files.HashFile(out.Name()); err != nil || hash != f.Hash {
		return fmt.Errorf("the file arrived damaged: its SHA-256 is not the one on the server")
	}
	if err := out.Chmod(os.FileMode(f.Mode)); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	t := time.Unix(0, f.Time)
	root.Chtimes(tmp, t, t)
	return root.Rename(tmp, f.Path)
}

// Follow copies the output of a run to out from the offset and returns where it stopped. It ends
// with the run.
func (l *Link) Follow(ctx context.Context, q wire.LogsRequest, out io.Writer) (int64, error) {
	if q.Grep != "" || q.Tail > 0 && !q.Follow {
		// A repeated answer begins from its start, so only a whole one is shown.
		var whole bytes.Buffer
		var from wire.LogsReply
		err := l.Do(ctx, func(s *wire.Session) error {
			whole.Reset()
			st, err := s.Open(wire.Logs, q)
			if err != nil {
				return err
			}
			defer st.Close()
			if err := st.Result(&from); err != nil {
				return err
			}
			_, err = whole.ReadFrom(st)
			return err
		})
		n := int64(0)
		if err == nil {
			n, err = whole.WriteTo(out)
		}
		return from.At + n, err
	}
	err := l.Do(ctx, func(s *wire.Session) error {
		st, err := s.Open(wire.Logs, q)
		if err != nil {
			return err
		}
		defer st.Close()
		var from wire.LogsReply
		if err := st.Result(&from); err != nil {
			return err
		}
		q.Offset, q.Tail = from.At, 0
		buf := make([]byte, 32<<10)
		for {
			n, err := st.Read(buf)
			if n > 0 {
				l.Progress()
				q.Offset += int64(n)
				if _, err := out.Write(buf[:n]); err != nil {
					return err
				}
			}
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
		}
	})
	return q.Offset, err
}

// Watch calls f with every change of the run until it is done.
func (l *Link) Watch(ctx context.Context, id string, f func(*wire.Status) error) (*wire.Status, error) {
	var last *wire.Status
	err := l.Do(ctx, func(s *wire.Session) error {
		st, err := s.Open(wire.Watch, wire.RunRequest{ID: id})
		if err != nil {
			return err
		}
		defer st.Close()
		for {
			var now wire.Status
			if err := st.Result(&now); err != nil {
				return err
			}
			l.Progress()
			last = &now
			if err := f(last); err != nil {
				return err
			}
			if now.State == wire.Done {
				return nil
			}
		}
	})
	return last, err
}
