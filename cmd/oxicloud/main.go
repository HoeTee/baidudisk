package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/collab"
	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/fileops"
	"github.com/AtalayaLabs/OxiCloud/internal/history"
	identityapi "github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/dpop"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/opaque"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/AtalayaLabs/OxiCloud/internal/library"
	"github.com/AtalayaLabs/OxiCloud/internal/media"
	"github.com/AtalayaLabs/OxiCloud/internal/notifications"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	admin "github.com/AtalayaLabs/OxiCloud/internal/operationsadmin"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres"
	pgcollab "github.com/AtalayaLabs/OxiCloud/internal/postgres/collab"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pgfileops "github.com/AtalayaLabs/OxiCloud/internal/postgres/fileops"
	pghistory "github.com/AtalayaLabs/OxiCloud/internal/postgres/history"
	pgdpop "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity/dpop"
	pglibrary "github.com/AtalayaLabs/OxiCloud/internal/postgres/library"
	pgmedia "github.com/AtalayaLabs/OxiCloud/internal/postgres/media"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	pginbox "github.com/AtalayaLabs/OxiCloud/internal/postgres/notifications"
	pgadmin "github.com/AtalayaLabs/OxiCloud/internal/postgres/operationsadmin"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/realtime"
	"github.com/AtalayaLabs/OxiCloud/internal/server"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/AtalayaLabs/OxiCloud/internal/wopi"
	"github.com/jackc/pgx/v5"
)

var version, sourceSHA string

type config struct {
	address                                                       string
	database                                                      string
	jwtSecret                                                     string
	origin                                                        string
	paths                                                         server.Paths
	trash, bus, sharedWorker, registrationDisabled, notifyOnShare bool
	registrationDomains                                           []string
	search, contentSearch, photos, music, publicShares            bool
	allowInsecureSharing                                          bool
	sharePasswordRequests, sharePasswordWindow                    int
	mediaConcurrency                                              int
	providers                                                     providerOptions
	pdfImage                                                      string
	operationsAdmin, forceDefaultTheme                            bool
	themesDir                                                     string
	wopiEditor, wopiCallback                                      string
	metricsAddress                                                string
}

func readConfig() (config, error) {
	host := os.Getenv("OXICLOUD_SERVER_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	port := os.Getenv("OXICLOUD_SERVER_PORT")
	if port == "" {
		port = "8086"
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return config{}, errors.New("invalid OXICLOUD_SERVER_PORT")
	}
	cfg := config{
		address:               net.JoinHostPort(host, port),
		database:              os.Getenv("DATABASE_URL"),
		jwtSecret:             os.Getenv("OXICLOUD_JWT_SECRET"),
		origin:                os.Getenv("OXICLOUD_PUBLIC_ORIGIN"),
		pdfImage:              strings.TrimSpace(os.Getenv("OXICLOUD_PDF_RENDERER_IMAGE")),
		themesDir:             strings.TrimSpace(os.Getenv("OXICLOUD_THEMES_DIR")),
		wopiEditor:            strings.TrimSpace(os.Getenv("OXICLOUD_WOPI_EDITOR_ORIGIN")),
		wopiCallback:          strings.TrimSpace(os.Getenv("OXICLOUD_WOPI_CALLBACK_ORIGIN")),
		mediaConcurrency:      4,
		sharePasswordRequests: 10,
		sharePasswordWindow:   60,
		paths: server.Paths{
			Objects:  os.Getenv("OXICLOUD_STORAGE_PATH"),
			Staging:  os.Getenv("OXICLOUD_STAGING_PATH"),
			Archives: os.Getenv("OXICLOUD_ARCHIVE_PATH"),
			Static:   os.Getenv("OXICLOUD_STATIC_PATH"),
		},
	}
	for _, flag := range []struct {
		name     string
		set      *bool
		fallback bool
	}{
		{"OXICLOUD_ENABLE_TRASH", &cfg.trash, true},
		{"OXICLOUD_MESSAGEBUS_ENABLE", &cfg.bus, true},
		{"OXICLOUD_ENABLE_SHARED_WORKER_BUS", &cfg.sharedWorker, true},
		{"OXICLOUD_DISABLE_REGISTRATION", &cfg.registrationDisabled, false},
		{"OXICLOUD_NOTIFY_INTERNAL_USERS_ON_SHARE", &cfg.notifyOnShare, false},
		{"OXICLOUD_ENABLE_FILE_SHARING", &cfg.publicShares, false},
		{"OXICLOUD_ALLOW_INSECURE_SHARING", &cfg.allowInsecureSharing, false},
		{"OXICLOUD_ENABLE_SEARCH", &cfg.search, true},
		{"OXICLOUD_ENABLE_CONTENT_SEARCH", &cfg.contentSearch, false},
		{"OXICLOUD_ENABLE_PHOTOS", &cfg.photos, false},
		{"OXICLOUD_ENABLE_MUSIC", &cfg.music, false},
		{"OXICLOUD_ENABLE_OPERATIONS_ADMIN", &cfg.operationsAdmin, true},
		{"OXICLOUD_THEME_FORCE_DEFAULT", &cfg.forceDefaultTheme, false},
	} {
		*flag.set = flag.fallback
		if raw := strings.TrimSpace(os.Getenv(flag.name)); raw != "" {
			value, err := strconv.ParseBool(raw)
			if err != nil {
				return config{}, errors.New("invalid " + flag.name)
			}
			*flag.set = value
		}
	}
	if raw := strings.TrimSpace(os.Getenv("OXICLOUD_MEDIA_CONCURRENCY")); raw != "" {
		cfg.mediaConcurrency, err = strconv.Atoi(raw)
		if err != nil || cfg.mediaConcurrency < 1 || cfg.mediaConcurrency > 8 {
			return config{}, errors.New("OXICLOUD_MEDIA_CONCURRENCY must be between 1 and 8")
		}
	}
	for _, budget := range []struct {
		name    string
		value   *int
		maximum int
	}{
		{"OXICLOUD_RATE_LIMIT_LOGIN_MAX", &cfg.sharePasswordRequests, 10000},
		{"OXICLOUD_RATE_LIMIT_LOGIN_WINDOW_SECS", &cfg.sharePasswordWindow, 86400},
	} {
		if raw := strings.TrimSpace(os.Getenv(budget.name)); raw != "" {
			*budget.value, err = strconv.Atoi(raw)
			if err != nil || *budget.value < 1 || *budget.value > budget.maximum {
				return config{}, errors.New("invalid " + budget.name)
			}
		}
	}
	cfg.contentSearch = cfg.search && cfg.contentSearch
	cfg.providers, err = readProviderOptions()
	if err != nil {
		return config{}, err
	}
	for _, domain := range strings.Split(os.Getenv("OXICLOUD_REGISTRATION_ALLOWED_EMAIL_DOMAINS"), ",") {
		if domain = strings.TrimSpace(domain); domain != "" {
			cfg.registrationDomains = append(cfg.registrationDomains, domain)
		}
	}
	if (cfg.wopiEditor == "") != (cfg.wopiCallback == "") {
		return config{}, errors.New("OXICLOUD_WOPI_EDITOR_ORIGIN and OXICLOUD_WOPI_CALLBACK_ORIGIN must be set together")
	}
	if cfg.metricsAddress, err = server.ParseMetricsAddress(os.Getenv("OXICLOUD_METRICS_ADDRESS")); err != nil {
		return config{}, err
	}
	if strings.TrimSpace(cfg.database) == "" {
		return config{}, errors.New("DATABASE_URL is required")
	}
	if strings.TrimSpace(cfg.jwtSecret) == "" {
		return config{}, errors.New("OXICLOUD_JWT_SECRET is required")
	}
	return cfg, nil
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	_, shaErr := hex.DecodeString(sourceSHA)
	if version == "" || len(sourceSHA) != 40 || strings.ToLower(sourceSHA) != sourceSHA || shaErr != nil {
		return errors.New("embed a version and full source SHA using Go linker flags")
	}
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	pool, err := postgres.Open(ctx, cfg.database)
	if err != nil {
		return err
	}
	defer pool.Close()
	paths, err := server.PreparePaths(cfg.paths)
	if err != nil {
		return err
	}
	var staticHandler http.Handler
	locales := []string{"en"}
	if paths.Static != "" {
		spa, err := server.OpenSPA(paths.Static)
		if err != nil {
			return err
		}
		defer spa.Close()
		staticHandler = spa
		locales, err = spa.LocaleCodes()
		if err != nil {
			return err
		}
	}
	startup, cancelStartup := context.WithTimeout(ctx, 30*time.Second)
	defer cancelStartup()
	var pdf media.PDFRenderer
	if cfg.pdfImage != "" {
		pdf, err = media.OpenPoppler(startup, cfg.pdfImage)
		if err != nil {
			return err
		}
	}
	dbPaths := migrations.Paths{Objects: paths.Objects, Staging: paths.Staging, Archives: paths.Archives}
	apply, ready := migrations.Apply, migrations.Ready
	if cfg.contentSearch {
		apply, ready = migrations.ApplyWithContent, migrations.ReadyWithContent
	}
	if err := apply(startup, pool, dbPaths); err != nil {
		return err
	}
	workers, cancelWorkers := context.WithCancel(ctx)
	var work sync.WaitGroup
	defer cancelWorkers()
	providerRuntime, err := openProviders(startup, workers, cfg, pool)
	if err != nil {
		return err
	}
	store := core.Store{Pool: pool, BrowserIdentity: true, FolderInvalidations: cfg.bus, LibraryMarks: true, PublicSharing: cfg.publicShares}
	store.Providers = providerRuntime.currentStore
	opaqueConfig, err := opaque.LoadConfig(os.Getenv, true)
	if err != nil {
		return err
	}
	store.OpaqueMode = opaqueConfig.Mode
	dpopMode := dpop.Mode(strings.ToLower(strings.TrimSpace(os.Getenv("OXICLOUD_DPOP_MODE"))))
	if dpopMode == "" {
		dpopMode = dpop.Off
	}
	var dpopGate dpop.Gate
	if dpopMode != dpop.Off {
		key := signingKey(cfg.jwtSecret, "dpop-nonce")
		if raw := strings.TrimSpace(os.Getenv("OXICLOUD_DPOP_NONCE_KEY")); raw != "" {
			decoded, decodeErr := base64.StdEncoding.Strict().DecodeString(raw)
			if decodeErr != nil || len(decoded) != 32 {
				return errors.New("OXICLOUD_DPOP_NONCE_KEY must be 32 base64 bytes")
			}
			copy(key[:], decoded)
		}
		dpopGate, err = dpop.New(dpopMode, cfg.origin, key)
		if err != nil {
			return err
		}
		store.DPoPEnabled = true
	}
	opaqueService, err := opaque.New(opaqueConfig, core.OpaqueIdentityStore{Store: store})
	if err != nil {
		return err
	}
	lifecycle := core.LifecycleStore{Store: store, DisableRegistration: cfg.registrationDisabled, AllowedEmailDomains: cfg.registrationDomains}
	providerRuntime.store = core.ProviderStore{Store: store, Lifecycle: &lifecycle}
	base, err := webbase.New(store, version, cfg.origin)
	if err != nil {
		return err
	}
	base.SetOpaqueMode(string(opaqueConfig.Mode))
	base.SetDPoP(dpopGate)
	base.SetProviderConfig(providerRuntime.capabilities)
	providerBrowser := providers.Browser[core.Session]{
		Snapshot: providerRuntime.snapshot, PublicURL: providerRuntime.publicURL, SecureCookies: strings.HasPrefix(providerRuntime.publicURL, "https://"),
		SameOrigin: base.SameOrigin, Authenticate: base.AuthenticateUpload, OptionalCurrent: base.OptionalCurrent,
		Publish: base.PublishSession, Settings: providerRuntime.settings(),
	}
	providerMux := http.NewServeMux()
	if providerRuntime.publicURL != "" && (cfg.providers.oidc || cfg.providers.settings || cfg.providers.mail) {
		if err := providerBrowser.Register(providerMux); err != nil {
			return err
		}
	}
	objects, err := objectstore.New(paths.Objects)
	if err != nil {
		return err
	}
	defer objects.Close()
	themesRoot := cfg.themesDir
	if !cfg.operationsAdmin {
		themesRoot = ""
	}
	themes, closeThemes, err := openOperationsThemes(themesRoot, cfg.forceDefaultTheme)
	if err != nil {
		return err
	}
	defer closeThemes()
	operator := pgadmin.Store{Pool: pool, Record: core.RecordOperationsAdmin}
	if cfg.bus && cfg.operationsAdmin {
		operator.Publish = core.PublishOperationsAdmin
	}
	registeredJobs := append(core.OperationsObjectJobs(objectstore.Backend, objects), pgadmin.HistoryCleanup())
	workerJobs := registeredJobs
	for i := range registeredJobs {
		if registeredJobs[i].Name == admin.CollectorJob {
			registeredJobs[i].IntervalMS = int(collectorInterval.Milliseconds())
			if !cfg.operationsAdmin {
				workerJobs = []admin.Job{registeredJobs[i]}
			}
		}
	}
	editor := core.EditorStore{Store: store, Objects: objects, Backend: objectstore.Backend}
	var textEditing *collab.Service
	if cfg.bus {
		textEditing = collab.New(editor, pgcollab.Documents{}, collab.Yjs{}, 16*1024)
	}
	var office *wopi.Service
	if cfg.wopiEditor != "" {
		office, err = wopi.New(startup, editor, pgcollab.Locks{}, base.AuthenticateUpload, cfg.wopiEditor, cfg.wopiCallback, signingKey(cfg.jwtSecret, "wopi"))
		if err != nil {
			return errors.New("WOPI discovery: " + err.Error())
		}
	}
	base.SetR3Capabilities(webbase.R3Capabilities{
		History: true, Teams: true, Operations: true, Changes: true, Trash: cfg.trash,
		MessageBus: cfg.bus, SharedWorkerBus: cfg.bus && cfg.sharedWorker,
		Search: cfg.search, Photos: cfg.photos, Music: cfg.music, WebPreview: true, PDFPreview: pdf != nil,
		RegistrationEnabled: lifecycle.RegistrationEnabled,
		OperationsAdmin:     cfg.operationsAdmin,
		Collab:              textEditing != nil,
		Wopi:                office != nil,
	})
	libraryStore := pglibrary.Store{Store: store}
	mediaStore := pgmedia.Store{Core: store}
	mediaService, err := media.New(media.Config{
		Authenticate: base.AuthenticateDownload, Pin: pgmedia.PreviewPins(store), Objects: objects,
		PDF: pdf, Thumbnails: true, Concurrency: cfg.mediaConcurrency,
	})
	if err != nil {
		return err
	}
	catalog := store.Sharing()
	uploadCatalog, err := pgupload.New(pool, catalog, catalog, store, objectstore.Backend, pgupload.DefaultLimits())
	if err != nil {
		return err
	}
	uploadCatalog.RequireContinuationAuthorization()
	uploads, err := upload.NewService(uploadCatalog, objects, paths.Staging, upload.DefaultConfig())
	if err != nil {
		return err
	}
	jobs := catalog.Archives()
	delivery := core.ShareDelivery{Catalog: catalog, Jobs: jobs}
	var shareBrowser *sharing.Browser
	if cfg.publicShares {
		origin, err := url.Parse(cfg.origin)
		if err != nil {
			return errors.New("invalid OXICLOUD_PUBLIC_ORIGIN")
		}
		host, _, _ := net.SplitHostPort(cfg.address)
		if err := publicSharingOriginGate(cfg.origin, host, cfg.allowInsecureSharing); err != nil {
			return err
		}
		shareBrowser, err = sharing.NewBrowser(catalog.Links, signingKey(cfg.jwtSecret, "public-sharing"), origin.Scheme == "https")
		if err != nil {
			return err
		}
		base.SetSharing(shareBrowser, catalog)
	}
	archives, err := download.Open(startup, paths.Archives, base.TransferPrincipal, pgdownload.Originals(pool, catalog), objects, jobs, download.DefaultLimits())
	if err != nil {
		return err
	}
	defer archives.Close()
	defer func() { cancelWorkers(); work.Wait() }()
	admission := store.DeliveryAdmission(jobs)
	archives.SetDeliveryAdmission(delivery.Admit)
	archives.AllowPrincipal(func(p contract.Principal, r *http.Request) bool {
		if cfg.providers.externalOriginal && r.Pattern == download.ExternalOriginalRoute {
			return p.Kind == contract.ExternalUser
		}
		return shareBrowser != nil && p.Kind == sharing.VisitorKind
	})
	if err = store.RecoverOriginalPins(startup); err != nil {
		return err
	}
	if err = uploads.Sweep(startup, 100); err != nil {
		return err
	}
	hub := realtime.NewHub()
	outbox := pginbox.Outbox{Pool: pool}
	var listening atomic.Bool
	if cfg.bus {
		ready := make(chan struct{})
		work.Go(func() { superviseRealtime(workers, outbox, hub, &listening, ready) })
		select {
		case <-ready:
		case <-startup.Done():
			return errors.New("initial PostgreSQL realtime LISTEN unavailable: " + startup.Err().Error())
		}
	}
	work.Go(func() { _ = outbox.Work(workers) })
	if cfg.contentSearch {
		work.Go(func() { libraryStore.RunContentWorker(workers, objects) })
	}
	probe := func(ctx context.Context) error {
		if cfg.bus && !listening.Load() {
			return errors.New("PostgreSQL realtime LISTEN unavailable")
		}
		return ready(ctx, pool, dbPaths)
	}

	listener, err := net.Listen("tcp", cfg.address)
	if err != nil {
		return err
	}
	identity := server.Identity{Version: version, SourceSHA: sourceSHA}
	metrics, err := server.ListenMetrics(cfg.metricsAddress, identity)
	if err != nil {
		_ = listener.Close()
		return err
	}
	defer func() { _ = metrics.Close() }()
	originals := http.NewServeMux()
	download.Register(originals, archives)
	if cfg.providers.externalOriginal && (cfg.providers.oidc || cfg.providers.settings || cfg.providers.mail) {
		download.RegisterExternalOriginal(originals, archives)
	}
	ops := http.NewServeMux()
	if err := base.RegisterOperations(ops, signingKey(cfg.jwtSecret, "operations")); err != nil {
		_ = listener.Close()
		return err
	}
	recordTeam := core.RecordTeamOperation
	if cfg.notifyOnShare {
		recordTeam = core.RecordTeamOperationWithNotifications
	}
	officeRoot := http.NewServeMux()
	handler := server.Handler(identity, probe, func(mux *http.ServeMux) {
		base.Register(mux, base.TransferHandler(originals, delivery))
		base.RegisterPrivateDownload(mux, delivery)
		if cfg.providers.externalOriginal && (cfg.providers.oidc || cfg.providers.settings || cfg.providers.mail) {
			mux.Handle(download.ExternalOriginalRoute, base.TransferHandler(originals, delivery))
		}
		// The ZIP preview rides on the originals mux behind the same transfer
		// handler, so share visitors, intents and admission apply unchanged.
		for _, pattern := range []string{download.ArchiveEntriesRoute, download.ArchiveEntryContentRoute} {
			mux.Handle(pattern, base.TransferHandler(originals, delivery))
		}
		// The provider browser owns these subtrees, with exact method checks on its mux.
		if cfg.providers.oidc || cfg.providers.settings || cfg.providers.mail {
			for _, prefix := range []string{"/api/auth/oidc/", "/api/auth/magic-link/", "/api/admin/settings/oidc", "/api/admin/settings/oidc/", "/magic/v1/"} {
				mux.Handle(prefix, providerMux)
			}
		}
		if office != nil {
			office.Register(mux, officeRoot)
		}
		library.Register(mux, libraryStore, base.AuthenticateDownload, library.Features{Search: cfg.search, ContentSearch: cfg.contentSearch})
		if shareBrowser != nil {
			shareBrowser.RegisterOwner(mux, base.AuthenticateDownload)
			public := http.NewServeMux()
			shareBrowser.RegisterPublic(public, delivery.Mint)
			shareBrowser.RegisterPublicUpload(public, (core.ShareUpload{Catalog: catalog, Uploads: uploads}).Create)
			shareBrowser.RegisterPublicSave(public, base.AuthenticateUpload, (core.ShareSave{Catalog: catalog}).Save)
			for _, pattern := range []string{"GET /api/s/{token}", "POST /api/s/{token}/verify", "POST /api/s/{token}/downloads", "POST /api/s/{token}/uploads", "POST /api/s/{token}/save"} {
				var route http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Referrer-Policy", "no-referrer")
					if r.Method == http.MethodPost && !base.SameOrigin(r) {
						sharing.WriteError(w, r, contract.Principal{}, download.ErrForbidden)
						return
					}
					public.ServeHTTP(w, r)
				})
				if strings.HasSuffix(pattern, "/verify") {
					route = sharePasswordRateLimit(route, cfg.sharePasswordRequests, time.Duration(cfg.sharePasswordWindow)*time.Second)
				}
				mux.Handle(pattern, route)
			}
		}
		var publicMedia http.Handler
		if shareBrowser != nil {
			publicMedia = mediaService.RepresentationHandler(base.TransferPrincipal,
				pgdownload.Originals(pool, core.SharePreviewCatalog{SharingCatalog: catalog}))
		}
		ordinaryMedia := mediaService.RepresentationHandler(base.AuthenticateDownload, pgmedia.PreviewPins(store))
		mux.Handle("GET /api/web/files/{id}/preview", base.PublicRepresentation(ordinaryMedia, publicMedia))
		mux.Handle("GET /api/files/{id}/thumbnail/{variant}", base.PublicRepresentation(ordinaryMedia, publicMedia))
		if cfg.photos {
			media.RegisterPhotos(mux, mediaService, store)
		}
		if cfg.music {
			media.RegisterMusic(mux, mediaService, mediaStore)
		}
		base.RegisterAdminDashboard(mux, lifecycle, hub.PeerCount)
		if cfg.operationsAdmin {
			registerOperationsAdmin(mux, base, store, operator, registeredJobs, themes, cfg.providers)
		}
		identityapi.RegisterLifecycle(mux, lifecycle, base.AuthenticateUpload, base.SameOrigin)
		notifications.Register(mux, core.NotificationStore{Store: store}, base.AuthenticateUpload)
		if cfg.trash {
			fileops.Register(mux, pgfileops.Store{Store: store}, base.AuthenticateDownload)
		}
		if cfg.bus {
			realtime.Service{Backend: core.RealtimeStore{Store: store, OperationsAdmin: cfg.operationsAdmin}, Hub: hub,
				Authenticate: base.AuthenticateUpload, Origin: base.SameOrigin, Collab: textEditing,
				Guard: func(next http.Handler) http.Handler { return base.DPoP(dpop.BrowserSession, next) }}.Register(mux)
		}
		upload.Register(mux, uploads, base.UploadPrincipal)
		history.RegisterWithAdmission(mux, pghistory.Store{Core: store}, base.AuthenticateDownload, objects, admission)
		opaqueService.Register(mux, opaque.Browser{
			SameOrigin:   base.SameOrigin,
			Authenticate: base.AuthenticateUpload,
			DPoPDisabled: !dpopGate.Enabled(dpop.BrowserSession),
			Limit: func(next http.Handler) http.Handler {
				return sharePasswordRateLimit(next, cfg.sharePasswordRequests, time.Duration(cfg.sharePasswordWindow)*time.Second)
			},
			RespondSession: func(w http.ResponseWriter, r *http.Request, s opaque.Session) error {
				err := base.PublishBrowserSession(w, r, core.Session{
					Principal: s.Principal, Token: s.Token, Refresh: s.Refresh, CSRF: s.CSRF, Expires: s.Expires,
				}, false)
				if errors.Is(err, core.ErrSession) {
					return identityapi.ErrSession
				}
				return err
			},
		})
		identityapi.Register(mux, core.IdentityStore{Store: store}, base.AuthenticateUpload, locales, func(next http.Handler) http.Handler {
			return base.DPoP(dpop.BrowserSession, next)
		})
		team.Register(mux, core.TeamStore{Store: store, Record: recordTeam}, base.AuthenticateUpload)
		mux.Handle("GET /api/admin/operations", ops)
		mux.Handle("GET /api/admin/operations/export", ops)
		base.RegisterChanges(mux, signingKey(cfg.jwtSecret, "changes"))
	}, staticHandler, func(mux *http.ServeMux) {
		mux.HandleFunc("GET /health", admin.Liveness)
		var settings admin.Settings
		if cfg.operationsAdmin {
			settings = operator
		}
		mux.HandleFunc("GET /themes/active.css", themes.Stylesheet(settings))
	})
	if office != nil {
		page := handler
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/wopi/") {
				w.Header().Set("X-Content-Type-Options", "nosniff")
				officeRoot.ServeHTTP(w, r)
				return
			}
			page.ServeHTTP(w, r)
		})
	}
	work.Go(func() { archives.Run(workers) })
	work.Go(func() {
		if err := metrics.Serve(workers); err != nil {
			log.Printf("metrics listener stopped: %v", err)
		}
	})
	work.Go(func() { operator.RunWorker(workers, workerJobs) })
	work.Go(func() {
		timer := time.NewTicker(collectorInterval)
		defer timer.Stop()
		for workers.Err() == nil {
			if shareBrowser != nil {
				if err := catalog.Links.PruneExpired(workers); err != nil && workers.Err() == nil {
					log.Printf("public share cleanup failed")
				}
			}
			if err := delivery.PrunePrivate(workers); err != nil && workers.Err() == nil {
				log.Printf("private download cleanup failed")
			}
			if err := uploads.Sweep(workers, 100); err != nil && workers.Err() == nil {
				log.Printf("upload cleanup: %v", err)
			}
			if dpopGate.Enabled(dpop.BrowserSession) {
				for workers.Err() == nil {
					pruned, err := pgdpop.PruneExpired(workers, pool)
					if err != nil && workers.Err() == nil {
						log.Printf("DPoP replay cleanup: %v", err)
					}
					if pruned < 1000 {
						break
					}
				}
			}
			schedule, cancel := context.WithTimeout(workers, 3*time.Second)
			err := operator.ScheduleCollector(schedule, func(ctx context.Context, tx pgx.Tx) (bool, error) {
				return core.HasOperationsGarbage(ctx, tx, objectstore.Backend)
			})
			cancel()
			if err != nil && workers.Err() == nil {
				log.Print("object cleanup scheduling unavailable")
			}
			if cfg.bus {
				if err := editor.SweepExpiredEdits(workers); err != nil && workers.Err() == nil {
					log.Printf("editor stage cleanup: %v", err)
				}
			}
			select {
			case <-workers.Done():
			case <-timer.C:
			}
		}
	})
	requestContext, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	var requestGate sync.Mutex
	var requests sync.WaitGroup
	draining := false
	httpServer := &http.Server{
		BaseContext: func(net.Listener) context.Context { return requestContext },
		Handler: metrics.Instrument(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestGate.Lock()
			if draining {
				requestGate.Unlock()
				http.Error(w, "Server is shutting down", http.StatusServiceUnavailable)
				return
			}
			requests.Add(1)
			requestGate.Unlock()
			defer requests.Done()
			handler.ServeHTTP(w, r)
		})),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       time.Minute,
	}
	shutdown := make(chan struct{})
	serving, cancelServing := context.WithCancel(ctx)
	go func() {
		defer close(shutdown)
		<-serving.Done()
		requestGate.Lock()
		draining = true
		requestGate.Unlock()
		stopping, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if httpServer.Shutdown(stopping) != nil {
			cancelRequests()
			_ = httpServer.Close()
		}
		_ = metrics.Shutdown(stopping)
		requests.Wait()
	}()
	log.Printf("listening on %s", listener.Addr())
	if metrics != nil {
		log.Printf("metrics listening on %s", metrics.Addr())
	}
	err = httpServer.Serve(listener)
	cancelServing()
	<-shutdown
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func superviseRealtime(ctx context.Context, outbox pginbox.Outbox, hub *realtime.Hub, listening *atomic.Bool, initial chan struct{}) {
	for ctx.Err() == nil {
		err := outbox.Listen(ctx, func() {
			hub.SetListening(true)
			listening.Store(true)
			if initial != nil {
				close(initial)
				initial = nil
			}
		}, hub.Publish)
		listening.Store(false)
		hub.SetListening(false)
		if ctx.Err() != nil {
			return
		}
		log.Printf("realtime listener disconnected: %v", err)
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}

func signingKey(secret, purpose string) (result [32]byte) {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("oxicloud-go-r3:" + purpose))
	mac.Sum(result[:0])
	return result
}

// publicSharingOriginGate decides whether public sharing may start without an
// https public origin. Share links and visitor cookies are only safe when the
// browser reaches the server on loopback; anywhere else (Docker's 0.0.0.0
// bind included) the operator must opt in explicitly for development.
func publicSharingOriginGate(origin, host string, allowInsecure bool) error {
	if origin != "" || net.ParseIP(host).IsLoopback() {
		return nil
	}
	if !allowInsecure {
		return errors.New("public sharing requires OXICLOUD_PUBLIC_ORIGIN outside loopback")
	}
	slog.Warn("public sharing enabled without HTTPS origin (OXICLOUD_ALLOW_INSECURE_SHARING=true); development/loopback only")
	return nil
}
