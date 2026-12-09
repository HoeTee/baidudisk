package objectstore

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func promote(root *os.Root, partial, name string) error {
	from, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), partial))
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), name))
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}

func syncDirectory(_ *os.Root) error { return nil }

func retire(root *os.Root, name string) error {
	retired := ".retired-" + name
	if err := promote(root, name, retired); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := root.Remove(retired); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
