package main

import (
	"context"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	admin "github.com/AtalayaLabs/OxiCloud/internal/operationsadmin"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgadmin "github.com/AtalayaLabs/OxiCloud/internal/postgres/operationsadmin"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	themesassets "github.com/AtalayaLabs/OxiCloud/resources/themes"
)

const collectorInterval = 10 * time.Second

func openOperationsThemes(dir string, forced bool) (*admin.Themes, func() error, error) {
	source := fs.FS(themesassets.Bundled)
	closeSource := func() error { return nil }
	if dir != "" {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, closeSource, err
		}
		source, closeSource = root.FS(), root.Close
	}
	themes, err := admin.NewThemes(themesassets.Default, source, forced)
	if err != nil {
		_ = closeSource()
	}
	return themes, closeSource, err
}

func registerOperationsAdmin(mux *http.ServeMux, base *webbase.API, store core.Store, operator pgadmin.Store,
	jobs []admin.Job, themes *admin.Themes, options providerOptions,
) {
	diagnostics := admin.Diagnostics{
		SMTP: admin.SMTPInfo{UserState: "not_set"},
		Storage: admin.StorageInfo{CurrentBackend: objectstore.Backend, Entries: []admin.StorageEntry{{
			Name: "local", Backend: objectstore.Backend, Active: true, EncryptionPairs: []struct{}{},
		}}},
		SampleStorage: func(ctx context.Context) (admin.StorageSample, error) {
			return store.OperationsStorageSample(ctx, objectstore.Backend)
		},
	}
	if options.mail {
		host, port, _ := net.SplitHostPort(options.mailEndpoint)
		portNumber, _ := strconv.Atoi(port)
		plaintext := options.fixtureLoopback && net.ParseIP(host).IsLoopback()
		tlsMode := "starttls"
		if plaintext {
			tlsMode = "none"
		}
		diagnostics.SMTP = admin.SMTPInfo{
			Enabled: true, Host: host, Port: portNumber, From: options.mailFrom, TLS: tlsMode, UserState: "not_set",
		}
		diagnostics.TestSMTP = func(ctx context.Context, to string) (int, error) {
			err := deliverMail(ctx, options.mailEndpoint, host, options.mailFrom, plaintext, to,
				"OxiCloud SMTP test", "This test was requested by an OxiCloud administrator.")
			if err != nil {
				return 0, err
			}
			return 250, nil
		}
	}
	admin.HTTP{Authenticate: base.OperationsAdminAccess, Store: operator, Registry: jobs,
		Settings: operator, Themes: themes, Diagnostics: &diagnostics}.Register(mux)
	mux.HandleFunc("GET /api/status", base.OperationsStatus(operator))
}
