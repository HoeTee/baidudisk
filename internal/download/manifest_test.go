package download_test

import (
	"errors"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
)

func TestArchiveSelectionBounds(t *testing.T) {
	folder := contract.FolderID(download.NewID())
	a, b := contract.FileID(download.NewID()), contract.FileID(download.NewID())
	roots := []download.Node{{Name: "资料", Folder: folder}}
	limits := download.DefaultLimits()
	limits.MaxNodes = 3
	limits.MaxEntries = 2
	limits.MaxDepth = 2
	limits.MaxInputBytes = 9
	children := func(id contract.FolderID, limit int) ([]download.Node, error) {
		if id != folder || limit != 3 {
			t.Fatalf("directory query lacks the expected sentinel bound: %s, %d", id, limit)
		}
		return []download.Node{{Name: "z.txt", File: a}, {Name: "a.txt", File: b}}, nil
	}
	files, err := download.Expand(roots, children, limits)
	if err != nil || len(files) != 2 || files[0].Path != "资料/a.txt" || files[1].Path != "资料/z.txt" {
		t.Fatalf("wrong exact-limit selection: %+v %v", files, err)
	}
	entries := []download.Entry{
		{Version: contract.Version{ID: contract.VersionID(download.NewID()), FileID: b, Object: contract.ObjectRef{Backend: "fixture", Key: "b"}, SizeBytes: 4}},
		{Version: contract.Version{ID: contract.VersionID(download.NewID()), FileID: a, Object: contract.ObjectRef{Backend: "fixture", Key: "a"}, SizeBytes: 5}},
	}
	manifest, err := download.Freeze(files, entries, limits)
	if err != nil || manifest.Format != 1 || manifest.Entries[1].Version != entries[1].Version {
		t.Fatalf("wrong exact-limit manifest: %+v %v", manifest, err)
	}
	entries[1].Version.SizeBytes++
	if _, err = download.Freeze(files, entries, limits); !errors.Is(err, download.ErrLimit) {
		t.Fatalf("extra input byte was admitted: %v", err)
	}
	limits.MaxEntries--
	if _, err = download.Expand(roots, children, limits); !errors.Is(err, download.ErrLimit) {
		t.Fatalf("extra archive entry was admitted: %v", err)
	}
	limits.MaxEntries++
	limits.MaxDepth--
	if _, err = download.Expand(roots, children, limits); !errors.Is(err, download.ErrLimit) {
		t.Fatalf("extra depth was admitted: %v", err)
	}
	limits.MaxDepth++
	limits.MaxNodes--
	if _, err = download.Expand(roots, func(_ contract.FolderID, limit int) ([]download.Node, error) {
		if limit != 2 {
			t.Fatalf("query fetched more than the remaining bound plus one: %d", limit)
		}
		return []download.Node{{Name: "a", File: a}, {Name: "b", File: b}}, nil
	}, limits); !errors.Is(err, download.ErrLimit) {
		t.Fatalf("extra traversal node was admitted: %v", err)
	}
}

func TestArchivePathSafety(t *testing.T) {
	limits := download.DefaultLimits()
	for _, name := range []string{"../escape", "/absolute", "C:\\target", "x\\nested", ".", "..", "NUL.txt", "a.txt.", "x\x00y", ""} {
		t.Run(name, func(t *testing.T) {
			roots := []download.Node{{Name: name, File: contract.FileID(download.NewID())}}
			if _, err := download.Expand(roots, nil, limits); !errors.Is(err, download.ErrInvalid) {
				t.Fatalf("unsafe member name was accepted: %q, %v", name, err)
			}
		})
	}
	for _, names := range [][2]string{{"Same.txt", "same.txt"}, {"café.txt", "cafe\u0301.txt"}} {
		roots := []download.Node{
			{Name: names[0], File: contract.FileID(download.NewID())},
			{Name: names[1], File: contract.FileID(download.NewID())},
		}
		if _, err := download.Expand(roots, nil, limits); !errors.Is(err, download.ErrInvalid) {
			t.Fatalf("ambiguous member names were accepted: %q, %v", names, err)
		}
	}
}
