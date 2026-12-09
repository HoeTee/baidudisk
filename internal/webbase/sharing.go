package webbase

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

func (a *API) SetSharing(browser *sharing.Browser, catalog core.SharingCatalog) {
	a.shares, a.sharingCatalog = browser, catalog
}

func (a *API) hasShare(r *http.Request) bool {
	q, err := url.ParseQuery(r.URL.RawQuery)
	return q.Has("share") || err != nil
}

func (a *API) usesShare(r *http.Request) bool {
	return a.hasShare(r) || a.shares != nil && cookieValue(r, sessionCookie) == "" && cookieValue(r, sharing.RingCookie) != ""
}

func (a *API) shareRoute(ordinary, public http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.usesShare(r) {
			w.Header().Set("Referrer-Policy", "no-referrer")
			if a.shares == nil {
				sharing.WriteError(w, r, contract.Principal{}, sharing.ErrMissing)
				return
			}
			public.ServeHTTP(w, r)
			return
		}
		ordinary.ServeHTTP(w, r)
	})
}

func (a *API) PublicRepresentation(ordinary, public http.Handler) http.Handler {
	return a.shareRoute(ordinary, public)
}

func (a *API) TransferPrincipal(r *http.Request, mutation bool) (contract.Principal, error) {
	if r.Pattern == download.ExternalOriginalRoute {
		if a.hasShare(r) {
			return contract.Principal{}, download.ErrNotFound
		}
		p, err := a.AuthenticateDownload(r, false)
		if err == nil && p.Kind != contract.ExternalUser {
			return p, download.ErrForbidden
		}
		return p, err
	}
	if a.usesShare(r) {
		if a.shares == nil {
			return contract.Principal{}, download.ErrNotFound
		}
		if mutation && !a.SameOrigin(r) {
			return contract.Principal{}, download.ErrForbidden
		}
		return a.shares.Visitor(r, mutation)
	}
	return a.AuthenticateDownload(r, mutation)
}

// UploadPrincipal authenticates the chunked upload routes for a cookie
// session or, once a request names a share, for that link's visitor. The
// repository then only finds sessions owned by the caller's own visit.
func (a *API) UploadPrincipal(r *http.Request, mutation bool) (contract.Principal, error) {
	if !a.usesShare(r) {
		return a.AuthenticateUpload(r, mutation)
	}
	if a.shares == nil {
		return contract.Principal{}, upload.ErrNotFound
	}
	if mutation && !a.SameOrigin(r) {
		return contract.Principal{}, upload.ErrForbidden
	}
	p, err := a.shares.Visitor(r, mutation)
	switch {
	case errors.Is(err, download.ErrForbidden):
		err = upload.ErrForbidden
	case errors.Is(err, download.ErrNotFound):
		err = upload.ErrNotFound
	}
	return p, err
}

func (a *API) publicRead(read func(*http.Request, contract.Principal) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := a.shares.Visitor(r, false)
		if err == nil {
			var result any
			result, err = read(r, p)
			if err == nil {
				jsonResponse(w, http.StatusOK, result)
				return
			}
		}
		sharing.WriteError(w, r, p, err)
	})
}

func (a *API) publicMetadata(kind string) http.Handler {
	return a.publicRead(func(r *http.Request, p contract.Principal) (any, error) {
		return a.sharingCatalog.PublicMetadata(r.Context(), p, sharing.Target{Kind: kind, ID: r.PathValue("id")})
	})
}

func folderPageQuery(r *http.Request) core.PageQuery {
	q := r.URL.Query()
	order := q.Get("order_by")
	if order == "" {
		order = "name"
	}
	limit := 200
	if q.Has("limit") {
		limit, _ = strconv.Atoi(q.Get("limit"))
	}
	return core.PageQuery{Order: order, Cursor: q.Get("cursor"), Reverse: q.Get("reverse") == "true", Limit: limit}
}

func (a *API) publicListing() http.Handler {
	return a.publicRead(func(r *http.Request, p contract.Principal) (any, error) {
		return a.sharingCatalog.PublicListing(r.Context(), p, r.PathValue("id"), folderPageQuery(r))
	})
}

func (a *API) TransferHandler(next http.Handler, delivery core.ShareDelivery) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		bound, err := sharing.BindIntent(r)
		if err == nil && sharing.RequestIntent(bound.Context()) != "" {
			var p contract.Principal
			p, err = a.TransferPrincipal(bound, false)
			if err == nil {
				target := sharing.IntentTarget{FileID: contract.FileID(r.PathValue("id"))}
				if r.Pattern == "GET /api/web/archives/{id}/content" {
					target = sharing.IntentTarget{ArchiveID: r.PathValue("id")}
				}
				err = delivery.CheckIntent(bound.Context(), p, target)
			}
		}
		if err != nil {
			if errors.Is(err, download.ErrNotFound) {
				err = sharing.ErrMissing
			}
			sharing.WriteError(w, r, contract.Principal{}, err)
			return
		}
		next.ServeHTTP(w, bound)
	})
}

func (a *API) RegisterPrivateDownload(mux *http.ServeMux, delivery core.ShareDelivery) {
	mux.HandleFunc("POST /api/web/downloads", func(w http.ResponseWriter, r *http.Request) {
		p, err := a.AuthenticateDownload(r, true)
		if err != nil {
			sharing.WriteError(w, r, p, err)
			return
		}
		var target sharing.IntentTarget
		key := r.Header.Values("Idempotency-Key")
		if len(key) != 1 || decode(w, r, &target) != nil {
			sharing.WriteError(w, r, p, download.ErrInvalid)
			return
		}
		result, err := delivery.MintPrivate(r.Context(), p, key[0], target)
		if err != nil {
			sharing.WriteError(w, r, p, err)
			return
		}
		jsonResponse(w, http.StatusOK, result)
	})
}
