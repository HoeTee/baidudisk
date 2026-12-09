package opaque

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/dpop"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

type Browser struct {
	SameOrigin     func(*http.Request) bool
	Authenticate   identity.Authenticate
	RespondSession func(http.ResponseWriter, *http.Request, Session) error
	DPoPDisabled   bool
	// Limit wraps the public login probes (lookup, KE1, KE3) with the shared
	// login limiter. Registration endpoints stay authenticated and unlimited.
	Limit func(http.Handler) http.Handler
}

func (s *Service) Register(mux *http.ServeMux, browser Browser) {
	handle := func(pattern string, post, limited bool, run func(http.ResponseWriter, *http.Request) error) {
		var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if post && !browser.SameOrigin(r) {
				fail(w, r, identity.ErrDenied)
				return
			}
			if err := run(w, r); err != nil {
				fail(w, r, err)
			}
		})
		if limited && browser.Limit != nil {
			handler = browser.Limit(handler)
		}
		mux.Handle(pattern, handler)
	}
	const prefix = "/api/auth/opaque"
	handle("GET "+prefix+"/params", false, false, func(w http.ResponseWriter, _ *http.Request) error {
		writeJSON(w, 200, map[string]any{"enabled": s.Mode() != Off, "ciphersuiteVersion": Suite, "ksf": s.config.KSF})
		return nil
	})
	handle("POST "+prefix+"/login/lookup", true, true, func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Identifier string `json:"userIdentifier"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		has, ksf, err := s.Lookup(r.Context(), input.Identifier)
		if err != nil {
			return err
		}
		body := map[string]any{"hasOpaque": has}
		if ksf != nil {
			body["ksf"] = ksf
		}
		writeJSON(w, 200, body)
		return nil
	})
	handle("POST "+prefix+"/register/start", true, false, func(w http.ResponseWriter, r *http.Request) error {
		p, err := browser.Authenticate(r, true)
		if err != nil {
			return err
		}
		var input struct {
			Request string `json:"registrationRequest"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		response, err := s.RegisterStart(r.Context(), p, decodeMessage(input.Request))
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]string{"registrationResponse": base64.RawURLEncoding.EncodeToString(response)})
		return nil
	})
	handle("POST "+prefix+"/register/finish", true, false, func(w http.ResponseWriter, r *http.Request) error {
		p, err := browser.Authenticate(r, true)
		if err != nil {
			return err
		}
		var input struct {
			Record      string  `json:"registrationRecord"`
			Version     int     `json:"ciphersuiteVersion"`
			Memory      *uint32 `json:"ksfMemoryKib"`
			Iterations  *uint32 `json:"ksfIterations"`
			Parallelism *uint32 `json:"ksfParallelism"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		err = s.RegisterFinish(r.Context(), p, decodeMessage(input.Record), input.Version, input.Memory, input.Iterations, input.Parallelism)
		if err != nil {
			return err
		}
		w.WriteHeader(204)
		return nil
	})
	handle("POST "+prefix+"/login/ke1", true, true, func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Identifier string `json:"userIdentifier"`
			Request    string `json:"startLoginRequest"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		id, response, err := s.LoginStart(r.Context(), input.Identifier, decodeMessage(input.Request))
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]string{"exchangeId": id, "loginResponse": base64.RawURLEncoding.EncodeToString(response)})
		return nil
	})
	handle("POST "+prefix+"/login/ke3", true, true, func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Exchange string `json:"exchangeId"`
			Request  string `json:"finishLoginRequest"`
			DPoPJKT  string `json:"dpopJkt"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		request := decodeMessage(input.Request)
		var binding *dpop.Thumbprint
		if input.DPoPJKT != "" {
			parsed, err := dpop.ParseThumbprint(input.DPoPJKT)
			switch {
			case err != nil && browser.DPoPDisabled:
				// Preserve the pre-binding proof-off path: a malformed offered
				// thumbprint still consumes the exchange as a failed login.
				request = nil
			case err != nil:
				return ErrInvalid
			case !browser.DPoPDisabled:
				binding = &parsed
			}
		}
		session, err := s.LoginFinish(r.Context(), input.Exchange, request, binding)
		if err != nil {
			return err
		}
		return browser.RespondSession(w, r, session)
	})
}

func decodeMessage(encoded string) []byte {
	if strings.ContainsAny(encoded, "\r\n") {
		return nil
	}
	if value, err := base64.RawURLEncoding.Strict().DecodeString(encoded); err == nil {
		return value
	}
	value, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil
	}
	return value
}

func readJSON(w http.ResponseWriter, r *http.Request, input any) error {
	t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || t != "application/json" {
		return ErrInvalid
	}
	body := http.MaxBytesReader(w, r.Body, 4096)
	defer body.Close()
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(15 * time.Second))
	defer controller.SetReadDeadline(time.Time{})
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(input); err != nil {
		return ErrInvalid
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return ErrInvalid
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	status, key, message := 503, "unavailable", "Authentication temporarily unavailable"
	switch {
	case errors.Is(err, ErrDisabled):
		status, key, message = 503, "OpaqueDisabled", "OPAQUE is disabled"
	case errors.Is(err, ErrInvalid), errors.Is(err, identity.ErrInvalid):
		status, key, message = 400, "OpaqueMalformedRequest", "Invalid OPAQUE request"
	case errors.Is(err, ErrState):
		status, key, message = 409, "Conflict", "Registration exchange unavailable"
	case errors.Is(err, ErrCredentials), errors.Is(err, identity.ErrSession), errors.Is(err, upload.ErrUnauthenticated):
		status, key, message = 401, "InvalidCredentials", "Invalid credentials"
	case errors.Is(err, identity.ErrDenied), errors.Is(err, identity.ErrPasswordPending), errors.Is(err, upload.ErrForbidden), errors.Is(err, upload.ErrPasswordPending):
		status, key, message = 403, "AccessDenied", "Access denied"
	case errors.Is(err, ErrBusy):
		status, key, message = 429, "RateLimited", "Try again later"
	}
	slog.Info("OPAQUE request rejected", "target", "audit", "event", "opaque.request_rejected", "reason", key, "route", r.Pattern)
	writeJSON(w, status, map[string]string{"error_type": key, "message": message})
}
