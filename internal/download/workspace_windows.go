package download

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func lockWorkspace(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}

func promote(root *os.Root, partial, final string) error {
	from, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), partial))
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), final))
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}

// Windows has no directory fsync. Revisit cleaned rows at restart to account
// for a directory entry whose removal did not survive a power loss.
func syncDeletion(_ *os.Root) error { return nil }
