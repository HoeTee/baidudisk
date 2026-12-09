package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Paths struct {
	Objects  string
	Staging  string
	Archives string
	Static   string
}

func PreparePaths(paths Paths) (Paths, error) {
	if paths.Archives == "" && paths.Staging != "" {
		paths.Archives = paths.Staging + "-archives"
	}
	for _, entry := range []struct {
		name string
		path *string
	}{
		{"OXICLOUD_STORAGE_PATH", &paths.Objects},
		{"OXICLOUD_STAGING_PATH", &paths.Staging},
		{"OXICLOUD_ARCHIVE_PATH", &paths.Archives},
		{"OXICLOUD_STATIC_PATH", &paths.Static},
	} {
		if *entry.path == "" && entry.path == &paths.Static {
			continue
		}
		resolved, err := canonicalPath(*entry.path)
		if err != nil {
			return Paths{}, fmt.Errorf("%s: %w", entry.name, err)
		}
		*entry.path = resolved
	}
	dirs := []string{paths.Objects, paths.Staging, paths.Archives}
	if paths.Static != "" {
		dirs = append(dirs, paths.Static)
	}
	for index, dir := range dirs {
		for _, other := range dirs[:index] {
			if overlaps(dir, other) {
				return Paths{}, errors.New("object, staging, archive and static directories must be disjoint")
			}
		}
	}
	for _, entry := range []struct{ name, path string }{
		{"object", paths.Objects},
		{"staging", paths.Staging},
		{"archive", paths.Archives},
	} {
		if err := probeWritable(entry.path); err != nil {
			return Paths{}, fmt.Errorf("%s directory initialization: %w", entry.name, err)
		}
	}
	return paths, nil
}

func canonicalPath(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("directory path is required")
	}
	path, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("cannot resolve directory %q", path)
	}
	parent, err := canonicalPath(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func overlaps(first, second string) bool {
	return within(first, second) || within(second, first)
}

func within(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func probeWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".oxicloud-probe-*")
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString("oxicloud readiness\n")
	syncErr := file.Sync()
	closeErr := file.Close()
	removeErr := os.Remove(file.Name())
	return errors.Join(writeErr, syncErr, closeErr, removeErr)
}
