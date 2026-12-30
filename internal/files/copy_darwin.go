package files

import "golang.org/x/sys/unix"

// clone makes a copy that shares the blocks with the original until one of them changes.
func clone(from, to string) error { return unix.Clonefile(from, to, unix.CLONE_NOFOLLOW) }
