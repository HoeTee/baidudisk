package webbase

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/dpop"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

const (
	sessionCookie   = "oxicloud_session"
	refreshCookie   = "oxicloud_refresh"
	csrfCookie      = "oxicloud_csrf"
	passwordMinimum = 8
)

var errCSRF = errors.New("same-origin request and session CSRF required")

type API struct {
	providerConfig  func() (issuer, name string, mail, settings bool)
	shares          *sharing.Browser
	sharingCatalog  core.SharingCatalog
	core            core.Store
	version, origin string
	hashing         chan struct{}
	capabilities    R3Capabilities
	opaqueMode      string
	dpopGate        dpop.Gate
}

// SetOpaqueMode exposes the effective OPAQUE mode on the browser config.
func (a *API) SetOpaqueMode(mode string) { a.opaqueMode = mode }

// SetDPoP installs the browser cookie-session proof policy. The zero Gate is off.
func (a *API) SetDPoP(gate dpop.Gate) { a.dpopGate = gate }

func New(store core.Store, version, origin string) (*API, error) {
	if origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil || origin != parsed.Scheme+"://"+parsed.Host {
			return nil, errors.New("OXICLOUD_PUBLIC_ORIGIN must be an https origin with no path")
		}
	}
	return &API{core: store, version: version, origin: origin, hashing: make(chan struct{}, 2)}, nil
}

func jsonResponse(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	status, key, message := 503, "unavailable", "Request temporarily unavailable"
	var public *upload.Error
	switch {
	case errors.As(err, &public):
		status, key, message = public.Status, public.Type, public.Message
	case errors.Is(err, core.ErrSession):
		status, key, message = 401, "unauthenticated", "Sign in to continue"
	case errors.Is(err, core.ErrCredentials):
		status, key, message = 401, "invalid_credentials", "Invalid username or password"
	case errors.Is(err, identity.ErrPasswordPending):
		status, key, message = 403, "PasswordChangeRequired", "Password change required"
	case errors.Is(err, core.ErrScope) || errors.Is(err, core.ErrDenied) || errors.Is(err, errCSRF):
		status, key, message = 403, "forbidden", "Request forbidden"
	case errors.Is(err, core.ErrMissing):
		status, key, message = 404, "not_found", "Resource not found"
	case errors.Is(err, core.ErrInitialized):
		status, key, message = 409, "already_initialized", "Initial setup is complete"
	default:
		slog.Error("browser API request failed", "route", r.Pattern, "error", err)
	}
	if status == 401 || status == 403 || status == 404 || errors.Is(err, core.ErrInitialized) {
		reason := key
		if errors.Is(err, errCSRF) {
			reason = "invalid_origin_or_csrf"
		}
		slog.Info("browser request rejected", "target", "audit", "event", "web.access_rejected", "reason", reason, "method", r.Method, "route", r.Pattern, "resource_id", r.PathValue("id"))
	}
	jsonResponse(w, status, map[string]string{"error_type": key, "message": message})
}

func decode(w http.ResponseWriter, r *http.Request, into any) error {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		return upload.ErrInvalid
	}
	body := http.MaxBytesReader(w, r.Body, 1<<20)
	defer body.Close()
	d := json.NewDecoder(body)
	if d.Decode(into) != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		return upload.ErrInvalid
	}
	return nil
}

func cookieValue(r *http.Request, name string) string {
	entry, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return entry.Value
}

func (a *API) SameOrigin(r *http.Request) bool {
	if val := r.Header.Get("Sec-Fetch-Site"); val == "cross-site" || val == "same-site" {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) != 1 {
		return false
	}
	if a.origin != "" {
		return origins[0] == a.origin
	}
	scheme := "https"
	if r.TLS == nil {
		scheme = "http"
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "localhost" && !net.ParseIP(strings.Trim(host, "[]")).IsLoopback() {
			return false
		}
	}
	return origins[0] == scheme+"://"+r.Host
}

func (a *API) authenticate(r *http.Request, mutation, refresh bool) (contract.Principal, error) {
	name := sessionCookie
	if refresh {
		name = refreshCookie
	}
	value := cookieValue(r, name)
	if len(value) != 64 {
		return contract.Principal{}, core.ErrSession
	}
	p, csrf, err := a.core.Resolve(r.Context(), value, refresh)
	if err != nil {
		return p, err
	}
	if mutation {
		received := r.Header.Get("X-CSRF-Token")
		digest := core.DigestToken(received)
		if !a.SameOrigin(r) || len(received) != 64 || subtle.ConstantTimeCompare([]byte(cookieValue(r, csrfCookie)), []byte(received)) != 1 ||
			subtle.ConstantTimeCompare(digest[:], csrf) != 1 {
			slog.Info("session mutation rejected", "target", "audit", "event", "web.csrf_rejected", "reason", "invalid_origin_or_csrf", "caller_id", p.UserID, "session_id", p.SessionID, "route", r.Pattern)
			return p, errCSRF
		}
	}
	if a.core.BrowserIdentity {
		site := r.Header.Get("Sec-Fetch-Site")
		if site == "cross-site" || site == "same-site" || len(r.Header.Values("Origin")) != 0 && !a.SameOrigin(r) {
			return p, errCSRF
		}
		if !identity.PasswordRecoveryRoute(r.Method, r.URL.Path) {
			if err := a.core.RequireIdentityPasswordChanged(r.Context(), a.core.Pool, p); err != nil {
				return p, err
			}
		}
	}
	return p, nil
}

func (a *API) AuthenticateUpload(r *http.Request, mutation bool) (contract.Principal, error) {
	p, err := a.authenticate(r, mutation, false)
	switch err {
	case core.ErrSession:
		return p, upload.ErrUnauthenticated
	case errCSRF:
		return p, upload.ErrForbidden
	case identity.ErrPasswordPending:
		return p, upload.ErrPasswordPending
	}
	return p, err
}

func (a *API) AuthenticateDownload(r *http.Request, mutation bool) (contract.Principal, error) {
	p, err := a.authenticate(r, mutation, false)
	switch err {
	case core.ErrSession:
		return p, download.ErrUnauthenticated
	case errCSRF:
		return p, download.ErrForbidden
	case identity.ErrPasswordPending:
		return p, download.ErrPasswordPending
	}
	return p, err
}

func (a *API) cookie(w http.ResponseWriter, r *http.Request, name, value, path string, httpOnly bool, expires time.Time) {
	age := max(1, int(time.Until(expires).Seconds()))
	if value == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: httpOnly, Secure: r.TLS != nil || a.origin != "",
		SameSite: http.SameSiteStrictMode, Expires: expires, MaxAge: age})
}

type authInput struct {
	Username, Email, Password string
	DPoPJKT                   string `json:"dpop_jkt"`
}

func (a *API) credentials(w http.ResponseWriter, r *http.Request, setup bool) {
	if !a.SameOrigin(r) {
		fail(w, r, errCSRF)
		return
	}
	var input authInput
	if err := decode(w, r, &input); err != nil {
		fail(w, r, err)
		return
	}
	if len(input.Username) > 254 || input.Username == "" || len(input.Password) > 1024 || len(input.Password) == 0 {
		fail(w, r, upload.ErrInvalid)
		return
	}
	if setup {
		address, err := mail.ParseAddress(input.Email)
		if err != nil || address.Address != input.Email || len(input.Email) > 254 || strings.ContainsAny(input.Username, "@:/\\") ||
			input.Username != strings.TrimSpace(input.Username) || len(input.Password) < passwordMinimum {
			fail(w, r, upload.ErrInvalid)
			return
		}
	}
	select {
	case a.hashing <- struct{}{}:
		defer func() { <-a.hashing }()
	default:
		fail(w, r, upload.ErrBusy)
		return
	}
	if setup {
		initialized, err := a.core.Initialized(r.Context())
		if err != nil {
			fail(w, r, err)
			return
		}
		if initialized {
			fail(w, r, core.ErrInitialized)
			return
		}
		user, err := a.core.Setup(r.Context(), input.Username, input.Email, core.HashPassword(input.Password, nil))
		if err != nil {
			fail(w, r, err)
			return
		}
		jsonResponse(w, 201, user)
		return
	}
	// A supplied thumbprint binds the session at issuance only when proof mode
	// is active; a DPoP-off deployment keeps offering unbound sessions.
	thumbprint := ""
	if input.DPoPJKT != "" && a.dpopGate.Enabled(dpop.BrowserSession) {
		parsed, err := dpop.ParseThumbprint(input.DPoPJKT)
		if err != nil {
			fail(w, r, upload.ErrInvalid)
			return
		}
		thumbprint = parsed.String()
	}
	session, err := a.core.LoginWithThumbprint(r.Context(), input.Username, input.Password, thumbprint)
	if err != nil {
		fail(w, r, err)
		return
	}
	a.PublishSession(w, r, session, false)
}

func (a *API) PublishSession(w http.ResponseWriter, r *http.Request, session core.Session, fromMail bool) {
	if err := a.PublishBrowserSession(w, r, session, fromMail); err != nil {
		fail(w, r, err)
	}
}

// PublishBrowserSession is the shared trusted-session responder for password,
// OPAQUE and provider issuance. It stamps the one-shot DPoP nonce handoff only
// when proof mode is active.
func (a *API) PublishBrowserSession(w http.ResponseWriter, r *http.Request, session core.Session, fromMail bool) error {
	me, pending, err := a.self(r, session.Principal)
	if err != nil {
		return err
	}
	a.cookie(w, r, sessionCookie, session.Token, "/", true, time.Now().Add(core.AccessSeconds*time.Second))
	a.cookie(w, r, refreshCookie, session.Refresh, "/api/auth", true, session.Expires)
	a.cookie(w, r, csrfCookie, session.CSRF, "/", false, session.Expires)
	if nonce := a.dpopGate.LoginNonceCookie(time.Now()); nonce != nil {
		http.SetCookie(w, nonce)
	}
	if fromMail {
		target := "/files"
		if session.Principal.Kind == contract.ExternalUser {
			target = "/shared-with-me"
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return nil
	}
	jsonResponse(w, 200, authResponse(me, pending))
	return nil
}

func (a *API) OptionalCurrent(r *http.Request) contract.UserID {
	for _, refresh := range []bool{false, true} {
		name := sessionCookie
		if refresh {
			name = refreshCookie
		}
		if token := cookieValue(r, name); len(token) == 64 {
			if p, _, err := a.core.Resolve(r.Context(), token, refresh); err == nil {
				return p.UserID
			}
		}
	}
	return ""
}

func (a *API) SetProviderConfig(config func() (string, string, bool, bool)) {
	a.providerConfig = config
}

func (a *API) self(r *http.Request, p contract.Principal) (any, bool, error) {
	if a.core.Providers != nil {
		me, err := a.core.Providers().ProviderSelf(r.Context(), p)
		return me, me.PasswordPending, err
	}
	if a.core.BrowserIdentity {
		me, err := a.core.IdentitySelf(r.Context(), p)
		return me, me.PasswordPending, err
	}
	me, err := a.core.Self(r.Context(), p)
	return me, false, err
}

func authResponse(me any, pending bool) map[string]any {
	return map[string]any{"user": me, "access_token": "", "refresh_token": "", "token_type": "Bearer", "expires_in": core.AccessSeconds, "force_password_change": pending}
}

func (a *API) changeSession(w http.ResponseWriter, r *http.Request, logout bool) {
	p, err := a.authenticate(r, true, true)
	if err != nil {
		fail(w, r, err)
		return
	}
	expires, err := a.core.Renew(r.Context(), p, logout)
	if err != nil {
		fail(w, r, err)
		return
	}
	if logout {
		expired := time.Unix(1, 0)
		a.cookie(w, r, sessionCookie, "", "/", true, expired)
		a.cookie(w, r, refreshCookie, "", "/api/auth", true, expired)
		a.cookie(w, r, csrfCookie, "", "/", false, expired)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	me, pending, err := a.self(r, p)
	if err != nil {
		fail(w, r, err)
		return
	}
	a.cookie(w, r, sessionCookie, core.AccessToken(cookieValue(r, refreshCookie)), "/", true, expires)
	jsonResponse(w, 200, authResponse(me, pending))
}

// DPoP wraps a browser-session route with the cookie-session proof policy. It
// is a no-op when the gate is off. Cookie authentication and CSRF run first,
// then the proof, then the pending-password gate, matching the fixture order.
func (a *API) DPoP(route dpop.Route, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.dpopGate.Enabled(route) {
			next.ServeHTTP(w, r)
			return
		}
		var p contract.Principal
		var err error
		pending := false
		if route == dpop.BrowserRefresh {
			var expected []byte
			p, expected, err = a.core.Resolve(r.Context(), cookieValue(r, refreshCookie), true)
			if err == nil {
				received := r.Header.Get("X-CSRF-Token")
				digest := core.DigestToken(received)
				if !a.SameOrigin(r) || len(received) != 64 ||
					subtle.ConstantTimeCompare([]byte(cookieValue(r, csrfCookie)), []byte(received)) != 1 ||
					subtle.ConstantTimeCompare(digest[:], expected) != 1 {
					err = errCSRF
				}
			}
		} else {
			p, err = a.authenticate(r, r.Method != http.MethodGet && r.Method != http.MethodHead, false)
			pending = errors.Is(err, identity.ErrPasswordPending)
		}
		if err != nil && !pending {
			// No usable session: let the wrapped handler emit its normal error.
			next.ServeHTTP(w, r)
			return
		}
		decision, err := a.core.CheckDPoP(r, p, a.dpopGate, route, nil)
		if err != nil {
			if errors.Is(err, core.ErrSession) {
				w.WriteHeader(http.StatusUnauthorized)
			} else {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			return
		}
		if !decision.Apply(w) {
			return
		}
		if pending {
			fail(w, r, identity.ErrPasswordPending)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// bindDPoP attaches the caller's browser thumbprint to the current session,
// once, after same-origin and CSRF checks on both matching cookies.
func (a *API) bindDPoP(w http.ResponseWriter, r *http.Request) {
	if !a.dpopGate.Enabled(dpop.BrowserSession) {
		jsonResponse(w, http.StatusBadRequest, map[string]string{"error_type": "DpopDisabled", "message": "DPoP is disabled"})
		return
	}
	p, err := a.authenticate(r, true, false)
	if err != nil {
		fail(w, r, err)
		return
	}
	var input struct {
		Thumbprint string `json:"dpop_jkt"`
	}
	if err := decode(w, r, &input); err != nil {
		fail(w, r, err)
		return
	}
	thumbprint, err := dpop.ParseThumbprint(input.Thumbprint)
	if err != nil {
		jsonResponse(w, http.StatusBadRequest, map[string]string{"error_type": "InvalidDpopJkt", "message": "Invalid DPoP key thumbprint"})
		return
	}
	err = a.core.BindDPoPSession(r.Context(), p, cookieValue(r, refreshCookie), thumbprint)
	switch {
	case errors.Is(err, dpop.ErrAlreadyBound):
		jsonResponse(w, http.StatusConflict, map[string]string{"error_type": "AlreadyBound", "message": "Session is already bound"})
	case errors.Is(err, core.ErrSession):
		fail(w, r, core.ErrSession)
	case err != nil:
		fail(w, r, err)
	default:
		jsonResponse(w, http.StatusOK, map[string]string{})
	}
}

func (a *API) config(w http.ResponseWriter, r *http.Request) {
	initialized, err := a.core.Initialized(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	registrationEnabled := false
	if a.capabilities.RegistrationEnabled != nil {
		registrationEnabled, err = a.capabilities.RegistrationEnabled(r.Context())
		if err != nil {
			fail(w, r, err)
			return
		}
	}
	features := map[string]any{"web_transfers": "resumable-v1"}
	for _, key := range strings.Fields("caldav carddav calendars contacts dedup delta_upload dpop external_mounts faces file_sharing magic_link markdown_collab message_bus music nextcloud oidc photos places recent_changes search shared_worker_bus sharing trash video_thumbnails webdav wopi") {
		features[key] = false
	}
	if a.core.BrowserIdentity {
		features["browser_identity"] = true
		features["markdown_collab"] = a.capabilities.Collab
		features["wopi"] = a.capabilities.Wopi
		features["file_history"] = a.capabilities.History
		features["team_drives"] = a.capabilities.Teams
		features["operation_records"] = a.capabilities.Operations
		features["operations_admin"] = a.capabilities.OperationsAdmin
		features["account_lifecycle"] = a.capabilities.RegistrationEnabled != nil
		features["recent_changes"] = a.capabilities.Changes
		features["trash"] = a.capabilities.Trash
		features["message_bus"] = a.capabilities.MessageBus
		features["shared_worker_bus"] = a.capabilities.SharedWorkerBus
		features["search"] = a.capabilities.Search
		features["photos"] = a.capabilities.Photos
		features["music"] = a.capabilities.Music
		features["web_preview"] = a.capabilities.WebPreview
		features["pdf_preview"] = a.capabilities.PDFPreview
		features["personal_recent"] = a.core.LibraryMarks
		features["download_intents"] = a.core.Providers != nil
		features["file_sharing"] = a.shares != nil
		features["sharing"] = a.shares != nil
		features["dpop"] = a.dpopGate.Enabled(dpop.BrowserSession)
		features["opaque"] = a.opaqueMode != "" && a.opaqueMode != "off"
	}
	oidc := map[string]any{"enabled": false, "providers": []string{}}
	if a.providerConfig != nil {
		issuer, name, mail, settings := a.providerConfig()
		features["oidc_settings"] = settings
		features["oidc"], features["magic_link"] = issuer != "", mail
		if issuer != "" {
			oidc = map[string]any{"enabled": true, "issuer": issuer, "provider_name": name, "authorize_endpoint": "/api/auth/oidc/authorize", "providers": []map[string]string{{"issuer": issuer, "provider_name": name, "authorize_endpoint": "/api/auth/oidc/authorize"}}}
		}
	}
	opaqueMode := a.opaqueMode
	if opaqueMode == "" {
		opaqueMode = "off"
	}
	jsonResponse(w, 200, map[string]any{"version": a.version, "initialized": initialized, "features": features, "auth": map[string]any{
		"min_password_length": passwordMinimum, "opaque_mode": opaqueMode, "registration": map[string]bool{"enabled": registrationEnabled},
		"password": map[string]bool{"enabled": true}, "magic_link": map[string]any{"enabled": features["magic_link"]},
		"oidc": oidc,
	}})
}

type operation func(http.ResponseWriter, *http.Request, contract.Principal) (any, error)

func (a *API) endpoint(status int, run operation) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mutation := r.Method != http.MethodGet && r.Method != http.MethodHead
		p, err := a.authenticate(r, mutation, false)
		if err != nil {
			fail(w, r, err)
			return
		}
		if id := r.PathValue("id"); id != "" && !upload.IsUUID(id) {
			fail(w, r, upload.ErrInvalid)
			return
		}
		body, err := run(w, r, p)
		if err != nil {
			fail(w, r, err)
			return
		}
		jsonResponse(w, status, body)
	}
}

func (a *API) Register(mux *http.ServeMux, originals http.Handler) {
	mux.HandleFunc("GET /api/config", a.config)
	mux.HandleFunc("POST /api/setup", func(w http.ResponseWriter, r *http.Request) { a.credentials(w, r, true) })
	mux.HandleFunc("POST /api/auth/login", func(w http.ResponseWriter, r *http.Request) { a.credentials(w, r, false) })
	mux.Handle("POST /api/auth/refresh", a.DPoP(dpop.BrowserRefresh, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.changeSession(w, r, false)
	})))
	mux.Handle("POST /api/auth/logout", a.DPoP(dpop.BrowserRefresh, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.changeSession(w, r, true)
	})))
	mux.HandleFunc("POST /api/auth/dpop/bind", a.bindDPoP)
	mux.Handle("GET /api/auth/me", a.DPoP(dpop.BrowserSession, a.endpoint(200, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		me, _, err := a.self(r, p)
		return me, err
	})))
	if !a.capabilities.OperationsAdmin {
		mux.HandleFunc("GET /api/status", a.endpoint(200, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
			return map[string]any{"readonly": false}, a.core.CheckBrowserAccess(r.Context(), p)
		}))
	}
	mux.HandleFunc("GET /api/drives", a.endpoint(200, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		return a.core.Drives(r.Context(), p)
	}))
	mux.HandleFunc("GET /api/folders", a.endpoint(200, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		return a.core.FolderRoots(r.Context(), p)
	}))
	mux.Handle("GET /api/folders/{id}", a.shareRoute(a.endpoint(200, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		return a.core.Metadata(r.Context(), p, r.PathValue("id"), "folder")
	}), a.publicMetadata("folder")))
	mux.HandleFunc("GET /api/folders/{id}/ancestors", a.endpoint(200, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		return a.core.Ancestors(r.Context(), p, r.PathValue("id"))
	}))
	mux.Handle("GET /api/folders/{id}/resources", a.shareRoute(a.endpoint(200, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		return a.core.Listing(r.Context(), p, r.PathValue("id"), folderPageQuery(r))
	}), a.publicListing()))
	mux.HandleFunc("POST /api/folders", a.endpoint(201, func(w http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		var input struct {
			Name   string `json:"name"`
			Parent string `json:"parent_id"`
		}
		if err := decode(w, r, &input); err != nil || !upload.IsUUID(input.Parent) {
			return nil, upload.ErrInvalid
		}
		return a.core.CreateFolder(r.Context(), p, input.Parent, input.Name)
	}))
	mux.HandleFunc("POST /api/folders/{id}/upload-preflight", a.endpoint(200, func(w http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		var input struct {
			Paths []string `json:"paths"`
		}
		if err := decode(w, r, &input); err != nil {
			return nil, err
		}
		return a.core.Preflight(r.Context(), p, r.PathValue("id"), input.Paths)
	}))
	fileMetadata := a.endpoint(200, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		return a.core.Metadata(r.Context(), p, r.PathValue("id"), "file")
	})
	mux.HandleFunc("GET /api/files/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("metadata") == "true" {
			a.shareRoute(fileMetadata, a.publicMetadata("file")).ServeHTTP(w, r)
			return
		}
		if q, err := url.ParseQuery(r.URL.RawQuery); err == nil && a.usesShare(r) && !q.Has("original") && !q.Has("inline") {
			r = r.Clone(r.Context())
			q.Set("original", "true")
			r.URL.RawQuery = q.Encode()
		}
		originals.ServeHTTP(w, r)
	})
	mux.Handle("POST /api/web/archives", originals)
	mux.Handle("GET /api/web/archives/{id}", originals)
	mux.Handle("GET /api/web/archives/{id}/content", originals)
}
