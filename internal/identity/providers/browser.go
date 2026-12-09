package providers

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
)

type BrowserStore[S any] interface {
	SaveFlow(context.Context, Key, Key, Flow, time.Duration) error
	TakeAuthorize(context.Context, Key, Key) (Flow, error)
	AbandonMail(context.Context, Key) error
	OIDCAccount(context.Context, Subject) (Binding, error)
	MailAccount(context.Context, string) (contract.UserID, string, error)
	AllowMailSend(context.Context, string) (bool, error)
	Redeem(context.Context, FlowKind, Key, Key, bool, contract.UserID) (S, error)
	StartLink(context.Context, contract.Principal) error
	Link(context.Context, contract.Principal, Subject) error
	Unlink(context.Context, contract.Principal) error
	LogoutOIDC(context.Context, Logout) error
	AdminSettingsAccess(context.Context, contract.Principal, bool) error
}

// Mailer accepts a message into a bounded local queue. Acceptance must not
// wait for SMTP. The adapter owns delivery, retry policy, and secret redaction.
type Mailer interface {
	EnqueueSignIn(context.Context, string, string) error
}

type Runtime[S any] struct {
	Store BrowserStore[S]
	OIDC  *OIDC
	Mail  Mailer
}

type Browser[S any] struct {
	// Snapshot supplies the currently active provider and matching store
	// configuration when the deployment supports hot reload.
	Snapshot      func() Runtime[S]
	Store         BrowserStore[S]
	OIDC          *OIDC
	Mail          Mailer
	MailTTL       time.Duration
	PublicURL     string
	SecureCookies bool
	SameOrigin    func(*http.Request) bool
	Authenticate  func(*http.Request, bool) (contract.Principal, error)
	// OptionalCurrent returns the current user for a valid access or refresh
	// session. It never derives a user from an expired or invalid credential.
	OptionalCurrent func(*http.Request) contract.UserID
	// Publish writes the normal session cookies. For exchange it also returns
	// the existing auth response. For mail it returns the normal redirect.
	Publish  func(http.ResponseWriter, *http.Request, S, bool)
	Settings *Settings
}

const oidcCookie = "oxicloud_oidc_browser"
const mailCookie = "oxicloud_magic_request"

func (b Browser[S]) Register(mux *http.ServeMux) error {
	origin, err := url.Parse(b.PublicURL)
	if err != nil || !endpoint(b.PublicURL, !b.SecureCookies) || origin.RawQuery != "" ||
		strings.HasSuffix(origin.Path, "/") && origin.Path != "/" ||
		b.Store == nil && b.Snapshot == nil || b.SameOrigin == nil || b.Authenticate == nil || b.OptionalCurrent == nil || b.Publish == nil {
		return ErrInvalid
	}
	if b.MailTTL == 0 {
		b.MailTTL = DefaultMailLifetime
	}
	if b.MailTTL < time.Second || b.MailTTL > DefaultMailLifetime {
		return ErrInvalid
	}
	b.PublicURL = strings.TrimSuffix(b.PublicURL, "/")
	b.SecureCookies = origin.Scheme == "https"
	prefix := strings.TrimSuffix(origin.EscapedPath(), "/")
	register := func(pattern string, h func(Browser[S], http.ResponseWriter, *http.Request)) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+prefix+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			current := b
			if b.Snapshot != nil {
				active := b.Snapshot()
				current.Store, current.OIDC, current.Mail = active.Store, active.OIDC, active.Mail
			}
			if current.Store == nil {
				browserError(w, ErrBusy)
				return
			}
			h(current, w, r)
		})
	}
	register("GET /api/auth/oidc/authorize", Browser[S].authorize)
	register("GET /api/auth/oidc/callback", Browser[S].callback)
	register("POST /api/auth/oidc/exchange", Browser[S].exchange)
	register("POST /api/auth/oidc/link/start", Browser[S].linkStart)
	register("POST /api/auth/oidc/unlink", Browser[S].unlink)
	register("POST /api/auth/oidc/backchannel-logout", Browser[S].backchannel)
	register("POST /api/auth/magic-link/send", Browser[S].sendMail)
	register("GET /magic/v1/{token}", Browser[S].redeemMail)
	register("POST /magic/v1/{token}", Browser[S].redeemMail)
	if b.Settings != nil && b.Settings.Read != nil {
		register("GET /api/admin/settings/oidc", Browser[S].settingsRead)
		register("PUT /api/admin/settings/oidc", Browser[S].settingsSave)
		register("POST /api/admin/settings/oidc/test", Browser[S].settingsTest)
	}
	return nil
}

func browserKey(r *http.Request, name string) Key {
	c, err := r.Cookie(name)
	if err != nil {
		return Key{}
	}
	key, _ := TokenKey(c.Value)
	return key
}

func (b Browser[S]) setBrowser(w http.ResponseWriter, name, raw string, ttl time.Duration) {
	path := "/"
	if origin, err := url.Parse(b.PublicURL); err == nil && origin.Path != "" {
		path = origin.Path + "/"
	}
	age := int(ttl.Seconds())
	if raw == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: raw, Path: path, Secure: b.SecureCookies, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: age})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func readJSON(w http.ResponseWriter, r *http.Request, value any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return ErrInvalid
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if decoder.Decode(value) != nil || decoder.Decode(new(any)) != io.EOF {
		return ErrInvalid
	}
	return nil
}

func reject(w http.ResponseWriter, status int, key, message string) {
	writeJSON(w, status, map[string]string{"error": message, "message": message, "error_type": key})
}

func browserError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrDisabled):
		reject(w, 404, "OidcDisabled", "OIDC is not enabled.")
	case errors.Is(err, ErrInvalid):
		reject(w, 400, "InvalidInput", "Invalid provider request.")
	case errors.Is(err, ErrFlow), errors.Is(err, ErrIneligible), errors.Is(err, identity.ErrSession):
		reject(w, 401, "Unauthorized", "Sign-in could not be completed.")
	case errors.Is(err, identity.ErrPasswordPending):
		reject(w, 403, "PasswordChangeRequired", "Change your password to continue.")
	case errors.Is(err, ErrSettingsConflict):
		reject(w, 409, "Conflict", "Provider setting is managed by the deployment.")
	case errors.Is(err, ErrLinked), errors.Is(err, ErrLinkedElsewhere):
		reject(w, 409, "Conflict", "An OIDC identity is already linked.")
	case errors.Is(err, ErrNoAlternative):
		reject(w, 403, "NoAlternativeAuth", "Set another authentication method before unlinking.")
	case errors.Is(err, identity.ErrDenied):
		reject(w, 403, "Forbidden", "Access denied.")
	case errors.Is(err, ErrBusy):
		reject(w, 503, "ServiceUnavailable", "Sign-in is temporarily unavailable.")
	default:
		reject(w, 500, "InternalError", "The provider operation could not be completed.")
	}
}

func (b Browser[S]) oidcEnabled(w http.ResponseWriter) bool {
	if b.OIDC != nil {
		return true
	}
	browserError(w, ErrDisabled)
	return false
}

func (b Browser[S]) start(w http.ResponseWriter, r *http.Request, actor contract.Principal) (string, error) {
	rawBrowser := NewToken()
	browser, _ := TokenKey(rawBrowser)
	state := NewToken()
	key, _ := TokenKey(state)
	flow := Flow{Kind: AuthorizeFlow, Actor: actor, Issuer: b.OIDC.Issuer(), Nonce: NewToken(), Verifier: NewToken()}
	if err := b.Store.SaveFlow(r.Context(), key, browser, flow, AuthorizeLifetime); err != nil {
		return "", err
	}
	b.setBrowser(w, oidcCookie, rawBrowser, AuthorizeLifetime+ExchangeLifetime)
	return b.OIDC.Authorize(state, flow.Nonce, flow.Verifier), nil
}

func (b Browser[S]) authorize(w http.ResponseWriter, r *http.Request) {
	if !b.oidcEnabled(w) {
		return
	}
	location, err := b.start(w, r, contract.Principal{})
	if err != nil {
		browserError(w, err)
		return
	}
	http.Redirect(w, r, location, http.StatusTemporaryRedirect)
}

func (b Browser[S]) linkStart(w http.ResponseWriter, r *http.Request) {
	if !b.oidcEnabled(w) {
		return
	}
	actor, err := b.Authenticate(r, true)
	if err == nil {
		err = b.Store.StartLink(r.Context(), actor)
	}
	if err != nil {
		browserError(w, err)
		return
	}
	location, err := b.start(w, r, actor)
	if err != nil {
		browserError(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"authorize_url": location})
}

func (b Browser[S]) unlink(w http.ResponseWriter, r *http.Request) {
	if !b.oidcEnabled(w) {
		return
	}
	actor, err := b.Authenticate(r, true)
	if err == nil {
		err = b.Store.Unlink(r.Context(), actor)
	}
	if err != nil {
		browserError(w, err)
		return
	}
	w.WriteHeader(200)
}

func linkError(err error) string {
	switch {
	case errors.Is(err, ErrNoEmail):
		return "email_not_provided"
	case errors.Is(err, ErrEmail):
		return "email_mismatch"
	case errors.Is(err, ErrLinkedElsewhere):
		return "already_linked_elsewhere"
	case errors.Is(err, ErrLinked):
		return "already_linked"
	default:
		return "session_expired"
	}
}

func (b Browser[S]) callback(w http.ResponseWriter, r *http.Request) {
	if !b.oidcEnabled(w) {
		return
	}
	q := r.URL.Query()
	key, valid := TokenKey(q.Get("state"))
	browser := browserKey(r, oidcCookie)
	if !valid || browser == (Key{}) {
		auditTransport("oidc.callback", "invalid_browser_state")
		http.Redirect(w, r, b.PublicURL+"/login?error=oidc_failed", http.StatusSeeOther)
		return
	}
	flow, err := b.Store.TakeAuthorize(r.Context(), key, browser)
	if err != nil || flow.Issuer != b.OIDC.Issuer() {
		auditTransport("oidc.callback", "invalid_browser_state")
		http.Redirect(w, r, b.PublicURL+"/login?error=oidc_failed", http.StatusSeeOther)
		return
	}
	subject, err := b.OIDC.Exchange(r.Context(), q.Get("code"), flow.Nonce, flow.Verifier)
	if err != nil {
		auditTransport("oidc.callback", "provider_verification_failed")
		if flow.Actor.UserID != "" {
			http.Redirect(w, r, b.PublicURL+"/profile?link_error=session_expired", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, b.PublicURL+"/login?error=oidc_failed", http.StatusSeeOther)
		return
	}
	if flow.Actor.UserID != "" {
		err = b.Store.Link(r.Context(), flow.Actor, subject)
		target := "/profile?linked=1"
		if err != nil {
			target = "/profile?link_error=" + linkError(err)
		}
		b.setBrowser(w, oidcCookie, "", 0)
		http.Redirect(w, r, b.PublicURL+target, http.StatusSeeOther)
		return
	}
	binding, err := b.Store.OIDCAccount(r.Context(), subject)
	if err != nil {
		http.Redirect(w, r, b.PublicURL+"/login?error=oidc_failed", http.StatusSeeOther)
		return
	}
	code := NewToken()
	exchange, _ := TokenKey(code)
	if err = b.Store.SaveFlow(r.Context(), exchange, browser, Flow{Kind: ExchangeFlow, User: binding.User, Subject: subject, BindingGeneration: binding.Generation}, ExchangeLifetime); err != nil {
		browserError(w, err)
		return
	}
	http.Redirect(w, r, b.PublicURL+"/login?oidc_code="+code, http.StatusSeeOther)
}

func (b Browser[S]) exchange(w http.ResponseWriter, r *http.Request) {
	if !b.oidcEnabled(w) {
		return
	}
	if !b.SameOrigin(r) {
		auditTransport("oidc.exchange", "origin")
		browserError(w, identity.ErrDenied)
		return
	}
	var input struct {
		Code string `json:"code"`
	}
	if err := readJSON(w, r, &input); err != nil {
		browserError(w, err)
		return
	}
	key, ok := TokenKey(input.Code)
	browser := browserKey(r, oidcCookie)
	if !ok || browser == (Key{}) {
		auditTransport("oidc.exchange", "invalid_browser_state")
		browserError(w, ErrFlow)
		return
	}
	session, err := b.Store.Redeem(r.Context(), ExchangeFlow, key, browser, false, b.OptionalCurrent(r))
	if err != nil {
		browserError(w, err)
		return
	}
	b.setBrowser(w, oidcCookie, "", 0)
	b.Publish(w, r, session, false)
}

func (b Browser[S]) backchannel(w http.ResponseWriter, r *http.Request) {
	if !b.oidcEnabled(w) {
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	r.Body = http.MaxBytesReader(w, r.Body, 24*1024)
	if media != "application/x-www-form-urlencoded" || r.ParseForm() != nil || len(r.PostForm["logout_token"]) != 1 {
		auditTransport("oidc.logout", "invalid_logout_token")
		browserError(w, ErrInvalid)
		return
	}
	event, err := b.OIDC.VerifyLogout(r.Context(), r.PostForm.Get("logout_token"), time.Now())
	if err != nil {
		auditTransport("oidc.logout", "invalid_logout_token")
		browserError(w, err)
		return
	}
	if err = b.Store.LogoutOIDC(r.Context(), event); err != nil {
		browserError(w, err)
		return
	}
	w.WriteHeader(200)
}

func auditTransport(operation, reason string) {
	slog.Info("provider request rejected", "target", "audit", "event", "identity.provider_rejected", "operation", operation, "reason", reason)
}

func (b Browser[S]) sendMail(w http.ResponseWriter, r *http.Request) {
	if b.Mail == nil {
		reject(w, 503, "ServiceUnavailable", "Magic-link sign-in is not configured.")
		return
	}
	if !b.SameOrigin(r) {
		auditTransport("mail.send", "origin")
		browserError(w, identity.ErrDenied)
		return
	}
	var input struct {
		Email string `json:"email"`
	}
	if err := readJSON(w, r, &input); err != nil {
		browserError(w, err)
		return
	}
	rawBrowser := NewToken()
	browser, _ := TokenKey(rawBrowser)
	b.setBrowser(w, mailCookie, rawBrowser, b.MailTTL)
	defer writeJSON(w, 200, map[string]string{"message": "If an account exists for that email, a sign-in link will be sent."})
	allowed, err := b.Store.AllowMailSend(r.Context(), r.RemoteAddr)
	if err != nil || !allowed {
		auditTransport("mail.send", "send_limited_or_unavailable")
		return
	}
	user, mailbox, err := b.Store.MailAccount(r.Context(), strings.TrimSpace(input.Email))
	if err != nil {
		auditTransport("mail.send", "mailbox_not_eligible_or_unavailable")
		return
	}
	raw := NewToken()
	key, _ := TokenKey(raw)
	if err = b.Store.SaveFlow(r.Context(), key, browser, Flow{Kind: MailFlow, User: user, Mailbox: mailbox}, b.MailTTL); err != nil {
		auditTransport("mail.send", "send_limited_or_unavailable")
		return
	}
	if err = b.Mail.EnqueueSignIn(r.Context(), mailbox, b.PublicURL+"/magic/v1/"+raw); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		_ = b.Store.AbandonMail(cleanup, key)
		auditTransport("mail.send", "mail_delivery_unavailable")
	}
}

var mailConfirm = template.Must(template.New("confirm").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><title>Confirm sign-in</title><h1>Confirm sign-in</h1><p>This link was requested in another browser. Continue only if you requested it.</p><form method="post"><button type="submit">Continue signing in</button></form></html>`))

func (b Browser[S]) redeemMail(w http.ResponseWriter, r *http.Request) {
	if b.Mail == nil {
		http.Error(w, "Magic-link sign-in is unavailable.", 503)
		return
	}
	key, ok := TokenKey(r.PathValue("token"))
	if !ok {
		http.Error(w, "This link is unavailable.", 404)
		return
	}
	browser := browserKey(r, mailCookie)
	confirmed := r.Method == http.MethodPost
	if confirmed && !b.SameOrigin(r) {
		auditTransport("mail.redeem", "origin")
		http.Error(w, "Sign-in refused.", 403)
		return
	}
	session, err := b.Store.Redeem(r.Context(), MailFlow, key, browser, confirmed, b.OptionalCurrent(r))
	if errors.Is(err, ErrConfirm) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Referrer-Policy", "origin")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		_ = mailConfirm.Execute(w, nil)
		return
	}
	if err != nil {
		http.Error(w, "This link is unavailable.", 404)
		return
	}
	b.setBrowser(w, mailCookie, "", 0)
	b.Publish(w, r, session, true)
}
