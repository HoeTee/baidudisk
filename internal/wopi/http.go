package wopi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/collab"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

const maxOfficeBytes = 16 << 20

var (
	errCredential  = errors.New("WOPI credential unavailable")
	errUnsupported = errors.New("editor action unavailable for this format")
	errLock        = errors.New("WOPI lock or file version changed")
)

func (s *Service) Register(api, root *http.ServeMux) {
	api.HandleFunc("GET /api/wopi/editor-url", s.editorURL)
	root.HandleFunc("GET /wopi/supported-extensions", s.extensions)
	root.HandleFunc("GET /wopi/edit/{file_id}", s.host)
	root.HandleFunc("GET /wopi/files/{file_id}", s.info)
	root.HandleFunc("POST /wopi/files/{file_id}", s.lock)
	root.HandleFunc("GET /wopi/files/{file_id}/contents", s.contents)
	root.HandleFunc("POST /wopi/files/{file_id}/contents", s.put)
}

func jsonBody(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(data)
}

func rejected(w http.ResponseWriter, file string, c claims, err error) {
	status, reason := http.StatusServiceUnavailable, "editor_unavailable"
	switch {
	case errors.Is(err, errCredential):
		status, reason = http.StatusUnauthorized, "credential_unavailable"
	case errors.Is(err, collab.ErrMissing), errors.Is(err, collab.ErrDenied):
		status, reason = http.StatusNotFound, "file_unavailable"
	case errors.Is(err, errUnsupported):
		status, reason = http.StatusUnprocessableEntity, "unsupported_format"
	case errors.Is(err, errLock), errors.Is(err, collab.ErrConflict), errors.Is(err, upload.ErrStaleVersion):
		status, reason = http.StatusConflict, "version_or_lock_changed"
		if w.Header().Get("X-WOPI-Lock") == "" {
			w.Header().Set("X-WOPI-Lock", "")
		}
	case errors.Is(err, upload.ErrQuota):
		status, reason = http.StatusInsufficientStorage, "quota_exceeded"
	case errors.Is(err, collab.ErrInvalid):
		status, reason = http.StatusBadRequest, "invalid_request"
	}
	slog.Info("WOPI operation refused", "target", "audit", "event", "wopi.operation_rejected",
		"reason", reason, "caller_id", c.Session.UserID, "file_id", file)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": reason, "message": http.StatusText(status)})
}

func (s *Service) extensions(w http.ResponseWriter, _ *http.Request) {
	jsonBody(w, s.discovery.extensions)
}

func (s *Service) action(f collab.File, write bool) (string, error) {
	if f.SizeBytes < 0 || f.SizeBytes > maxOfficeBytes {
		return "", errUnsupported
	}
	target, ok := s.discovery.action(f.Name, write, s.callback+"/wopi/files/"+string(f.FileID))
	if !ok {
		return "", errUnsupported
	}
	return target, nil
}

func (s *Service) editorURL(w http.ResponseWriter, r *http.Request) {
	id, action := r.URL.Query().Get("file_id"), r.URL.Query().Get("action")
	if action == "" {
		action = "edit"
	}
	c := claims{File: id, Write: action == "edit"}
	if !operations.ValidID(id) || (action != "edit" && action != "view") {
		rejected(w, id, c, collab.ErrInvalid)
		return
	}
	p, err := s.authenticate(r, false)
	if err != nil {
		rejected(w, id, c, errCredential)
		return
	}
	c.Session, c.Launch, c.Expires = p, download.NewID(), time.Now().Add(lifetime).UnixMilli()
	var target string
	err = s.editor.File(r.Context(), p, id, c.Write, false, func(_ pgx.Tx, f collab.File) error {
		c.Base = f.ID
		var err error
		target, err = s.action(f, c.Write)
		return err
	})
	if err != nil {
		rejected(w, id, c, err)
		return
	}
	jsonBody(w, struct {
		URL    string `json:"editor_url"`
		Token  string `json:"access_token"`
		Expiry int64  `json:"access_token_ttl"`
	}{target, s.sign(c), c.Expires})
}

var hostPage = template.Must(template.New("wopi").Parse(`<!doctype html>
<html lang="en">
<meta charset="utf-8">
<title>{{.Name}} · OxiCloud Editor</title>
<style nonce="{{.Nonce}}">
body { margin: 0; overflow: hidden; }
iframe { width: 100%; height: 100vh; border: 0; }
</style>
<form id="wopi" method="post" action="{{.Target}}" target="wopi_frame">
	<input type="hidden" name="access_token" value="{{.Token}}">
	<input type="hidden" name="access_token_ttl" value="{{.Expiry}}">
</form>
<iframe title="Office editor" name="wopi_frame" allowfullscreen
	sandbox="allow-scripts allow-same-origin allow-forms allow-popups"></iframe>
<script nonce="{{.Nonce}}">document.getElementById('wopi').submit();</script>
</html>`))

func (s *Service) host(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file_id")
	c, ok := s.verify(r.URL.Query().Get("access_token"), file, false)
	if !ok {
		rejected(w, file, c, errCredential)
		return
	}
	var target, name string
	err := s.withFile(r.Context(), c, c.Write, false, func(_ pgx.Tx, f collab.File) error {
		if f.ID != c.Base {
			return collab.ErrConflict
		}
		var err error
		name = f.Name
		target, err = s.action(f, c.Write)
		return err
	})
	if err != nil {
		rejected(w, file, c, err)
		return
	}
	var random [18]byte
	_, _ = rand.Read(random[:])
	nonce := base64.RawURLEncoding.EncodeToString(random[:])
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'self'; "+
		"form-action "+s.discovery.origin+"; frame-src "+s.discovery.origin+"; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'")
	c.Callback = true
	_ = hostPage.Execute(w, struct {
		Target, Token, Nonce, Name string
		Expiry                     int64
	}{target, s.sign(c), nonce, name, c.Expires})
}

func (s *Service) callbackClaims(w http.ResponseWriter, r *http.Request, write bool) (claims, bool) {
	id := r.PathValue("file_id")
	c, ok := s.verify(r.URL.Query().Get("access_token"), id, true)
	if !ok || (write && !c.Write) {
		rejected(w, id, c, errCredential)
		return c, false
	}
	return c, true
}

func (s *Service) withFile(ctx context.Context, c claims, write, publish bool, run func(pgx.Tx, collab.File) error) error {
	return s.editor.File(ctx, c.Session, c.File, write, publish, func(tx pgx.Tx, f collab.File) error {
		if time.Now().UnixMilli() >= c.Expires || (write && !c.Write) {
			return errCredential
		}
		if _, err := s.action(f, c.Write); err != nil {
			return err
		}
		return run(tx, f)
	})
}

func (s *Service) info(w http.ResponseWriter, r *http.Request) {
	c, ok := s.callbackClaims(w, r, false)
	if !ok {
		return
	}
	var data map[string]any
	err := s.withFile(r.Context(), c, c.Write, false, func(_ pgx.Tx, f collab.File) error {
		data = map[string]any{
			"BaseFileName": f.Name, "Size": f.SizeBytes, "OwnerId": f.Owner, "Version": f.ID,
			"UserId": c.Session.UserID, "UserFriendlyName": "OxiCloud user", "UserCanWrite": c.Write, "ReadOnly": !c.Write,
			"SupportsUpdate": c.Write, "SupportsLocks": c.Write,
		}
		return nil
	})
	if err != nil {
		rejected(w, c.File, c, err)
		return
	}
	jsonBody(w, data)
}

func (s *Service) contents(w http.ResponseWriter, r *http.Request) {
	c, ok := s.callbackClaims(w, r, false)
	if !ok {
		return
	}
	var body []byte
	var file collab.File
	err := s.withFile(r.Context(), c, c.Write, false, func(_ pgx.Tx, f collab.File) error {
		var err error
		file = f
		body, err = s.editor.Read(r.Context(), f, maxOfficeBytes)
		return err
	})
	if err != nil {
		rejected(w, c.File, c, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-WOPI-ItemVersion", string(file.ID))
	_, _ = w.Write(body)
}

func lockHeader(raw string) bool {
	if raw == "" || len(raw) > 1024 {
		return false
	}
	for _, r := range raw {
		if r < ' ' || r > '~' {
			return false
		}
	}
	return true
}

func (s *Service) lock(w http.ResponseWriter, r *http.Request) {
	c, ok := s.callbackClaims(w, r, true)
	if !ok {
		return
	}
	operation, value := r.Header.Get("X-WOPI-Override"), r.Header.Get("X-WOPI-Lock")
	switch operation {
	case "LOCK", "REFRESH_LOCK", "UNLOCK":
		if !lockHeader(value) {
			rejected(w, c.File, c, collab.ErrInvalid)
			return
		}
	case "GET_LOCK":
	default:
		rejected(w, c.File, c, collab.ErrInvalid)
		return
	}
	var existing string
	err := s.withFile(r.Context(), c, true, false, func(tx pgx.Tx, f collab.File) error {
		lock, err := s.locks.Get(r.Context(), tx, c.File)
		if err != nil {
			return err
		}
		existing = lock.Value
		if operation == "GET_LOCK" {
			return nil
		}
		if (lock.Value == "" || lock.Version != f.ID) && operation == "LOCK" && f.ID == c.Base {
			return s.locks.Set(r.Context(), tx, c.File, Lock{Value: value, Launch: c.Launch, Version: f.ID, Session: c.Session.SessionID})
		}
		if lock.Value != value || lock.Launch != c.Launch {
			return errLock
		}
		if operation == "UNLOCK" {
			return s.locks.Delete(r.Context(), tx, c.File)
		}
		if lock.Version != f.ID {
			return errLock
		}
		return s.locks.Set(r.Context(), tx, c.File, lock)
	})
	if errors.Is(err, errLock) || (err == nil && operation == "GET_LOCK") {
		w.Header().Set("X-WOPI-Lock", existing)
	}
	if err != nil {
		rejected(w, c.File, c, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Service) put(w http.ResponseWriter, r *http.Request) {
	c, ok := s.callbackClaims(w, r, true)
	if !ok {
		return
	}
	key := r.Header.Get("X-WOPI-Lock")
	if r.Header.Get("X-WOPI-Override") != "PUT" || !lockHeader(key) {
		rejected(w, c.File, c, collab.ErrInvalid)
		return
	}
	withLock := func(publish bool, run func(pgx.Tx, collab.File, Lock) error) (string, error) {
		var existing string
		err := s.withFile(r.Context(), c, true, publish, func(tx pgx.Tx, f collab.File) error {
			lock, err := s.locks.Get(r.Context(), tx, c.File)
			if err != nil {
				return err
			}
			existing = lock.Value
			if lock.Value != key || lock.Launch != c.Launch || lock.Version != f.ID {
				return errLock
			}
			return run(tx, f, lock)
		})
		return existing, err
	}
	fail := func(existing string, err error) {
		if errors.Is(err, errLock) {
			w.Header().Set("X-WOPI-Lock", existing)
		}
		rejected(w, c.File, c, err)
	}
	var base collab.File
	existing, err := withLock(false, func(_ pgx.Tx, f collab.File, _ Lock) error {
		base = f
		return nil
	})
	if err != nil {
		fail(existing, err)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxOfficeBytes))
	if err != nil {
		fail(existing, collab.ErrInvalid)
		return
	}
	digest := sha256.Sum256(body)
	var stage collab.Stage
	if digest != base.Digest {
		stage, err = s.editor.Stage(r.Context(), body)
		if err != nil {
			fail(existing, err)
			return
		}
		defer collab.ReleaseStage(s.editor, stage)
	}
	var version string
	existing, err = withLock(true, func(tx pgx.Tx, f collab.File, lock Lock) error {
		if f.Digest == digest {
			version = string(f.ID)
			return nil
		}
		if f.ID != base.ID {
			return errLock
		}
		head, err := s.editor.Publish(r.Context(), tx, c.Session, f, stage, "wopi")
		if err != nil {
			return err
		}
		lock.Version, version = head, string(head)
		return s.locks.Set(r.Context(), tx, c.File, lock)
	})
	if err != nil {
		fail(existing, err)
		return
	}
	w.Header().Set("X-WOPI-ItemVersion", version)
	w.WriteHeader(http.StatusOK)
}
