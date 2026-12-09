package operationsadmin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type BannerInput struct {
	Severity  string            `json:"severity"`
	Body      map[string]string `json:"body"`
	StartsAt  *time.Time        `json:"starts_at"`
	ExpiresAt *time.Time        `json:"expires_at"`
}

type Banner struct {
	BannerInput
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
}

var localeID = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8}){0,2}$`)
var themeID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

func (b BannerInput) Valid(now time.Time) bool {
	if b.Severity != "warning" && b.Severity != "notification" || len(b.Body) == 0 || len(b.Body) > 32 {
		return false
	}
	for key, body := range b.Body {
		if !localeID.MatchString(key) || strings.TrimSpace(body) == "" || len(body) > 2048 || !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
			return false
		}
	}
	if b.StartsAt != nil {
		now = *b.StartsAt
	}
	return b.ExpiresAt == nil || b.ExpiresAt.After(now)
}

type Settings interface {
	Check(context.Context, Access) error
	Banners(context.Context, *Access) ([]Banner, error)
	SaveBanner(context.Context, Access, string, *BannerInput) (Banner, error)
	SelectedTheme(context.Context, *Access) (string, error)
	SetTheme(context.Context, Access, string) error
}

type Appearance struct {
	Active      string            `json:"active_theme_id"`
	Default     string            `json:"default_theme_id"`
	Selected    string            `json:"selected_theme_id,omitempty"`
	Available   []string          `json:"available_themes"`
	Diagnostics []ThemeDiagnostic `json:"theme_diagnostics"`
	Warning     string            `json:"warning,omitempty"`
}

type ThemeDiagnostic struct {
	Theme  string `json:"theme_id"`
	Reason string `json:"reason"`
}

// Themes serves trusted operator CSS from a bounded filesystem snapshot.
// Supply a deployment-owned, root-confined filesystem for the optional themes.
type Themes struct {
	mu          sync.RWMutex
	builtin     []byte
	source      fs.FS
	forced      bool
	entries     map[string][]byte
	diagnostics []ThemeDiagnostic
}

const maxThemeSize = 256 << 10

func NewThemes(builtin []byte, source fs.FS, forced bool) (*Themes, error) {
	if !validCSS(builtin) {
		return nil, errors.New("default theme stylesheet unavailable or invalid")
	}
	t := &Themes{builtin: bytes.Clone(builtin), source: source, forced: forced}
	if err := t.Reload(); err != nil {
		return nil, err
	}
	return t, nil
}

func validCSS(css []byte) bool {
	return len(css) <= maxThemeSize && utf8.Valid(css) && bytes.ContainsRune(css, '{') && bytes.ContainsRune(css, '}') &&
		!bytes.ContainsRune(css, 0) && !bytes.ContainsRune(css, '<')
}

func (t *Themes) Reload() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	entries := map[string][]byte{"default": t.builtin}
	diagnostics := []ThemeDiagnostic{}
	if t.source != nil {
		dir, err := t.source.Open(".")
		if err != nil {
			return ErrUnavailable
		}
		defer dir.Close()
		reader, ok := dir.(fs.ReadDirFile)
		if !ok {
			return ErrUnavailable
		}
		themes, err := reader.ReadDir(65)
		if err != nil && !errors.Is(err, io.EOF) || len(themes) > 64 {
			return ErrUnavailable
		}
		for _, entry := range themes {
			id := entry.Name()
			if !entry.IsDir() || id == "default" || !themeID.MatchString(id) {
				continue
			}
			css, err := readTheme(t.source, id+"/index.css")
			if err != nil || !validCSS(css) {
				diagnostics = append(diagnostics, ThemeDiagnostic{id, "Theme stylesheet is missing or invalid."})
				continue
			}
			entries[id] = bytes.Join([][]byte{t.builtin, css}, []byte("\n"))
		}
	}
	t.entries, t.diagnostics = entries, diagnostics
	return nil
}

func readTheme(source fs.FS, name string) ([]byte, error) {
	info, err := fs.Stat(source, name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxThemeSize {
		return nil, ErrInvalid
	}
	file, err := source.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxThemeSize+1))
}

func (t *Themes) snapshot(selected string) (Appearance, []byte) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	d := Appearance{Active: "default", Default: "default", Selected: selected,
		Available: slices.Sorted(maps.Keys(t.entries)), Diagnostics: append([]ThemeDiagnostic{}, t.diagnostics...)}
	switch {
	case t.forced:
		d.Warning = "forced_default"
	case selected != "" && t.entries[selected] != nil:
		d.Active = selected
	case selected != "":
		d.Warning = "selected_theme_unavailable"
	}
	return d, t.entries[d.Active]
}

func (t *Themes) Stylesheet(settings Settings) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		selected := ""
		if settings != nil {
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			var err error
			selected, err = settings.SelectedTheme(ctx, nil)
			if err != nil {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Content-Type", "text/css; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		_, css := t.snapshot(selected)
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", "\""+digest(css)+"\"")
		http.ServeContent(w, r, "active.css", time.Time{}, bytes.NewReader(css))
	}
}

type PublicStatus struct {
	Readonly       bool     `json:"readonly"`
	Banners        []Banner `json:"banners"`
	BannersVersion string   `json:"banners_version"`
}

func BannerStatus(ctx context.Context, settings Settings) (PublicStatus, error) {
	banners, err := settings.Banners(ctx, nil)
	if err != nil {
		return PublicStatus{}, err
	}
	for i := range banners {
		banners[i].CreatedBy = ""
	}
	value, err := json.Marshal(banners)
	return PublicStatus{Banners: banners, BannersVersion: digest(value)}, err
}

func (s PublicStatus) SetHeader(w http.ResponseWriter) {
	// The header carries only the version. Stock callers refetch the body
	// if the visible set changes.
	value, _ := json.Marshal(struct {
		Readonly bool   `json:"readonly"`
		Version  string `json:"banners_version"`
	}{s.Readonly, s.BannersVersion})
	w.Header().Set("X-Server-Status", string(value))
}

func digest(value []byte) string {
	h := sha256.Sum256(value)
	return hex.EncodeToString(h[:])
}
