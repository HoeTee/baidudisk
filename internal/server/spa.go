package server

import (
	"errors"
	"net/http"
	"os"
	"path"
	"strings"
)

type SPA struct {
	root *os.Root
}

func OpenSPA(dir string) (*SPA, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat("index.html")
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		_ = root.Close()
		return nil, errors.New("SPA requires a nonempty index.html")
	}
	return &SPA{root: root}, nil
}

func (spa *SPA) Close() error {
	return spa.root.Close()
}

func (spa *SPA) LocaleCodes() ([]string, error) {
	dir, err := spa.root.Open("locales")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var codes []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && path.Ext(entry.Name()) == ".json" {
			codes = append(codes, strings.TrimSuffix(entry.Name(), ".json"))
		}
	}
	if len(codes) == 0 {
		return nil, errors.New("SPA requires packaged locales")
	}
	return codes, nil
}

func (spa *SPA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.Trim(r.URL.Path, "/")
	for segment := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(segment, ".") {
			http.NotFound(w, r)
			return
		}
	}
	if name != "" && spa.serveFile(w, r, name) {
		return
	}
	if spaRoute(name) && spa.serveFile(w, r, "index.html") {
		return
	}
	http.NotFound(w, r)
}

func (spa *SPA) serveFile(w http.ResponseWriter, r *http.Request, name string) bool {
	info, err := spa.root.Stat(name)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := spa.root.Open(name)
	if err != nil {
		http.Error(w, "static asset unavailable", http.StatusServiceUnavailable)
		return true
	}
	defer file.Close()
	if name == "index.html" || name == "service-worker.js" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, path.Base(name), info.ModTime(), file)
	return true
}

func spaRoute(name string) bool {
	switch name {
	case "", "account", "calendars", "changes", "contacts", "device", "favorites",
		"groups", "login", "music", "notifications", "photos", "player", "profile",
		"recent", "search", "shared", "shared-with-me", "trash", "upgrade":
		return true
	}
	section, rest, _ := strings.Cut(name, "/")
	if path.Ext(name) != "" {
		return false
	}
	switch section {
	case "files", "admin":
		return true
	case "s", "collab":
		return rest != "" && !strings.Contains(rest, "/")
	case "config":
		id, matched := strings.CutPrefix(rest, "drive/")
		return matched && id != "" && !strings.Contains(id, "/")
	}
	return false
}
