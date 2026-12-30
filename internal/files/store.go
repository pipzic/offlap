// Package files moves the files of a project: lists and hashes them on the laptop, keeps them by
// content on the server and lays them out in the directory of a run.
package files

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pipzic/offlap/internal/wire"
)

// Manifest is the list of files of a project, sorted by path.
type Manifest []wire.File

func (m Manifest) Encode() (data []byte, hash string) {
	data, _ = json.Marshal(m)
	return data, HashBytes(data)
}

func HashBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Store keeps files by the hash of their content.
type Store struct{ Dir string }

func (s Store) path(hash string) string { return filepath.Join(s.Dir, hash[:2], hash) }
func (s Store) part(hash string) string { return filepath.Join(s.Dir, "part", hash) }

func valid(hash string) bool {
	_, err := hex.DecodeString(hash)
	return err == nil && len(hash) == 2*sha256.Size
}

func (s Store) Has(hash string) bool {
	if !valid(hash) {
		return false
	}
	_, err := os.Stat(s.path(hash))
	return err == nil
}

// Use marks a file as needed, so that the cleaning leaves it. A file of another size is what a loss
// of power left; it goes.
func (s Store) Use(hash string, size int64) bool {
	if !valid(hash) {
		return false
	}
	st, err := os.Stat(s.path(hash))
	if err != nil {
		return false
	}
	if size >= 0 && st.Size() != size {
		os.Remove(s.path(hash))
		return false
	}
	now := time.Now()
	return os.Chtimes(s.path(hash), now, now) == nil
}

func (s Store) Read(hash string) ([]byte, error) {
	if !valid(hash) {
		return nil, fmt.Errorf("bad hash %q", hash)
	}
	return os.ReadFile(s.path(hash))
}

func (s Store) Manifest(hash string) (Manifest, error) {
	data, err := s.Read(hash)
	if err != nil {
		return nil, err
	}
	if HashBytes(data) != hash {
		os.Remove(s.path(hash))
		return nil, fmt.Errorf("the list of files %s is damaged", hash)
	}
	var m Manifest
	return m, json.Unmarshal(data, &m)
}

// Offset is how much of an interrupted file has arrived.
func (s Store) Offset(hash string) int64 {
	if !valid(hash) {
		return 0
	}
	st, err := os.Stat(s.part(hash))
	if err != nil {
		return 0
	}
	return st.Size()
}

// Put appends size bytes to the file and, when it is whole, takes it into the store. An
// interrupted file stays for the next try. All size bytes are read even if they are not needed.
func (s Store) Put(hash string, offset, size int64, r io.Reader) error {
	body := io.LimitReader(r, size)
	skip := func(err error) error {
		if _, e := io.Copy(io.Discard, body); e != nil {
			return e
		}
		return err
	}
	if !valid(hash) {
		return skip(fmt.Errorf("bad hash %q", hash))
	}
	if err := os.MkdirAll(filepath.Join(s.Dir, "part"), 0o700); err != nil {
		return skip(err)
	}
	f, err := os.OpenFile(s.part(hash), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return skip(err)
	}
	defer f.Close()
	// Another connection may be sending the same file.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return skip(err)
	}
	if s.Has(hash) {
		os.Remove(s.part(hash))
		return skip(nil)
	}
	st, err := f.Stat()
	if err != nil {
		return skip(err)
	}
	if st.Size() < offset {
		return skip(errors.New("the part of the file that arrived earlier is gone"))
	}
	if err := f.Truncate(offset); err != nil {
		return skip(err)
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, offset)); err != nil {
		return skip(err)
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return skip(err)
	}
	n, err := io.Copy(io.MultiWriter(f, h), body)
	if err != nil {
		return skip(err)
	}
	if n < size {
		return io.ErrUnexpectedEOF
	}
	if hex.EncodeToString(h.Sum(nil)) != hash {
		// The file was changed on the laptop while it was being sent.
		os.Remove(s.part(hash))
		return fmt.Errorf("%w: %s", ErrChanged, hash)
	}
	if err := os.MkdirAll(filepath.Dir(s.path(hash)), 0o700); err != nil {
		return err
	}
	return os.Rename(s.part(hash), s.path(hash))
}

// ErrChanged means the bytes are not the ones the hash promised.
var ErrChanged = errors.New("the content does not match its hash")
