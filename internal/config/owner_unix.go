//go:build unix

package config

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// keepOwner gives the replacement the owner of the current file, so running a
// command as root does not lock the service account out of its own .env.
func keepOwner(path string, replacement *os.File) error {
	current, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	created, err := replacement.Stat()
	if err != nil {
		return err
	}
	want, ok := current.Sys().(*syscall.Stat_t)
	have, okCreated := created.Sys().(*syscall.Stat_t)
	if !ok || !okCreated || (want.Uid == have.Uid && want.Gid == have.Gid) {
		return nil
	}
	return replacement.Chown(int(want.Uid), int(want.Gid))
}

// makePrivate takes the access of other accounts away from an existing file. A
// file that belongs to somebody else or is mounted read-only cannot be changed
// by this process. It can still be used, so that does not prevent the start.
func makePrivate(path string) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 == 0 {
		return
	}
	os.Chmod(path, info.Mode().Perm()&0o700)
}
