package files

import (
	"os"

	"golang.org/x/sys/unix"
)

// clone makes a copy that shares the blocks with the original until one of them changes.
// It works on Btrfs, XFS and the like.
func clone(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	if err := unix.IoctlFileClone(int(out.Fd()), int(in.Fd())); err != nil {
		os.Remove(to)
		return err
	}
	return nil
}
