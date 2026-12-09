package sharing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
)

const (
	RingCookie = "oxi_shares"
	maxLinks   = 10
)

type Browser struct {
	store  Store
	key    [32]byte
	secure bool
}

func NewBrowser(store Store, key [32]byte, secure bool) (*Browser, error) {
	if store == nil || key == ([32]byte{}) {
		return nil, errors.New("sharing needs a store and cookie signing key")
	}
	return &Browser{store: store, key: key, secure: secure}, nil
}

type seat struct {
	Link, Session string
	Expires       time.Time
}

type ring struct {
	Browser string
	Seats   []seat
}

func (b *Browser) sign(value string) []byte {
	mac := hmac.New(sha256.New, b.key[:])
	mac.Write([]byte("oxi-go/share-ring/v1\x00"))
	mac.Write([]byte(value))
	return mac.Sum(nil)
}

func (b *Browser) readRing(r *http.Request) ring {
	cookie, err := r.Cookie(RingCookie)
	if err != nil || len(cookie.Value) > 4096 {
		return ring{}
	}
	payload, encodedSig, ok := strings.Cut(cookie.Value, ".")
	sig, err := base64.RawURLEncoding.DecodeString(encodedSig)
	if !ok || err != nil || !hmac.Equal(sig, b.sign(payload)) {
		return ring{}
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	var result ring
	if err != nil || json.Unmarshal(raw, &result) != nil || !operations.ValidID(result.Browser) || len(result.Seats) > maxLinks {
		return ring{}
	}
	return result
}

func (b *Browser) setRing(w http.ResponseWriter, current ring, entry seat) {
	current.Seats = slices.DeleteFunc(current.Seats, func(old seat) bool {
		return old.Link == entry.Link || !old.Expires.After(time.Now())
	})
	if len(current.Seats) >= maxLinks {
		current.Seats = current.Seats[len(current.Seats)-maxLinks+1:]
	}
	current.Seats = append(current.Seats, entry)
	raw, _ := json.Marshal(current)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	value := payload + "." + base64.RawURLEncoding.EncodeToString(b.sign(payload))
	expires := entry.Expires
	for _, item := range current.Seats {
		if item.Expires.After(expires) {
			expires = item.Expires
		}
	}
	http.SetCookie(w, &http.Cookie{Name: RingCookie, Value: value, Path: "/", Expires: expires,
		HttpOnly: true, Secure: b.secure, SameSite: http.SameSiteLaxMode})
}

// Visitor is an authentication adapter for explicitly admitted browser routes.
// A share query parameter can only select an entry already in the signed ring.
// Falling back to a single entry preserves unambiguous older browser URLs.
func (b *Browser) Visitor(r *http.Request, mutation bool) (contract.Principal, error) {
	visit, err := b.visits(r, mutation)
	if err != nil || len(visit.SessionIDs) != 1 {
		if err == nil {
			err = download.ErrNotFound
		}
		return contract.Principal{}, err
	}
	return Principal(visit.SessionIDs[0]), nil
}

func Principal(session string) contract.Principal {
	return contract.Principal{UserID: contract.UserID(session), SessionID: contract.SessionID(session),
		Kind: VisitorKind, Scopes: []string{"files:ro"}}
}

func (b *Browser) visits(r *http.Request, mutation bool) (Visit, error) {
	if mutation && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return Visit{}, download.ErrForbidden
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["share"]) > 1 || q.Has("share") && !operations.ValidID(q.Get("share")) {
		return Visit{}, download.ErrNotFound
	}
	wanted := q.Get("share")
	ring := b.readRing(r)
	visit := Visit{BrowserID: ring.Browser}
	for _, item := range ring.Seats {
		if (wanted == "" || wanted == item.Link) && item.Expires.After(time.Now()) {
			visit.SessionIDs = append(visit.SessionIDs, item.Session)
		}
	}
	if len(visit.SessionIDs) == 0 {
		return Visit{}, download.ErrNotFound
	}
	return visit, nil
}

type requestIntentKey struct{}

// BindIntent passes the URL credential to the delivery transaction as an
// untrusted selector. Only a matching persisted binding can reuse a count.
func BindIntent(r *http.Request) (*http.Request, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["intent"]) > 1 || q.Has("intent") && !operations.ValidID(q.Get("intent")) {
		return nil, download.ErrNotFound
	}
	if !q.Has("intent") {
		return r, nil
	}
	return r.WithContext(context.WithValue(r.Context(), requestIntentKey{}, q.Get("intent"))), nil
}

func RequestIntent(ctx context.Context) string {
	value, _ := ctx.Value(requestIntentKey{}).(string)
	return value
}

// RegisterOwner installs the owner DTO contract. The composition supplies the
// normal browser authentication and CSRF check for mutation requests.
func (b *Browser) RegisterOwner(mux *http.ServeMux, auth download.Authenticate) {
	for _, route := range []struct {
		pattern string
		action  OwnerAction
		status  int
	}{
		{"GET /api/shares", List, 200}, {"POST /api/shares", Create, 201},
		{"GET /api/shares/{id}", Read, 200}, {"PUT /api/shares/{id}", Update, 200},
		{"DELETE /api/shares/{id}", Revoke, 204},
	} {
		mux.HandleFunc(route.pattern, func(w http.ResponseWriter, r *http.Request) {
			p, err := auth(r, route.action == Create || route.action == Update || route.action == Revoke)
			if err != nil {
				WriteError(w, r, p, err)
				return
			}
			q := OwnerRequest{Action: route.action, ID: r.PathValue("id")}
			switch route.action {
			case List:
				query := r.URL.Query()
				q.Target = Target{ID: query.Get("item_id"), Kind: query.Get("item_type")}
				q.Page, err = positiveQueryInt(query, "page", 1, 100_000)
				if err == nil {
					q.PerPage, err = positiveQueryInt(query, "per_page", 20, 500)
				}
			case Create:
				var body struct {
					Target
					Settings
					ItemName *string `json:"item_name"`
				}
				err = readJSON(w, r, &body)
				q.Target, q.Settings, q.Label = body.Target, body.Settings, body.ItemName
			case Update:
				err = readJSON(w, r, &q.Settings)
			}
			if err == nil {
				var result any
				result, err = b.store.Owner(r.Context(), p, q)
				if err == nil {
					writeJSON(w, route.status, result)
					return
				}
			}
			WriteError(w, r, p, err)
		})
	}
}

func positiveQueryInt(query url.Values, key string, fallback, max int) (int, error) {
	if !query.Has(key) {
		return fallback, nil
	}
	n, err := strconv.Atoi(query.Get(key))
	if err != nil || len(query[key]) != 1 || n < 1 || n > max {
		return 0, ErrInvalid
	}
	return n, nil
}

// RegisterPublic installs redemption and intent creation only. The ordinary
// resource handlers must separately opt in with their scoped live guards.
func (b *Browser) RegisterPublic(mux *http.ServeMux, mint MintIntent) {
	mux.HandleFunc("GET /api/s/{token}", b.open)
	mux.HandleFunc("POST /api/s/{token}/verify", b.open)
	if mint == nil {
		return
	}
	mux.HandleFunc("POST /api/s/{token}/downloads", func(w http.ResponseWriter, r *http.Request) {
		visit, err := b.visits(r, true)
		if err == nil {
			var input struct {
				IntentTarget
				Key string `json:"idempotency_key"`
			}
			err = readJSON(w, r, &input)
			if key := r.Header.Values("Idempotency-Key"); err == nil && len(key) > 0 {
				if len(key) != 1 || input.Key != "" && input.Key != key[0] {
					err = ErrInvalid
				} else {
					input.Key = key[0]
				}
			}
			if err == nil {
				var intent Intent
				intent, err = mint(r.Context(), visit, r.PathValue("token"), input.Key, input.IntentTarget)
				if err == nil {
					writeJSON(w, http.StatusOK, intent)
					return
				}
			}
		}
		WriteError(w, r, contract.Principal{}, err)
	})
}

// RegisterPublicUpload installs the collection-box session endpoint. The
// body names only the file: an unknown field such as folder_id or conflict
// is refused, and the link decides the destination.
func (b *Browser) RegisterPublicUpload(mux *http.ServeMux, mint MintUpload) {
	if mint == nil {
		return
	}
	mux.HandleFunc("POST /api/s/{token}/uploads", func(w http.ResponseWriter, r *http.Request) {
		visit, err := b.visits(r, true)
		if err == nil {
			var input struct {
				Name   string           `json:"name"`
				Size   *int64           `json:"size_bytes"`
				Digest *contract.SHA256 `json:"sha256"`
			}
			err = readJSON(w, r, &input)
			key := r.Header.Values("Idempotency-Key")
			if err == nil && (len(key) != 1 || !operations.ValidID(key[0]) || input.Size == nil || input.Digest == nil) {
				err = ErrInvalid
			}
			if err == nil {
				var status contract.UploadStatus
				var created bool
				status, created, err = mint(r.Context(), visit, r.PathValue("token"), key[0], contract.CreateUpload{
					Name: input.Name, SizeBytes: *input.Size, SHA256: *input.Digest,
				})
				if err == nil {
					code := http.StatusOK
					if created {
						code = http.StatusCreated
					}
					writeJSON(w, code, status)
					return
				}
			}
		}
		WriteError(w, r, contract.Principal{}, err)
	})
}

// RegisterPublicSave installs "save to my drive". The caller must hold both
// a signed-in session, checked for CSRF and origin before anything else is
// read, and a live visit of this link in the ring; neither alone is enough.
func (b *Browser) RegisterPublicSave(mux *http.ServeMux, auth download.Authenticate, save SaveShare) {
	if save == nil {
		return
	}
	mux.HandleFunc("POST /api/s/{token}/save", func(w http.ResponseWriter, r *http.Request) {
		p, err := auth(r, true)
		if err != nil {
			WriteError(w, r, p, err)
			return
		}
		var visit Visit
		visit, err = b.visits(r, true)
		if err == nil {
			var input SaveInput
			err = readJSON(w, r, &input)
			key := r.Header.Values("Idempotency-Key")
			if err == nil && (len(key) != 1 || !operations.ValidID(key[0]) || !input.Valid()) {
				err = ErrInvalid
			}
			if err == nil {
				var result SaveResult
				var created bool
				result, created, err = save(r.Context(), p, visit, r.PathValue("token"), key[0], input)
				if err == nil {
					code := http.StatusOK
					if created {
						code = http.StatusCreated
					}
					writeJSON(w, code, result)
					return
				}
			}
		}
		WriteError(w, r, p, err)
	})
}

func (b *Browser) open(w http.ResponseWriter, r *http.Request) {
	var password *string
	if r.Method == http.MethodPost {
		var input struct {
			Password *string `json:"password"`
		}
		if err := readJSON(w, r, &input); err != nil || input.Password == nil {
			WriteError(w, r, contract.Principal{}, ErrInvalid)
			return
		}
		password = input.Password
	}
	current := b.readRing(r)
	if current.Browser == "" {
		current.Browser = download.NewID()
	}
	visit := Visit{BrowserID: current.Browser}
	for _, entry := range current.Seats {
		visit.SessionIDs = append(visit.SessionIDs, entry.Session)
	}
	link, session, expires, err := b.store.Open(r.Context(), r.PathValue("token"), visit, password)
	if err != nil {
		WriteError(w, r, contract.Principal{}, err)
		return
	}
	b.setRing(w, current, seat{link.ID, session, expires})
	writeJSON(w, http.StatusOK, link)
}

func readJSON(w http.ResponseWriter, r *http.Request, dest any) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return ErrInvalid
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(dest) != nil || decoder.Decode(new(any)) != io.EOF {
		return ErrInvalid
	}
	return nil
}

func WriteError(w http.ResponseWriter, r *http.Request, p contract.Principal, err error) {
	status, key, message := http.StatusInternalServerError, "internal_error", "Sharing request failed"
	var api StatusError
	if errors.As(err, &api) {
		status, key, message = api.ApiResponse()
		if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "2")
		}
	} else {
		switch {
		case errors.Is(err, ErrInvalid), errors.Is(err, download.ErrInvalid):
			status, key, message = 400, "invalid_request", "Invalid sharing request"
		case errors.Is(err, ErrPassword):
			slog.Info("share access rejected", "target", "audit", "event", "share.access_rejected", "reason", "password_required")
			writeJSON(w, 401, map[string]any{"error": "Password required", "requiresPassword": true})
			return
		case errors.Is(err, download.ErrUnauthenticated):
			status, key, message = 401, "unauthenticated", "Sign in to manage shares"
		case errors.Is(err, download.ErrPasswordPending):
			status, key, message = 403, "PasswordChangeRequired", "Password change required"
		case errors.Is(err, ErrDenied), errors.Is(err, download.ErrForbidden):
			status, key, message = 403, "forbidden", "Sharing is forbidden"
		case errors.Is(err, ErrPolicy):
			status, key, message = 403, "operation_not_supported", "Drive policy forbids this public link"
		case errors.Is(err, ErrMissing), errors.Is(err, download.ErrNotFound):
			status, key, message = 404, "not_found", "Share was not found"
		case errors.Is(err, ErrConflict), errors.Is(err, download.ErrNotReady):
			status, key, message = 409, err.Error(), "Download intent cannot be used"
		case errors.Is(err, ErrExpired), errors.Is(err, download.ErrExpired):
			status, key, message = 410, "Expired", "Share has expired"
		case errors.Is(err, ErrBusy):
			status, key, message = 429, "busy", "Password verification is busy"
			w.Header().Set("Retry-After", "1")
		}
	}
	if status == 401 || status == 403 || status == 404 || status == 410 {
		slog.Info("share access rejected", "target", "audit", "event", "share.access_rejected",
			"reason", key, "caller_id", p.UserID, "resource_id", r.PathValue("id"), "route", r.Pattern)
	}
	if status == 500 {
		slog.Error("sharing request failed", "route", r.Pattern, "error", err)
	}
	writeJSON(w, status, map[string]string{"error_type": key, "message": message})
}

func writeJSON(w http.ResponseWriter, status int, result any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(result)
}
