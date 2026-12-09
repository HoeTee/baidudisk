//go:build unix

package objectstore

import (
	"errors"
	"os"
)

func promote(root *os.Root, partial, name string) error {
	if err := root.Link(partial, name); err != nil {
		return err
	}
	return syncDirectory(root)
}

func syncDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func retire(root *os.Root, name string) error {
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(root)
}
