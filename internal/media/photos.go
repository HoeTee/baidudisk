package media

import (
	"context"
	"encoding/json"
	"image/png"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

type PhotoQuery struct {
	Kind, Order, Drive, Cursor string
	FavoriteOnly               bool
	Reverse                    bool
	Limit                      int
}

type PhotoItem struct {
	Resource       any       `json:"resource"`
	ResourceType   string    `json:"resource_type"`
	SortDate       time.Time `json:"sort_date"`
	HasGPS         bool      `json:"has_gps"`
	HasBlobSibling bool      `json:"has_blob_siblings"`
}

type PhotoPage struct {
	Items []PhotoItem `json:"items"`
	Next  string      `json:"next_cursor,omitempty"`
}

type PhotoCatalog interface {
	Photos(context.Context, contract.Principal, PhotoQuery) (PhotoPage, error)
}

// RegisterPhotos mounts only the timeline and supported content metadata.
// Composition should require thumbnails before enabling the Photos surface.
func RegisterPhotos(mux *http.ServeMux, s *Service, catalog PhotoCatalog) {
	if !s.cfg.Thumbnails || catalog == nil {
		return
	}
	mux.HandleFunc("GET /api/photos/resources", func(w http.ResponseWriter, r *http.Request) {
		p, err := s.cfg.Authenticate(r, false)
		if err != nil {
			writeError(w, r, p, err)
			return
		}
		query, err := photoQuery(r)
		if err != nil {
			writeError(w, r, p, err)
			return
		}
		page, err := catalog.Photos(r.Context(), p, query)
		if err != nil {
			writeError(w, r, p, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	})
	mux.HandleFunc("GET /api/files/{id}/metadata", func(w http.ResponseWriter, r *http.Request) {
		p, err := s.cfg.Authenticate(r, false)
		id := r.PathValue("id")
		if err == nil && !upload.IsUUID(id) {
			err = download.ErrNotFound
		}
		if err == nil {
			err = s.withSource(r, p, contract.FileID(id), s.cfg.Pin, func(file download.Original, stream contract.ReadSeekCloser) error {
				data := struct {
					FileID string `json:"file_id"`
					Width  int    `json:"width,omitempty"`
					Height int    `json:"height,omitempty"`
				}{FileID: id}
				typ, _, _ := mime.ParseMediaType(file.Version.MIMEType)
				if typ == "image/png" {
					if cfg, err := png.DecodeConfig(io.LimitReader(stream, 64<<10)); err == nil {
						data.Width, data.Height = cfg.Width, cfg.Height
					}
				}
				writeJSON(w, http.StatusOK, data)
				return nil
			})
		}
		if err != nil {
			writeError(w, r, p, err)
		}
	})
}

func photoQuery(r *http.Request) (PhotoQuery, error) {
	q := r.URL.Query()
	data := PhotoQuery{Kind: q.Get("kind"), Drive: q.Get("drive_id"), Order: q.Get("order_by"), Cursor: q.Get("cursor"), Limit: 60}
	switch q.Get("reverse") {
	case "", "false":
	case "true":
		data.Reverse = true
	default:
		return PhotoQuery{}, download.ErrInvalid
	}
	if limit := q.Get("limit"); limit != "" {
		n, err := strconv.Atoi(limit)
		if err != nil || n < 1 || n > 200 {
			return PhotoQuery{}, download.ErrInvalid
		}
		data.Limit = n
	}
	switch data.Kind {
	case "", "all":
		data.Kind = "all"
	case "photo", "video":
	default:
		return PhotoQuery{}, download.ErrInvalid
	}
	switch data.Order {
	case "", "captured_at":
		data.Order = "captured_at"
	case "created_at", "modified_at":
	default:
		return PhotoQuery{}, download.ErrInvalid
	}
	switch q.Get("favorite_only") {
	case "true":
		data.FavoriteOnly = true
	case "", "false":
	default:
		return PhotoQuery{}, download.ErrInvalid
	}
	if data.Drive != "" && !upload.IsUUID(data.Drive) || len(data.Cursor) > 1024 {
		return PhotoQuery{}, download.ErrInvalid
	}
	return data, nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Cache-Control", "no-store")
	if body != nil {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}
