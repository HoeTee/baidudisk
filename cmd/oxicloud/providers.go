package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type providerOptions struct {
	issuer, client, secret, name, mailEndpoint, mailFrom    string
	settings, oidc, mail, fixtureLoopback, externalOriginal bool
}

func readProviderOptions() (providerOptions, error) {
	o := providerOptions{
		issuer:       strings.TrimSpace(os.Getenv("OXICLOUD_OIDC_ISSUER_URL")),
		client:       os.Getenv("OXICLOUD_OIDC_CLIENT_ID"),
		secret:       os.Getenv("OXICLOUD_OIDC_CLIENT_SECRET"),
		name:         os.Getenv("OXICLOUD_OIDC_PROVIDER_NAME"),
		mailEndpoint: os.Getenv("OXICLOUD_MAGIC_LINK_SMTP_ADDRESS"),
		mailFrom:     os.Getenv("OXICLOUD_MAGIC_LINK_SMTP_FROM"),
	}
	for _, flag := range []struct {
		name  string
		value *bool
	}{
		{"OXICLOUD_ENABLE_OIDC", &o.oidc},
		{"OXICLOUD_ENABLE_OIDC_SETTINGS", &o.settings},
		{"OXICLOUD_ENABLE_MAGIC_LINK", &o.mail},
		{"OXICLOUD_ENABLE_EXTERNAL_ORIGINAL", &o.externalOriginal},
		{"OXICLOUD_PROVIDER_FIXTURE_LOOPBACK", &o.fixtureLoopback},
	} {
		switch strings.ToLower(strings.TrimSpace(os.Getenv(flag.name))) {
		case "", "false", "0":
		case "true", "1":
			*flag.value = true
		default:
			return o, errors.New("invalid " + flag.name)
		}
	}
	return o, nil
}

type providerConfig struct {
	Enabled                                bool
	Issuer, ClientID, Secret, Name, Scopes string
}

type providerRuntime struct {
	mu        sync.RWMutex
	save      sync.Mutex
	pool      *pgxpool.Pool
	store     core.ProviderStore
	options   providerOptions
	state     providerConfig
	oidc      *providers.OIDC
	mail      providers.Mailer
	client    *http.Client
	publicURL string
	seal      cipher.AEAD
}

type issuerTransport struct {
	issuer *url.URL
	base   *http.Transport
}

func (t issuerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !t.AllowsURL(r.URL) {
		return nil, providers.ErrInvalid
	}
	return t.base.RoundTrip(r)
}

func (t issuerTransport) AllowsURL(u *url.URL) bool {
	return u.Scheme == t.issuer.Scheme && u.Host == t.issuer.Host && u.User == nil && u.Fragment == "" && u.Opaque == ""
}

func openProviders(ctx, workers context.Context, cfg config, pool *pgxpool.Pool) (*providerRuntime, error) {
	r := &providerRuntime{pool: pool, options: cfg.providers, publicURL: cfg.origin}
	o := r.options
	if !o.oidc && !o.settings && !o.mail {
		return r, nil
	}
	if r.publicURL == "" {
		host, _, _ := net.SplitHostPort(cfg.address)
		if !o.fixtureLoopback || !net.ParseIP(host).IsLoopback() {
			return nil, errors.New("browser providers require OXICLOUD_PUBLIC_ORIGIN")
		}
		r.publicURL = "http://" + cfg.address
	}
	if o.mail {
		mailer, err := openSignInMail(workers, o.mailEndpoint, o.mailFrom, o.fixtureLoopback)
		if err != nil {
			return nil, err
		}
		r.mail = mailer
	}
	if !o.oidc && !o.settings {
		return r, nil
	}
	issuer, err := url.Parse(o.issuer)
	if err != nil || issuer.Hostname() == "" || issuer.User != nil || issuer.Fragment != "" || issuer.RawQuery != "" ||
		(issuer.Scheme != "https" && !(issuer.Scheme == "http" && o.fixtureLoopback && net.ParseIP(issuer.Hostname()).IsLoopback())) {
		return nil, errors.New("configure a trusted OIDC issuer")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	trust := issuerTransport{issuer, transport}
	r.client = &http.Client{Transport: trust}
	key := signingKey(cfg.jwtSecret, "oidc-settings")
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	r.seal, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	var encrypted []byte
	err = pool.QueryRow(ctx, "SELECT settings FROM oxi_go.browser_oidc_settings WHERE singleton").Scan(&encrypted)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		r.state = providerConfig{o.oidc, o.issuer, o.client, o.secret, o.name, "openid email profile"}
	case err != nil:
		return nil, errors.New("load browser provider settings")
	default:
		raw, e := r.seal.Open(nil, nil, encrypted, nil)
		if e != nil || json.Unmarshal(raw, &r.state) != nil {
			return nil, errors.New("read encrypted browser provider settings")
		}
	}
	oidc, err := r.prepare(ctx, r.state)
	if err != nil {
		return nil, errors.New("validate browser provider settings")
	}
	if err := r.persist(ctx, r.state, contract.Principal{}); err != nil {
		return nil, errors.New("store browser provider settings")
	}
	r.oidc = oidc
	return r, nil
}

func (r *providerRuntime) discover(ctx context.Context, issuer string) (providers.Discovery, error) {
	if issuer != r.options.issuer || r.client == nil {
		return providers.Discovery{}, providers.ErrInvalid
	}
	return providers.Discover(ctx, issuer, r.client, r.options.fixtureLoopback)
}

func (r *providerRuntime) prepare(ctx context.Context, state providerConfig) (*providers.OIDC, error) {
	if state.Issuer != r.options.issuer || len(state.Secret) > 4096 || len(state.Name) > 100 || len(state.Scopes) > 512 {
		return nil, providers.ErrInvalid
	}
	for _, scope := range strings.Fields(state.Scopes) {
		if scope != "openid" && scope != "email" && scope != "profile" {
			return nil, providers.ErrInvalid
		}
	}
	if !state.Enabled {
		return nil, nil
	}
	return providers.NewOIDC(ctx, providers.OIDCConfig{
		Issuer: state.Issuer, ClientID: state.ClientID, ClientSecret: state.Secret, Name: state.Name,
		RedirectURL: r.publicURL + "/api/auth/oidc/callback", Scopes: strings.Fields(state.Scopes),
	}, r.client, r.options.fixtureLoopback)
}

func (r *providerRuntime) persist(ctx context.Context, state providerConfig, actor contract.Principal) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	encrypted := r.seal.Seal(nil, nil, raw, nil)
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if actor.UserID != "" {
			if err := r.currentStore().WriteAdminSettings(ctx, tx, actor); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, "SELECT singleton FROM oxi_go.policy_fence FOR UPDATE"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO oxi_go.browser_oidc_settings(singleton, issuer, enabled, settings)
   VALUES (true,$1,$2,$3) ON CONFLICT(singleton) DO UPDATE
   SET issuer=excluded.issuer, enabled=excluded.enabled, settings=excluded.settings`, state.Issuer, state.Enabled, encrypted)
		return err
	})
}

func (r *providerRuntime) snapshot() providers.Runtime[core.Session] {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return providers.Runtime[core.Session]{Store: r.snapshotStore(), OIDC: r.oidc, Mail: r.mail}
}

func (r *providerRuntime) snapshotStore() core.ProviderStore {
	store := r.store
	store.PersistedPolicy = true
	store.MailEnabled = r.mail != nil
	if r.oidc != nil {
		store.OIDCIssuer = r.oidc.Issuer()
	}
	return store
}

func (r *providerRuntime) currentStore() core.ProviderStore {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.snapshotStore()
}

func (r *providerRuntime) capabilities() (issuer, name string, mail, settings bool) {
	current := r.snapshot()
	if current.OIDC != nil {
		issuer, name = current.OIDC.Issuer(), current.OIDC.Name()
	}
	return issuer, name, current.Mail != nil, r.options.settings
}

func (r *providerRuntime) settings() *providers.Settings {
	if !r.options.settings {
		return nil
	}
	return &providers.Settings{
		Read: func(context.Context) (providers.OIDCSettings, error) {
			r.mu.RLock()
			defer r.mu.RUnlock()
			return providers.OIDCSettings{Issuer: r.state.Issuer, ClientID: r.state.ClientID, SecretSet: r.state.Secret != "",
				Scopes: r.state.Scopes, ProviderName: r.state.Name, EnvOverrides: []string{"issuer_url"}}, nil
		},
		Validate: r.discover,
		Save: func(ctx context.Context, actor contract.Principal, in providers.OIDCSettingsInput) error {
			r.mu.RLock()
			previous := r.state
			r.mu.RUnlock()
			if in.Issuer != r.options.issuer {
				return providers.ErrSettingsConflict
			}
			next := previous
			next.Enabled, next.ClientID = in.Enabled, in.ClientID
			if in.ClientSecret != nil && *in.ClientSecret != "" {
				next.Secret = *in.ClientSecret
			}
			if in.ProviderName != nil {
				next.Name = *in.ProviderName
			}
			if in.Scopes != nil {
				next.Scopes = *in.Scopes
			}
			oidc, err := r.prepare(ctx, next)
			if err != nil {
				return err
			}
			// Serialize saves without holding the runtime mutex while waiting for the database fence.
			r.save.Lock()
			defer r.save.Unlock()
			r.mu.RLock()
			unchanged := r.state == previous
			r.mu.RUnlock()
			if !unchanged {
				return providers.ErrSettingsConflict
			}
			if err := r.persist(ctx, next, actor); err != nil {
				if errors.Is(err, identity.ErrSession) || errors.Is(err, identity.ErrDenied) || errors.Is(err, identity.ErrPasswordPending) {
					return err
				}
				return providers.ErrBusy
			}
			r.mu.Lock()
			r.state, r.oidc = next, oidc
			r.mu.Unlock()
			return nil
		},
	}
}
