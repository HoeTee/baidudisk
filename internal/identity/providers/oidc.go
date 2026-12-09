package providers

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

var (
	ErrDisabled        = errors.New("identity provider disabled")
	ErrInvalid         = errors.New("invalid provider input")
	ErrFlow            = errors.New("invalid, expired or consumed browser flow")
	ErrIneligible      = errors.New("account is not eligible for this provider")
	ErrLinked          = errors.New("account already linked")
	ErrLinkedElsewhere = errors.New("identity already linked elsewhere")
	ErrEmail           = errors.New("provider email does not match")
	ErrNoEmail         = errors.New("provider did not prove ownership of an email")
	ErrNoAlternative   = errors.New("no alternative authentication method")
	ErrConfirm         = errors.New("browser confirmation required")
	ErrBusy            = errors.New("browser flow capacity exhausted")
)

type OIDCConfig struct {
	Issuer, ClientID, ClientSecret, Name, RedirectURL string
	Scopes                                            []string
}

type Discovery struct {
	Issuer        string `json:"issuer"`
	Authorization string `json:"authorization_endpoint"`
	Token         string `json:"token_endpoint"`
	JWKS          string `json:"jwks_uri"`
	UserInfo      string `json:"userinfo_endpoint"`
}

type OIDC struct {
	issuer, name string
	oauth        oauth2.Config
	http         *http.Client
	id, logout   *oidc.IDTokenVerifier
}

type Subject struct {
	Issuer, ID, SID, Email string
	IssuedAt               time.Time
}

type Logout struct {
	Issuer, Subject, SID, ID string
	IssuedAt                 time.Time
}

const LogoutLifetime = 5 * time.Minute
const logoutEvent = "http://schemas.openid.net/event/backchannel-logout"

func endpoint(raw string, allowLoopback bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || allowLoopback && u.Scheme == "http" && ip != nil && ip.IsLoopback()
}

func providerClient(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	copy := *client
	copy.Timeout = 8 * time.Second
	copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &copy
}

// Discover validates one explicitly configured issuer. Use a transport with
// restricted egress when accepting runtime issuer edits from a settings page.
func Discover(ctx context.Context, issuer string, client *http.Client, allowLoopback bool) (Discovery, error) {
	_, metadata, err := discover(ctx, issuer, providerClient(client), allowLoopback)
	return metadata, err
}

func discover(ctx context.Context, issuer string, client *http.Client, allowLoopback bool) (*oidc.Provider, Discovery, error) {
	if !endpoint(issuer, allowLoopback) || strings.Contains(issuer, "?") || len(issuer) > 1024 {
		return nil, Discovery{}, ErrInvalid
	}
	OP, err := oidc.NewProvider(oidc.ClientContext(ctx, client), issuer)
	if err != nil {
		return nil, Discovery{}, ErrInvalid
	}
	var metadata Discovery
	if err = OP.Claims(&metadata); err != nil || metadata.Issuer != issuer ||
		!endpoint(metadata.Authorization, allowLoopback) || !endpoint(metadata.Token, allowLoopback) ||
		!endpoint(metadata.JWKS, allowLoopback) || metadata.UserInfo != "" && !endpoint(metadata.UserInfo, allowLoopback) {
		return nil, Discovery{}, ErrInvalid
	}
	if trusted, ok := client.Transport.(interface{ AllowsURL(*url.URL) bool }); ok {
		for _, raw := range []string{metadata.Authorization, metadata.Token, metadata.JWKS, metadata.UserInfo} {
			if raw == "" {
				continue
			}
			endpoint, err := url.Parse(raw)
			if err != nil || !trusted.AllowsURL(endpoint) {
				return nil, Discovery{}, ErrInvalid
			}
		}
	}
	return OP, metadata, nil
}

func NewOIDC(ctx context.Context, cfg OIDCConfig, client *http.Client, allowLoopback bool) (*OIDC, error) {
	if cfg.ClientID == "" || len(cfg.ClientID) > 512 || !endpoint(cfg.RedirectURL, allowLoopback) {
		return nil, ErrInvalid
	}
	client = providerClient(client)
	OP, _, err := discover(ctx, cfg.Issuer, client, allowLoopback)
	if err != nil {
		return nil, err
	}
	scopes := []string{oidc.ScopeOpenID}
	for _, scope := range cfg.Scopes {
		if scope != oidc.ScopeOpenID {
			scopes = append(scopes, scope)
		}
	}
	name := cfg.Name
	if name == "" {
		name = "OpenID Connect"
	}
	clientContext := oidc.ClientContext(context.Background(), client)
	normal := &oidc.Config{ClientID: cfg.ClientID}
	backchannel := &oidc.Config{ClientID: cfg.ClientID, SkipExpiryCheck: true}
	return &OIDC{
		issuer: cfg.Issuer, name: name, http: client,
		oauth: oauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Endpoint: OP.Endpoint(), RedirectURL: cfg.RedirectURL, Scopes: scopes},
		id:    OP.VerifierContext(clientContext, normal), logout: OP.VerifierContext(clientContext, backchannel),
	}, nil
}

func (p *OIDC) Issuer() string { return p.issuer }
func (p *OIDC) Name() string   { return p.name }

func (p *OIDC) Authorize(state, nonce, verifier string) string {
	return p.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
}

func (p *OIDC) Exchange(ctx context.Context, code, nonce, verifier string) (Subject, error) {
	if code == "" || len(code) > 4096 {
		return Subject{}, ErrInvalid
	}
	ctx = oidc.ClientContext(ctx, p.http)
	tokens, err := p.oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Subject{}, ErrInvalid
	}
	raw, ok := tokens.Extra("id_token").(string)
	if !ok || len(raw) > 16384 {
		return Subject{}, ErrInvalid
	}
	id, err := p.id.Verify(ctx, raw)
	if err != nil || id.Issuer != p.issuer || id.Subject == "" || len(id.Subject) > 255 ||
		id.IssuedAt.IsZero() || id.IssuedAt.After(time.Now().Add(time.Minute)) ||
		subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(nonce)) != 1 {
		return Subject{}, ErrInvalid
	}
	if id.AccessTokenHash != "" && id.VerifyAccessToken(tokens.AccessToken) != nil {
		return Subject{}, ErrInvalid
	}
	var claims struct {
		Email           string          `json:"email"`
		Verified        bool            `json:"email_verified"`
		SID             string          `json:"sid"`
		AuthorizedParty string          `json:"azp"`
		Events          json.RawMessage `json:"events"`
	}
	if err = id.Claims(&claims); err != nil || len(claims.SID) > 255 || len(claims.Email) > 254 ||
		len(claims.Events) != 0 || len(id.Audience) != 1 ||
		claims.AuthorizedParty != "" && claims.AuthorizedParty != p.oauth.ClientID {
		return Subject{}, ErrInvalid
	}
	if !claims.Verified {
		claims.Email = ""
	}
	return Subject{Issuer: id.Issuer, ID: id.Subject, SID: claims.SID, Email: claims.Email, IssuedAt: id.IssuedAt}, nil
}

func (p *OIDC) VerifyLogout(ctx context.Context, raw string, now time.Time) (Logout, error) {
	if raw == "" || len(raw) > 16384 {
		return Logout{}, ErrInvalid
	}
	jwt, err := p.logout.Verify(ctx, raw)
	if err != nil || jwt.Issuer != p.issuer || len(jwt.Audience) != 1 ||
		!jwt.Expiry.IsZero() && !now.Before(jwt.Expiry) ||
		!jwt.IssuedAt.After(now.Add(-LogoutLifetime)) || jwt.IssuedAt.After(now.Add(time.Minute)) {
		return Logout{}, ErrInvalid
	}
	var claims struct {
		SID    string                     `json:"sid"`
		ID     string                     `json:"jti"`
		Nonce  json.RawMessage            `json:"nonce"`
		Events map[string]json.RawMessage `json:"events"`
	}
	if err = jwt.Claims(&claims); err != nil || len(claims.Nonce) != 0 || claims.ID == "" ||
		len(claims.ID) > 255 || len(jwt.Subject) > 255 || len(claims.SID) > 255 || jwt.Subject == "" && claims.SID == "" {
		return Logout{}, ErrInvalid
	}
	var event map[string]json.RawMessage
	if err = json.Unmarshal(claims.Events[logoutEvent], &event); err != nil || event == nil {
		return Logout{}, ErrInvalid
	}
	return Logout{Issuer: jwt.Issuer, Subject: jwt.Subject, SID: claims.SID, ID: claims.ID, IssuedAt: jwt.IssuedAt}, nil
}
