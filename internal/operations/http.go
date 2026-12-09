package operations

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type AdminScope string

const ServerAdmin AdminScope = "server_admin"

type AdminAccess struct {
	UserID string
	Scope  AdminScope
	Reader Reader
}

// AdminGate resolves current browser session, internal status, admin:ro scope,
// and server-wide administrator or owner role from server-owned state.
type AdminGate func(*http.Request) (AdminAccess, error)

type adminHTTP struct {
	reader Reader
	gate   AdminGate
	origin string
	key    [32]byte
}

const maxToken = 12 * 1024

// Register mounts the two private admin GET routes. Share the signing key
// between instances that serve the same PostgreSQL installation.
func Register(mux *http.ServeMux, reader Reader, gate AdminGate, origin string, key [32]byte) error {
	if reader == nil || gate == nil || key == ([32]byte{}) {
		return errors.New("operation routes require a reader, admin gate and signing key")
	}
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != u.Scheme+"://"+u.Host {
			return errors.New("operation public origin must be an HTTPS origin")
		}
	}
	h := adminHTTP{reader, gate, origin, key}
	mux.HandleFunc("GET /api/admin/operations", h.serve(false))
	mux.HandleFunc("GET /api/admin/operations/export", h.serve(true))
	return nil
}

type Page struct {
	Items      []Record `json:"items"`
	NextCursor *string  `json:"next_cursor"`
	Snapshot   string   `json:"snapshot"`
}

type pageToken struct {
	Snapshot string    `json:"snapshot"`
	Binding  [32]byte  `json:"binding"`
	Until    time.Time `json:"expires"`
	After    *Position `json:"after,omitempty"`
}

func (h adminHTTP) sign(token pageToken) string {
	body, _ := json.Marshal(token)
	mac := hmac.New(sha256.New, h.key[:])
	mac.Write(body)
	return base64.RawURLEncoding.EncodeToString(body) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (h adminHTTP) open(raw string, binding [32]byte, now time.Time, cursor bool) (token pageToken, err error) {
	if len(raw) > maxToken {
		return token, ErrInvalid
	}
	encoded, signature, ok := strings.Cut(raw, ".")
	if !ok {
		return token, ErrInvalid
	}
	body, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return token, ErrInvalid
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	mac := hmac.New(sha256.New, h.key[:])
	mac.Write(body)
	if err != nil || !hmac.Equal(mac.Sum(nil), sig) || json.Unmarshal(body, &token) != nil ||
		token.Snapshot == "" || token.Binding != binding || !now.Before(token.Until) || cursor != (token.After != nil) {
		return pageToken{}, ErrInvalid
	}
	return token, nil
}

func (h adminHTTP) serve(export bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			adminError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Use GET")
			return
		}
		if !h.sameOrigin(r) {
			denyAdmin(w, r, http.StatusForbidden, "invalid_origin", "")
			return
		}
		access, err := h.gate(r)
		switch {
		case errors.Is(err, ErrUnauthenticated):
			denyAdmin(w, r, http.StatusUnauthorized, "unauthenticated", "")
			return
		case errors.Is(err, ErrForbidden) || err == nil && (access.Scope != ServerAdmin || !ValidID(access.UserID)):
			denyAdmin(w, r, http.StatusForbidden, "server_admin_required", access.UserID)
			return
		case err != nil:
			unavailable(w, r)
			return
		}

		query, rawToken, cursor, err := parseRead(r.URL.RawQuery, export)
		if err != nil {
			badQuery(w)
			return
		}
		serialized, _ := json.Marshal(struct {
			UserID string
			Filter Filter
		}{access.UserID, query.Filter})
		binding := sha256.Sum256(serialized)
		now := time.Now().UTC()
		token := pageToken{Binding: binding, Until: now.Add(30 * time.Minute)}
		if rawToken != "" {
			token, err = h.open(rawToken, binding, now, cursor)
			if err != nil {
				badQuery(w)
				return
			}
			query.Snapshot, query.After = token.Snapshot, token.After
		}
		reader := access.Reader
		if reader == nil {
			reader = h.reader
		}
		items, snapshot, err := reader.Read(r.Context(), query)
		if errors.Is(err, ErrUnauthenticated) {
			denyAdmin(w, r, http.StatusUnauthorized, "unauthenticated", access.UserID)
			return
		}
		if errors.Is(err, ErrForbidden) {
			denyAdmin(w, r, http.StatusForbidden, "server_admin_required", access.UserID)
			return
		}
		if err != nil || snapshot == "" || len(snapshot) > maxSnapshot {
			unavailable(w, r)
			return
		}
		token.Snapshot, token.After = snapshot, nil
		page := Page{Items: items, Snapshot: h.sign(token)}
		if page.Items == nil {
			page.Items = []Record{}
		}
		if len(items) > query.Limit {
			page.Items = items[:query.Limit]
			last := page.Items[query.Limit-1]
			token.After = &Position{OccurredAt: last.OccurredAt, ID: last.ID}
			next := h.sign(token)
			page.NextCursor = &next
		}
		if len(page.Snapshot) > maxToken || page.NextCursor != nil && len(*page.NextCursor) > maxToken {
			unavailable(w, r)
			return
		}
		if export {
			writeCSV(w, r, page)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}
}

var utcTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,6})?Z$`)

func parseRead(raw string, export bool) (q ReadQuery, token string, cursor bool, err error) {
	if len(raw) > maxToken+1024 {
		return q, "", false, ErrInvalid
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return q, "", false, ErrInvalid
	}
	q.Limit = 50
	maximum := 200
	if export {
		q.Limit, maximum = 1000, 1000
	}
	for key, args := range values {
		if len(args) != 1 || args[0] == "" {
			return q, "", false, ErrInvalid
		}
		value := args[0]
		switch key {
		case "actor_kind":
			q.Filter.ActorKind = ActorKind(value)
		case "actor_id":
			q.Filter.ActorID = value
		case "action":
			q.Filter.Action = Action(value)
		case "drive_id":
			q.Filter.DriveID = value
		case "from", "until":
			parsed, parseErr := time.Parse(time.RFC3339Nano, value)
			if !utcTimestamp.MatchString(value) || parseErr != nil || parsed.Year() < 1 || parsed.IsZero() {
				return q, "", false, ErrInvalid
			}
			if key == "from" {
				q.Filter.From = parsed
			} else {
				q.Filter.Until = parsed
			}
		case "limit":
			parsed, parseErr := strconv.Atoi(value)
			if parseErr != nil || parsed < 1 || parsed > maximum || strconv.Itoa(parsed) != value {
				return q, "", false, ErrInvalid
			}
			q.Limit = parsed
		case "cursor", "snapshot":
			if token != "" {
				return q, "", false, ErrInvalid
			}
			token, cursor = value, key == "cursor"
		default:
			return q, "", false, ErrInvalid
		}
	}
	if !q.Filter.valid() {
		return q, "", false, ErrInvalid
	}
	return q, token, cursor, nil
}

func (h adminHTTP) sameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 {
		return false
	}
	if h.origin != "" {
		return origins[0] == h.origin
	}
	if r.TLS != nil {
		return origins[0] == "https://"+r.Host
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	return (host == "localhost" || net.ParseIP(strings.Trim(host, "[]")).IsLoopback()) && origins[0] == "http://"+r.Host
}

func denyAdmin(w http.ResponseWriter, r *http.Request, status int, reason, user string) {
	slog.Info("operation reader denied", "target", "audit", "event", "operations.access_rejected",
		"reason", reason, "caller_id", user, "method", r.Method, "route", r.Pattern)
	if status == http.StatusUnauthorized {
		adminError(w, status, "unauthenticated", "Sign in to continue")
		return
	}
	adminError(w, status, "forbidden", "Request forbidden")
}

func badQuery(w http.ResponseWriter) {
	adminError(w, http.StatusBadRequest, "invalid_request", "Invalid operation query")
}

func unavailable(w http.ResponseWriter, r *http.Request) {
	slog.Error("operation reader failed", "route", r.Pattern)
	w.Header().Set("Retry-After", "1")
	adminError(w, http.StatusServiceUnavailable, "unavailable", "Request temporarily unavailable")
}

func adminError(w http.ResponseWriter, status int, key, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Type    string `json:"error_type"`
		Message string `json:"message"`
	}{key, message})
}

func writeCSV(w http.ResponseWriter, r *http.Request, page Page) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="operations.csv"`)
	w.Header().Set("X-Operations-Snapshot", page.Snapshot)
	if page.NextCursor != nil {
		w.Header().Set("X-Operations-Next-Cursor", *page.NextCursor)
	}
	out := csv.NewWriter(w)
	_ = out.Write([]string{"event_id", "occurred_at", "actor_kind", "actor_id", "actor_name", "action", "drive_id",
		"target_kind", "target_id", "target_name", "operation_id", "parent_before_id", "parent_after_id", "file_id", "version_id"})
	for _, item := range page.Items {
		if err := out.Write([]string{strconv.FormatInt(item.ID, 10), item.OccurredAt.UTC().Format(time.RFC3339Nano),
			string(item.Actor.Kind), item.Actor.ID, safeCell(item.Actor.Name), string(item.Action), optional(item.DriveID),
			string(item.Target.Kind), item.Target.ID, safeCell(item.Target.Name), string(item.OperationID),
			optional(item.ParentBeforeID), optional(item.ParentAfterID), optional(item.FileID), optional(item.VersionID)}); err != nil {
			break
		}
	}
	out.Flush()
	if out.Error() != nil {
		slog.Warn("operation export interrupted", "route", r.Pattern)
	}
}

func optional(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func safeCell(value *string) string {
	s := optional(value)
	trimmed := strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.In(r, unicode.Cf)
	})
	first, _ := utf8.DecodeRuneInString(s)
	visible, _ := utf8.DecodeRuneInString(trimmed)
	if unicode.IsControl(first) || unicode.In(first, unicode.Cf) || strings.ContainsRune("=+-@＝＋－＠", visible) {
		return "'" + s
	}
	return s
}
