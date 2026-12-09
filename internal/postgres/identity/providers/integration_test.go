package providers_test

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
)

func target(t *testing.T, header mapHeader, key string) string {
	t.Helper()
	u, err := url.Parse(header.Get("Location"))
	must(t, err)
	if key != "" && u.Query().Get(key) == "" {
		t.Fatalf("redirect to %s omitted %s", u.Path, key)
	}
	if key != "" {
		return u.Query().Get(key)
	}
	return u.String()
}

type mapHeader interface{ Get(string) string }

func TestProviderBrowserPostgres(t *testing.T) {
	pool, paths := providerPool(t)
	ctx := t.Context()
	app := core.Store{Pool: pool, BrowserIdentity: true}
	lifecycle := core.LifecycleStore{Store: app, AllowedEmailDomains: []string{"example.invalid"}}
	idp := startIDP(t)
	mail := mailboxFixture{make(chan string, 8)}
	objects, err := objectstore.New(paths.Objects)
	must(t, err)
	t.Cleanup(func() { must(t, objects.Close()) })
	enabled := core.ProviderStore{Store: app, OIDCIssuer: idp.URL, MailEnabled: true, Lifecycle: &lifecycle}
	server := fixtureServer(t, enabled, idp, mail, objects)
	off := fixtureServer(t, core.ProviderStore{Store: app, Lifecycle: &lifecycle}, idp, mail, objects)
	owner := newClient(t, server.URL)
	anon := newClient(t, server.URL)
	disabled := newClient(t, off.URL)
	pass, next, temporary := providers.NewToken(), providers.NewToken(), providers.NewToken()
	owner.request("POST", "/api/setup", map[string]string{"username": "fixture-owner", "email": "owner@example.invalid", "password": pass}, 201)
	owner.request("POST", "/api/auth/login", map[string]string{"username": "fixture-owner", "password": pass}, 200)
	owner.request("PUT", "/api/admin/settings/registration", map[string]bool{"registration_enabled": true}, 200)
	makeUser := func(username, email string, external bool) identity.LifecycleFullUser {
		var out identity.LifecycleFullUser
		_, raw := owner.request("POST", "/api/admin/users", map[string]any{"username": username, "email": email, "password": pass, "is_external": external}, 201)
		must(t, json.Unmarshal(raw, &out))
		return out
	}
	member := makeUser("fixture-member", "member@example.invalid", false)
	other := makeUser("fixture-other", "other@example.invalid", false)
	admin, _, err := enabled.Resolve(ctx, cookieFromClient(owner, "oxicloud_session"), false)
	must(t, err)
	ext, err := enabled.ProvisionMailInvite(ctx, admin, "external@example.invalid")
	must(t, err)
	if ext.User.Username != nil || ext.HasPassword || ext.EmailVerifiedAt != nil {
		t.Fatal("invite invented a name or credential")
	}
	var ownerID string
	must(t, pool.QueryRow(ctx, `SELECT id FROM oxi_go.users WHERE role='owner'`).Scan(&ownerID))
	granted, denied := seedFile(t, pool, objects, ownerID, ext.User.ID)
	_, err = pool.Exec(ctx, `INSERT INTO oxi_go.identity_oidc_links(issuer,subject,user_id) VALUES($1,'member-subject',$2)`, idp.URL, member.User.ID)
	must(t, err)
	must(t, enabled.SetMailEligibility(ctx, admin, contract.UserID(member.User.ID), true))

	_, enabledConfig := anon.request("GET", "/api/config", nil, 200)
	_, offConfig := disabled.request("GET", "/api/config", nil, 200)
	if !bytes.Contains(enabledConfig, []byte("Local Fixture IdP")) || !bytes.Contains(offConfig, []byte(`"oidc":{"enabled":false,"providers":[]}`)) {
		t.Fatal("provider config did not follow deployment gates")
	}
	disabled.request("GET", "/api/auth/oidc/authorize", nil, 404)
	disabled.request("POST", "/api/auth/magic-link/send", map[string]string{"email": ext.User.Email}, 503)
	disabled.request("GET", "/magic/v1/"+providers.NewToken(), nil, 503)
	_, settings := owner.request("GET", "/api/admin/settings/oidc", nil, 200)
	if bytes.Contains(settings, []byte(idp.secret)) || !bytes.Contains(settings, []byte(`"client_secret_set":true`)) {
		t.Fatal("admin response leaked or omitted masked secret state")
	}
	_, validation := owner.request("POST", "/api/admin/settings/oidc/test", map[string]string{"issuer_url": idp.URL}, 200)
	if !bytes.Contains(validation, []byte(`"success":true`)) {
		t.Fatal("settings did not validate live local discovery")
	}
	owner.request("POST", "/api/admin/settings/oidc/test", map[string]string{"issuer_url": "https://denied.example.invalid"}, 200)
	owner.request("PUT", "/api/admin/settings/oidc", map[string]any{"enabled": true, "auto_provision": true}, 400)
	t.Log("configuration, disabled handlers and admin discovery verified")

	choice := identityChoice{"member-subject", member.User.Email, "sid-member", ""}
	start := func(b browserClient) string {
		header, _ := b.request("GET", "/api/auth/oidc/authorize", nil, 307)
		return target(t, header, "")
	}
	callback := func(b browserClient, location string, selection identityChoice) (string, string) {
		idp.choices <- selection
		fromIDP, _ := b.request("GET", location, nil, 302)
		cb := target(t, fromIDP, "")
		fromCallback, _ := b.request("GET", cb, nil, 303)
		return cb, target(t, fromCallback, "")
	}
	landingCode := func(location string) string {
		u, err := url.Parse(location)
		must(t, err)
		code := u.Query().Get("oidc_code")
		if code == "" {
			t.Fatal("successful callback omitted its exchange code")
		}
		return code
	}
	for _, mode := range []string{"wrong-issuer", "wrong-audience", "wrong-nonce", "expired-id"} {
		b := newClient(t, server.URL)
		bad := choice
		bad.mode = mode
		_, landing := callback(b, start(b), bad)
		if !strings.HasSuffix(landing, "/login?error=oidc_failed") {
			t.Fatalf("accepted %s", mode)
		}
	}
	b := newClient(t, server.URL)
	unbound := choice
	unbound.subject = "unlinked-subject"
	_, landing := callback(b, start(b), unbound)
	if !strings.HasSuffix(landing, "/login?error=oidc_failed") {
		t.Fatal("unbound subject inherited the matching local mailbox")
	}
	expiring := newClient(t, server.URL)
	authorization := start(expiring)
	authURL, err := url.Parse(authorization)
	must(t, err)
	state, _ := providers.TokenKey(authURL.Query().Get("state"))
	_, err = pool.Exec(ctx, `UPDATE oxi_go.identity_browser_flows SET expires_at=clock_timestamp()-interval '1 second' WHERE digest=$1`, state[:])
	must(t, err)
	_, landing = callback(expiring, authorization, choice)
	if !strings.HasSuffix(landing, "/login?error=oidc_failed") {
		t.Fatal("expired state was accepted")
	}

	memberBrowser := newClient(t, server.URL)
	cb, landing := callback(memberBrowser, start(memberBrowser), choice)
	exchange := map[string]string{"code": landingCode(landing)}
	reused, _ := memberBrowser.request("GET", cb, nil, 303)
	if target(t, reused, "error") != "oidc_failed" {
		t.Fatal("reused state passed")
	}
	anon.request("POST", "/api/auth/oidc/exchange", exchange, 401)
	_, session := memberBrowser.request("POST", "/api/auth/oidc/exchange", exchange, 200)
	if !bytes.Contains(session, []byte(member.User.ID)) || !bytes.Contains(session, []byte(`"federation_kind":"oidc"`)) {
		t.Fatal("OIDC session did not preserve binding and local account ID")
	}
	memberBrowser.request("POST", "/api/auth/oidc/exchange", exchange, 401)
	memberBrowser.request("GET", "/api/admin/settings/oidc", nil, 403)
	memberBrowser.request("POST", "/api/auth/refresh", nil, 200)
	scopedOff := newClient(t, off.URL)
	scopedOff.client.Jar = memberBrowser.client.Jar
	scopedOff.request("GET", "/api/auth/me", nil, 401)
	localMember := newClient(t, server.URL)
	localMember.request("POST", "/api/auth/login", map[string]string{"username": "fixture-member", "password": pass}, 200)
	anon.request("POST", "/api/auth/oidc/backchannel-logout", url.Values{"logout_token": {"invalid"}}, 400)
	logout := url.Values{"logout_token": {idp.logout(t, choice.subject, choice.sid)}}
	anon.request("POST", "/api/auth/oidc/backchannel-logout", logout, 200)
	anon.request("POST", "/api/auth/oidc/backchannel-logout", logout, 200)
	memberBrowser.request("POST", "/api/auth/refresh", nil, 401)
	memberBrowser.request("GET", "/api/auth/me", nil, 401)
	localMember.request("GET", "/api/auth/me", nil, 200)

	otherBrowser := newClient(t, server.URL)
	otherBrowser.request("POST", "/api/auth/login", map[string]string{"username": "fixture-other", "password": pass}, 200)
	link := func(b browserClient, selection identityChoice) string {
		_, response := b.request("POST", "/api/auth/oidc/link/start", nil, 200)
		var wire map[string]string
		must(t, json.Unmarshal(response, &wire))
		_, landing := callback(b, wire["authorize_url"], selection)
		return landing
	}
	wrong := choice
	wrong.email = other.User.Email
	if !strings.Contains(link(otherBrowser, wrong), "link_error=already_linked_elsewhere") {
		t.Fatal("cross-account link was not refused")
	}
	otherChoice := identityChoice{"other-subject", other.User.Email, "sid-other", ""}
	if !strings.HasSuffix(link(otherBrowser, otherChoice), "/profile?linked=1") {
		t.Fatal("explicit link failed")
	}
	_, self := otherBrowser.request("GET", "/api/auth/me", nil, 200)
	if !bytes.Contains(self, []byte(`"federation_kind":"oidc"`)) {
		t.Fatal("linked profile omitted federation marker")
	}
	otherOIDC := newClient(t, server.URL)
	_, landing = callback(otherOIDC, start(otherOIDC), otherChoice)
	otherOIDC.request("POST", "/api/auth/oidc/exchange", map[string]string{"code": landingCode(landing)}, 200)
	otherBrowser.request("POST", "/api/auth/oidc/unlink", nil, 200)
	otherOIDC.request("GET", "/api/auth/me", nil, 401)
	otherBrowser.request("GET", "/api/auth/me", nil, 200)
	t.Log("local IdP, PKCE, signed claims, wrong issuer/audience/nonce, expiry, browser binding, replay, linking and logout verified")

	owner.request("PUT", "/api/admin/users/"+member.User.ID+"/password", map[string]string{"new_password": temporary}, 200)
	pending := newClient(t, server.URL)
	_, landing = callback(pending, start(pending), choice)
	pending.request("POST", "/api/auth/oidc/exchange", map[string]string{"code": landingCode(landing)}, 403)
	pending.request("POST", "/api/auth/login", map[string]string{"username": "fixture-member", "password": temporary}, 200)
	pending.request("POST", "/api/auth/oidc/link/start", nil, 403)
	pending.request("PUT", "/api/auth/change-password", map[string]string{"current_password": temporary, "new_password": next}, 200)
	pending.request("POST", "/api/auth/oidc/exchange", map[string]string{"code": landingCode(landing)}, 401)
	t.Log("provider exchange respected pending reset, refused replay and local recovery remained reachable")

	receive := func() string {
		select {
		case link := <-mail.messages:
			return link
		case <-time.After(time.Second):
			t.Fatal("mailbox received no sign-in link")
		}
		return ""
	}
	requestMail := func(b browserClient, who string) []byte {
		header, body := b.request("POST", "/api/auth/magic-link/send", map[string]string{"email": who}, 200)
		if len(header.Values("Set-Cookie")) != 1 || !strings.Contains(header.Get("Set-Cookie"), "HttpOnly") {
			t.Fatal("missing uniform challenge cookie")
		}
		return body
	}
	mailbox := newClient(t, server.URL)
	known := requestMail(mailbox, ext.User.Email)
	first := receive()
	unknown := requestMail(anon, "nobody@example.invalid")
	noConsent := requestMail(anon, other.User.Email)
	if !bytes.Equal(known, unknown) || !bytes.Equal(known, noConsent) || len(mail.messages) != 0 {
		t.Fatal("public mail send revealed account or eligibility")
	}
	external := newClient(t, server.URL)
	external.request("GET", first, nil, 200)
	external.request("GET", first+"?confirm=1", nil, 200)
	redemption, _ := external.request("POST", first, nil, 302)
	if !strings.HasSuffix(redemption.Get("Location"), "/shared-with-me") {
		t.Fatal("external redemption did not land on shared resources")
	}
	mailbox.request("GET", first, nil, 404)
	_, self = external.request("GET", "/api/auth/me", nil, 200)
	if !bytes.Contains(self, []byte(ext.User.ID)) || !bytes.Contains(self, []byte(`"username":null`)) ||
		!bytes.Contains(self, []byte(providers.ExternalReadScope)) || bytes.Contains(self, []byte("admin:rw")) || bytes.Contains(self, []byte("files:rw")) {
		t.Fatal("external self projection changed identity, name or scopes")
	}
	external.request("POST", "/api/auth/refresh", nil, 200)
	external.request("GET", "/api/admin/settings/oidc", nil, 403)
	external.request("GET", "/api/files/"+granted, nil, 403)
	external.request("GET", "/fixture/grant/"+denied, nil, 404)
	_, data := external.request("GET", "/fixture/grant/"+granted, nil, 200)
	if string(data) != "provider-granted-original" {
		t.Fatal("granted original was not served")
	}
	owner.request("PUT", "/api/admin/settings/registration", map[string]bool{"registration_enabled": false}, 200)
	external.request("POST", "/api/auth/upgrade-to-internal", map[string]string{"password": next}, 403)
	owner.request("PUT", "/api/admin/settings/registration", map[string]bool{"registration_enabled": true}, 200)
	external.request("POST", "/api/auth/upgrade-to-internal", map[string]string{"password": next}, 200)
	external.request("POST", "/api/auth/refresh", nil, 401)
	external.request("POST", "/api/auth/login", map[string]string{"username": ext.User.Email, "password": next}, 200)
	_, self = external.request("GET", "/api/auth/me", nil, 200)
	if !bytes.Contains(self, []byte(ext.User.ID)) || !bytes.Contains(self, []byte(`"username":null`)) {
		t.Fatal("upgrade replaced account or invented a name")
	}
	external.request("PATCH", "/api/auth/me/profile", map[string]string{"username": "claimed-external"}, 200)
	_, self = external.request("GET", "/api/auth/me", nil, 200)
	if !bytes.Contains(self, []byte(ext.User.ID)) || !bytes.Contains(self, []byte(`"username":"claimed-external"`)) {
		t.Fatal("claim failed to preserve account")
	}

	requestMail(mailbox, member.User.Email)
	expired := receive()
	parsed, err := url.Parse(expired)
	must(t, err)
	raw := strings.TrimPrefix(parsed.Path, "/magic/v1/")
	hash, _ := providers.TokenKey(raw)
	_, err = pool.Exec(ctx, `UPDATE oxi_go.identity_browser_flows SET expires_at=clock_timestamp()-interval '1 second' WHERE digest=$1`, hash[:])
	must(t, err)
	mailbox.request("GET", expired, nil, 404)
	requestMail(mailbox, "fixture-member")
	sameBrowser := receive()
	mailbox.request("GET", sameBrowser, nil, 302)
	mailbox.request("GET", sameBrowser, nil, 404)
	requestMail(anon, member.User.Email)
	revokedLink := receive()
	must(t, enabled.SetMailEligibility(ctx, admin, contract.UserID(member.User.ID), false))
	mailbox.request("GET", "/api/auth/me", nil, 401)
	anon.request("GET", revokedLink, nil, 404)
	must(t, enabled.SetMailEligibility(ctx, admin, contract.UserID(member.User.ID), true))
	anon.request("GET", revokedLink, nil, 404)
	t.Log("mail privacy, confirmation, expiry and replay, eligibility revocation, grant-only reads, refresh and account-preserving upgrade verified")

	if browserRequested() {
		requestMail(mailbox, member.User.Email)
		runBrowser(t, server, off, idp, mail, choice, pass)
	}
}
