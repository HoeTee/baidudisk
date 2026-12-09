package download

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Node is one catalog resource. Each child query must return at most the
// requested number of immediate children, including unsupported nodes.
type Node struct {
	Name   string
	File   contract.FileID
	Folder contract.FolderID
}

type SelectedFile struct {
	Path string
	ID   contract.FileID
}

// Expand traverses the selected forest inside the caller's catalog snapshot.
// Query one extra node to distinguish an exactly full budget from truncation.
func Expand(roots []Node, children func(contract.FolderID, int) ([]Node, error), limits Limits) ([]SelectedFile, error) {
	type frame struct {
		node   Node
		prefix string
		depth  int
	}
	if len(roots) > limits.MaxNodes {
		return nil, ErrLimit
	}
	stack := make([]frame, 0, len(roots))
	for _, root := range roots {
		stack = append(stack, frame{node: root, depth: 1})
	}
	remaining := limits.MaxNodes - len(roots)
	files := []SelectedFile{}
	paths := make(map[string]struct{})
	fold := cases.Fold()
	for len(stack) > 0 {
		next := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if next.depth > limits.MaxDepth {
			return nil, ErrLimit
		}
		if !safeComponent(next.node.Name) || (next.node.File == "") == (next.node.Folder == "") {
			return nil, ErrInvalid
		}
		path := next.prefix + next.node.Name
		if len(path) > 4096 {
			return nil, ErrLimit
		}
		key := norm.NFC.String(fold.String(path))
		if _, duplicate := paths[key]; duplicate {
			return nil, ErrInvalid
		}
		paths[key] = struct{}{}
		if next.node.File != "" {
			if !uuidPattern.MatchString(string(next.node.File)) {
				return nil, ErrInvalid
			}
			if len(files) == limits.MaxEntries {
				return nil, ErrLimit
			}
			files = append(files, SelectedFile{Path: path, ID: next.node.File})
			continue
		}
		if !uuidPattern.MatchString(string(next.node.Folder)) {
			return nil, ErrInvalid
		}
		nodes, err := children(next.node.Folder, remaining+1)
		if err != nil {
			return nil, err
		}
		if len(nodes) > remaining {
			return nil, ErrLimit
		}
		remaining -= len(nodes)
		for _, node := range nodes {
			stack = append(stack, frame{node: node, prefix: path + "/", depth: next.depth + 1})
		}
	}
	slices.SortFunc(files, func(a, b SelectedFile) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}

func safeComponent(name string) bool {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) ||
		strings.ContainsAny(name, "/\\:<>|\"?*") || strings.ContainsFunc(name, unicode.IsControl) ||
		strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	base, _, _ := strings.Cut(strings.ToUpper(name), ".")
	base = strings.TrimRight(base, " ")
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	for _, prefix := range []string{"COM", "LPT"} {
		if suffix, ok := strings.CutPrefix(base, prefix); ok && suffix != "" &&
			strings.Contains("123456789¹²³", suffix) && utf8.RuneCountInString(suffix) == 1 {
			return false
		}
	}
	return true
}

func Freeze(files []SelectedFile, entries []Entry, limits Limits) (Manifest, error) {
	if len(files) != len(entries) {
		return Manifest{}, ErrUnavailable
	}
	manifest := Manifest{Format: 1, Entries: make([]Entry, len(files))}
	for i, selected := range files {
		entry := entries[i]
		if entry.Version.FileID != selected.ID {
			return Manifest{}, ErrUnavailable
		}
		entry.Path = selected.Path
		manifest.Entries[i] = entry
	}
	return manifest, manifest.validate(limits)
}

func (m Manifest) validate(limits Limits) error {
	if m.Format != 1 || m.Entries == nil {
		return ErrInvalid
	}
	if len(m.Entries) > limits.MaxEntries {
		return ErrLimit
	}
	// Distinguish a file from an implicit directory and reject collisions on
	// case-insensitive extractors while retaining the original spelling.
	paths := make(map[string]string)
	fold := cases.Fold()
	var bytes int64
	for i, entry := range m.Entries {
		if i > 0 && m.Entries[i-1].Path >= entry.Path {
			return ErrInvalid
		}
		parts := strings.Split(entry.Path, "/")
		if len(parts) > limits.MaxDepth || len(entry.Path) > 4096 {
			return ErrLimit
		}
		prefix := ""
		for j, part := range parts {
			if !safeComponent(part) {
				return ErrInvalid
			}
			prefix += part
			key := norm.NFC.String(fold.String(prefix))
			if j == len(parts)-1 {
				if _, used := paths[key]; used {
					return ErrInvalid
				}
				paths[key] = ""
			} else {
				if previous, used := paths[key]; used && previous != prefix {
					return ErrInvalid
				}
				paths[key] = prefix
				prefix += "/"
			}
		}
		v := entry.Version
		if !uuidPattern.MatchString(string(v.ID)) || !uuidPattern.MatchString(string(v.FileID)) ||
			v.Object.Backend == "" || v.Object.Key == "" || v.SizeBytes < 0 {
			return ErrInvalid
		}
		if v.SizeBytes > limits.MaxInputBytes-bytes {
			return ErrLimit
		}
		bytes += v.SizeBytes
	}
	return nil
}
