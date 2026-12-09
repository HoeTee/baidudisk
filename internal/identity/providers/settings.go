package providers

import (
	"context"
	"errors"
	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"net/http"
	"net/url"
)

var ErrSettingsConflict = errors.New("provider setting is managed by the deployment")

type OIDCSettings struct {
	Enabled              bool     `json:"enabled"`
	Issuer               string   `json:"issuer_url"`
	ClientID             string   `json:"client_id"`
	SecretSet            bool     `json:"client_secret_set"`
	Scopes               string   `json:"scopes"`
	AutoProvision        bool     `json:"auto_provision"`
	AdminGroups          string   `json:"admin_groups"`
	DisablePasswordLogin bool     `json:"disable_password_login"`
	ProviderName         string   `json:"provider_name"`
	CallbackURL          string   `json:"callback_url"`
	CallbackURLs         []string `json:"callback_urls"`
	EnvOverrides         []string `json:"env_overrides"`
}

type OIDCSettingsInput struct {
	Enabled              bool    `json:"enabled"`
	Issuer               string  `json:"issuer_url"`
	ClientID             string  `json:"client_id"`
	ClientSecret         *string `json:"client_secret"`
	Scopes               *string `json:"scopes"`
	AutoProvision        *bool   `json:"auto_provision"`
	AdminGroups          *string `json:"admin_groups"`
	DisablePasswordLogin *bool   `json:"disable_password_login"`
	ProviderName         *string `json:"provider_name"`
}

// Settings is supplied by the deployment composer. Save must enforce override
// policy and publish effective settings only after durable configuration succeeds.
type Settings struct {
	Read     func(context.Context) (OIDCSettings, error)
	Save     func(context.Context, contract.Principal, OIDCSettingsInput) error
	Validate func(context.Context, string) (Discovery, error)
}

func (b Browser[S]) settingsAllowed(w http.ResponseWriter, r *http.Request, mutation bool) (contract.Principal, bool) {
	actor, err := b.Authenticate(r, mutation)
	if err == nil {
		err = b.Store.AdminSettingsAccess(r.Context(), actor, mutation)
	}
	if err != nil {
		browserError(w, err)
		return contract.Principal{}, false
	}
	return actor, true
}

func (b Browser[S]) settingsRead(w http.ResponseWriter, r *http.Request) {
	if _, allowed := b.settingsAllowed(w, r, false); !allowed {
		return
	}
	out, err := b.Settings.Read(r.Context())
	if err != nil {
		browserError(w, err)
		return
	}
	// Keep unsupported role and provisioning settings visibly off.
	out.AutoProvision = false
	out.AdminGroups = ""
	out.DisablePasswordLogin = false
	out.Enabled = b.OIDC != nil
	if out.CallbackURL == "" {
		out.CallbackURL = b.PublicURL + "/api/auth/oidc/callback"
	}
	if out.CallbackURLs == nil {
		out.CallbackURLs = []string{out.CallbackURL}
	}
	if out.EnvOverrides == nil {
		out.EnvOverrides = []string{}
	}
	writeJSON(w, 200, out)
}

func (b Browser[S]) settingsSave(w http.ResponseWriter, r *http.Request) {
	actor, allowed := b.settingsAllowed(w, r, true)
	if !allowed {
		return
	}
	var input OIDCSettingsInput
	if err := readJSON(w, r, &input); err != nil {
		browserError(w, err)
		return
	}
	if input.AutoProvision != nil && *input.AutoProvision ||
		input.AdminGroups != nil && *input.AdminGroups != "" ||
		input.DisablePasswordLogin != nil && *input.DisablePasswordLogin {
		reject(w, 400, "InvalidInput", "This deployment requires explicit account bindings and keeps local password policy.")
		return
	}
	if b.Settings.Save == nil {
		reject(w, 403, "Forbidden", "Provider settings are managed by the deployment.")
		return
	}
	if err := b.Settings.Save(r.Context(), actor, input); err != nil {
		browserError(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"message": "OIDC settings saved."})
}

func (b Browser[S]) settingsTest(w http.ResponseWriter, r *http.Request) {
	if _, allowed := b.settingsAllowed(w, r, true); !allowed {
		return
	}
	var input struct {
		Issuer string `json:"issuer_url"`
	}
	if err := readJSON(w, r, &input); err != nil {
		browserError(w, err)
		return
	}
	if b.Settings.Validate == nil {
		reject(w, 403, "Forbidden", "Provider validation is managed by the deployment.")
		return
	}
	out := map[string]any{"success": false, "message": "OIDC discovery failed.", "issuer": nil,
		"authorization_endpoint": nil, "token_endpoint": nil, "userinfo_endpoint": nil, "provider_name_suggestion": nil}
	metadata, err := b.Settings.Validate(r.Context(), input.Issuer)
	if err == nil {
		out["success"] = true
		out["message"] = "OIDC discovery succeeded."
		out["issuer"] = metadata.Issuer
		out["authorization_endpoint"] = metadata.Authorization
		out["token_endpoint"] = metadata.Token
		if metadata.UserInfo != "" {
			out["userinfo_endpoint"] = metadata.UserInfo
		}
		if u, e := url.Parse(metadata.Issuer); e == nil {
			out["provider_name_suggestion"] = u.Hostname()
		}
	}
	writeJSON(w, 200, out)
}
