//go:build unix

package download

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockWorkspace(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}

func promote(root *os.Root, partial, final string) error {
	if err := root.Rename(partial, final); err != nil {
		return err
	}
	return syncDeletion(root)
}

func syncDeletion(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
