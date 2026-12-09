package media

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

const (
	MaxTracks = 200
	MaxShares = 100
)

type Playlist struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Description   *string   `json:"description"`
	OwnerID       string    `json:"owner_id"`
	CoverFileID   *string   `json:"cover_file_id"`
	TrackCount    int       `json:"track_count"`
	TotalDuration int       `json:"total_duration_secs"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type Track struct {
	ID           string    `json:"id"`
	PlaylistID   string    `json:"playlist_id"`
	FileID       string    `json:"file_id"`
	Position     int       `json:"position"`
	AddedAt      time.Time `json:"added_at"`
	Name         string    `json:"file_name"`
	Size         int64     `json:"file_size"`
	MIME         string    `json:"mime_type"`
	Title        *string   `json:"title"`
	Artist       *string   `json:"artist"`
	Album        *string   `json:"album"`
	DurationSecs *float64  `json:"duration_secs"`
}

type PlaylistShare struct {
	UserID   string `json:"user_id"`
	CanWrite bool   `json:"can_write"`
}

type MusicOperation int

const (
	ListPlaylists MusicOperation = iota
	GetPlaylist
	ListTracks
	ListShares
	CreatePlaylist
	UpdatePlaylist
	DeletePlaylist
	AddTracks
	RemoveTrack
	ReorderTracks
	SharePlaylist
	RemoveShare
)

func (op MusicOperation) Write() bool { return op >= CreatePlaylist }
func (op MusicOperation) Sharing() bool {
	return op == ListShares || op == SharePlaylist || op == RemoveShare
}

type MusicRequest struct {
	Operation MusicOperation
	Playlist  string
	Target    string
	Cursor    string
	Limit     int
	Patch     PlaylistPatch
	IDs       []string
	Share     PlaylistShare
}

type PlaylistPatch struct {
	Name        *string         `json:"name"`
	Description json.RawMessage `json:"description"`
	Cover       json.RawMessage `json:"cover_file_id"`
}

type MusicResult struct {
	Body any
	Next string
}

type MusicCatalog interface {
	Music(context.Context, contract.Principal, MusicRequest) (MusicResult, error)
	AudioDates(context.Context, contract.Principal, contract.Version) (time.Time, time.Time, error)
}

func RegisterMusic(mux *http.ServeMux, s *Service, catalog MusicCatalog) {
	if catalog == nil {
		return
	}
	trackList := s.musicHandler(catalog, ListTracks, 200)
	shareList := s.musicHandler(catalog, ListShares, 200)
	mux.HandleFunc("GET /api/playlists/audio-metadata/{id}", s.audioMetadata(catalog))
	mux.HandleFunc("GET /api/playlists/{id}/{section}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("section") {
		case "tracks":
			trackList(w, r)
		case "shares":
			shareList(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	for _, route := range []struct {
		pattern string
		op      MusicOperation
		status  int
	}{
		{"GET /api/playlists", ListPlaylists, 200},
		{"GET /api/playlists/{id}", GetPlaylist, 200},
		{"POST /api/playlists", CreatePlaylist, 201},
		{"PUT /api/playlists/{id}", UpdatePlaylist, 200},
		{"DELETE /api/playlists/{id}", DeletePlaylist, 204},
		{"POST /api/playlists/{id}/tracks", AddTracks, 201},
		{"DELETE /api/playlists/{id}/tracks/{target}", RemoveTrack, 204},
		{"PUT /api/playlists/{id}/reorder", ReorderTracks, 204},
		{"POST /api/playlists/{id}/share", SharePlaylist, 204},
		{"DELETE /api/playlists/{id}/share/{target}", RemoveShare, 204},
	} {
		mux.HandleFunc(route.pattern, s.musicHandler(catalog, route.op, route.status))
	}
}

func (s *Service) musicHandler(catalog MusicCatalog, op MusicOperation, status int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.cfg.Authenticate(r, op.Write())
		if err != nil {
			writeError(w, r, p, err)
			return
		}
		req, err := parseMusic(w, r, op)
		if err != nil {
			writeError(w, r, p, err)
			return
		}
		result, err := catalog.Music(r.Context(), p, req)
		if err != nil {
			writeError(w, r, p, err)
			return
		}
		if result.Next != "" {
			w.Header().Set("X-Next-Cursor", result.Next)
		}
		writeJSON(w, status, result.Body)
	}
}

func parseMusic(w http.ResponseWriter, r *http.Request, op MusicOperation) (MusicRequest, error) {
	req := MusicRequest{Operation: op, Playlist: r.PathValue("id"), Target: r.PathValue("target"), Limit: 100}
	if op != ListPlaylists && op != CreatePlaylist && !upload.IsUUID(req.Playlist) ||
		(op == RemoveTrack || op == RemoveShare) && !upload.IsUUID(req.Target) {
		return req, download.ErrNotFound
	}
	switch op {
	case CreatePlaylist, UpdatePlaylist:
		if err := decodeMusic(w, r, &req.Patch); err != nil {
			return req, err
		}
		if req.Patch.Name != nil {
			name := strings.TrimSpace(*req.Patch.Name)
			if name == "" || len(name) > 255 || strings.ContainsRune(name, 0) {
				return req, download.ErrInvalid
			}
			req.Patch.Name = &name
		} else if op == CreatePlaylist {
			return req, download.ErrInvalid
		}
		for _, field := range []struct {
			raw json.RawMessage
			max int
		}{{req.Patch.Description, 4096}, {req.Patch.Cover, 36}} {
			var text *string
			if len(field.raw) != 0 && (json.Unmarshal(field.raw, &text) != nil ||
				text != nil && (len(*text) > field.max || strings.ContainsRune(*text, 0))) {
				return req, download.ErrInvalid
			}
		}
		var cover *string
		if len(req.Patch.Cover) > 0 {
			_ = json.Unmarshal(req.Patch.Cover, &cover)
		}
		if cover != nil && !upload.IsUUID(*cover) {
			return req, download.ErrInvalid
		}
	case AddTracks:
		var body struct {
			IDs []string `json:"file_ids"`
		}
		if err := decodeMusic(w, r, &body); err != nil || !validTrackIDs(body.IDs) || len(body.IDs) == 0 {
			return req, download.ErrInvalid
		}
		req.IDs = body.IDs
	case ReorderTracks:
		var body struct {
			IDs []string `json:"item_ids"`
		}
		if err := decodeMusic(w, r, &body); err != nil || body.IDs == nil || !validTrackIDs(body.IDs) {
			return req, download.ErrInvalid
		}
		req.IDs = body.IDs
	case SharePlaylist:
		if err := decodeMusic(w, r, &req.Share); err != nil || !upload.IsUUID(req.Share.UserID) {
			return req, download.ErrInvalid
		}
	case ListPlaylists:
		req.Cursor = r.URL.Query().Get("cursor")
		if req.Cursor != "" && !upload.IsUUID(req.Cursor) {
			return req, download.ErrInvalid
		}
		if limit := r.URL.Query().Get("limit"); limit != "" {
			n, err := strconv.Atoi(limit)
			if err != nil || n < 1 || n > 100 {
				return req, download.ErrInvalid
			}
			req.Limit = n
		}
	}
	return req, nil
}

func validTrackIDs(ids []string) bool {
	if len(ids) > MaxTracks {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !upload.IsUUID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func decodeMusic(w http.ResponseWriter, r *http.Request, dst any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil || d.Decode(new(any)) != io.EOF {
		return download.ErrInvalid
	}
	return nil
}
