package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

type Authenticate func(*http.Request, bool) (contract.Principal, error)
type parse func(http.ResponseWriter, *http.Request, *Request) error

type route struct {
	pattern    string
	op         Operation
	status     int
	adminDrive bool
	parse      parse
}

func Register(mux *http.ServeMux, backend Backend, authenticate Authenticate) {
	for _, entry := range routes {
		mux.HandleFunc(entry.pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			p, err := authenticate(r, r.Method != http.MethodGet && r.Method != http.MethodHead)
			if err != nil {
				slog.Info("team request rejected", "target", "audit", "event", "team.access_rejected", "reason", "request_authentication", "caller_id", p.UserID, "route", r.Pattern)
				respondError(w, r, err)
				return
			}
			input := Request{Operation: entry.op, ID: r.PathValue("id"), Kind: r.PathValue("kind"), AdminDrive: entry.adminDrive}
			if input.ID != "" && !identifier(&input.ID) {
				respondError(w, r, ErrInvalid)
				return
			}
			if entry.parse != nil {
				if err := entry.parse(w, r, &input); err != nil {
					respondError(w, r, err)
					return
				}
			}
			result, err := backend.Execute(r.Context(), p, input)
			if err != nil {
				respondError(w, r, err)
				return
			}
			if entry.status == 204 || result == nil {
				w.WriteHeader(entry.status)
				return
			}
			respond(w, entry.status, result)
		})
	}
}

var routes = []route{
	{"GET /api/admin/users", Users, 200, false, page(50, 200)},
	{"GET /api/admin/users/{id}", UserDetail, 200, false, nil},
	{"PUT /api/admin/users/{id}/quota", UserQuota, 200, false, quota},
	{"POST /api/admin/users/{id}/handoff/preview", HandoffPreview, 200, false, handoff(false)},
	{"POST /api/admin/users/{id}/handoff", HandoffExecute, 200, false, handoff(true)},
	{"GET /api/users/{id}", UserProfile, 200, false, nil},
	{"GET /api/address-books/system/contacts", Directory, 200, false, page(50, 200)},
	{"GET /api/groups", Groups, 200, false, page(50, 200)},
	{"GET /api/groups/search", GroupSearch, 200, false, page(8, 200)},
	{"POST /api/groups", GroupCreate, 201, false, group},
	{"GET /api/groups/{id}", GroupDetail, 200, false, nil},
	{"PATCH /api/groups/{id}", GroupRename, 200, false, group},
	{"DELETE /api/groups/{id}", GroupDelete, 204, false, nil},
	{"GET /api/groups/{id}/members", GroupMembers, 200, false, nil},
	{"POST /api/groups/{id}/members", GroupAdd, 201, false, groupAdd},
	{"DELETE /api/groups/{id}/members/user/{uid}", GroupRemove, 204, false, groupRemove("user", "uid")},
	{"DELETE /api/groups/{id}/members/group/{gid}", GroupRemove, 204, false, groupRemove("group", "gid")},
	{"GET /api/admin/drives", Drives, 200, true, nil},
	{"POST /api/drives", DriveCreate, 201, false, drive},
	{"DELETE /api/drives/{id}", DriveDelete, 204, false, nil},
	{"GET /api/drives/{id}/members", DriveMembers, 200, false, nil},
	{"POST /api/drives/{id}/members", DriveMemberSet, 201, false, driveMemberSet(false)},
	{"PATCH /api/drives/{id}/members/{kind}/{sid}", DriveMemberSet, 200, false, driveMemberSet(true)},
	{"DELETE /api/drives/{id}/members/{kind}/{sid}", DriveMemberRemove, 204, false, driveMemberRemove},
	{"DELETE /api/admin/drives/{id}", DriveDelete, 204, true, nil},
	{"GET /api/admin/drives/{id}/members", DriveMembers, 200, true, nil},
	{"POST /api/admin/drives/{id}/members", DriveMemberSet, 201, true, driveMemberSet(false)},
	{"PATCH /api/admin/drives/{id}/members/{kind}/{sid}", DriveMemberSet, 200, true, driveMemberSet(true)},
	{"DELETE /api/admin/drives/{id}/members/{kind}/{sid}", DriveMemberRemove, 204, true, driveMemberRemove},
	{"PATCH /api/drives/{id}/quota", DriveQuota, 200, false, quota},
	{"PATCH /api/drives/{id}/policies", DrivePolicySet, 200, false, policyPatch},
	{"GET /api/admin/drive-policies/defaults/{kind}", PolicyDefaults, 200, false, nil},
	{"PUT /api/admin/drive-policies/defaults/{kind}", PolicyDefaultsSet, 200, false, policyDefaults},
	{"GET /api/admin/drive-policies/drift", PolicyDrift, 200, false, nil},
	{"GET /api/grants", GrantList, 200, false, grantList},
	{"GET /api/grants/incoming/resources", GrantIncoming, 200, false, resourcePage("granted_at", IncomingOrders)},
	{"GET /api/grants/outgoing/resources", GrantOutgoing, 200, false, resourcePage("first_shared_at", OutgoingOrders)},
	{"POST /api/grants", GrantCreate, 201, false, grantWrite},
	{"PUT /api/grants/role", GrantSet, 200, false, grantWrite},
	{"DELETE /api/grants/{id}", GrantRemove, 204, false, nil},
}

func identifier(id *string) bool {
	*id = strings.ToLower(*id)
	return upload.IsUUID(*id)
}

func validSubject(s *Subject) bool {
	return (s.Type == "user" || s.Type == "group") && identifier(&s.ID)
}

func validResource(s *Resource) bool {
	return (s.Type == "drive" || s.Type == "folder" || s.Type == "file") && identifier(&s.ID)
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	content, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if content != "application/json" || err != nil {
		return ErrInvalid
	}
	body := http.MaxBytesReader(w, r.Body, 32<<10)
	defer body.Close()
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(15 * time.Second))
	data, err := io.ReadAll(body)
	_ = controller.SetReadDeadline(time.Time{})
	data = bytes.TrimSpace(data)
	if err != nil || len(data) == 0 || data[0] != '{' || !utf8.Valid(data) || json.Unmarshal(data, v) != nil {
		return ErrInvalid
	}
	return nil
}

func page(defaultLimit, maxLimit int) parse {
	return func(_ http.ResponseWriter, r *http.Request, input *Request) error {
		q := r.URL.Query()
		input.Page.Limit = defaultLimit
		if raw := q.Get("limit"); raw != "" {
			limit, err := strconv.Atoi(raw)
			if err != nil || limit < 1 {
				return ErrInvalid
			}
			input.Page.Limit = min(limit, maxLimit)
		}
		if raw := q.Get("offset"); raw != "" {
			offset, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || offset < 0 {
				return ErrInvalid
			}
			input.Page.Offset = int(offset)
		}
		input.Page.Query = strings.TrimSpace(q.Get("q"))
		if input.Operation == Directory {
			input.Page.Query = strings.TrimSpace(q.Get("search"))
			input.Page.IncludeSelf = q.Get("include_self") == "true"
		}
		if len(input.Page.Query) > 255 || strings.ContainsRune(input.Page.Query, 0) {
			return ErrInvalid
		}
		return nil
	}
}

func group(w http.ResponseWriter, r *http.Request, input *Request) error {
	return decode(w, r, &input.Group)
}

func drive(w http.ResponseWriter, r *http.Request, input *Request) error {
	if err := decode(w, r, &input.Drive); err != nil {
		return err
	}
	if !validSubject(&input.Drive.Owner) {
		return ErrInvalid
	}
	return nil
}

func quota(w http.ResponseWriter, r *http.Request, input *Request) error {
	var body struct {
		Quota *int64 `json:"quota_bytes"`
	}
	if err := decode(w, r, &body); err != nil {
		return err
	}
	input.Quota = body.Quota
	return nil
}

// handoff reads the body shared by the two offboarding routes. The recipient
// is optional on a preview. An execution needs a recipient and an idempotency
// key, taken from the body or the Idempotency-Key header, so a retried
// request can never move the tree twice. A batch size outside its range is
// refused rather than clamped: it is a knob the caller believes it set.
func handoff(execute bool) parse {
	return func(w http.ResponseWriter, r *http.Request, input *Request) error {
		var body struct {
			TargetUserID            *string `json:"target_user_id"`
			IdempotencyKey          *string `json:"idempotency_key"`
			TransferSoleOwnerDrives *bool   `json:"transfer_sole_owner_drives"`
			BatchSize               *int    `json:"batch_size"`
		}
		if err := decode(w, r, &body); err != nil {
			return err
		}
		h := &input.Handoff
		h.TransferSoleOwnerDrives = body.TransferSoleOwnerDrives == nil || *body.TransferSoleOwnerDrives
		h.BatchSize = DefaultHandoffBatchSize
		if body.BatchSize != nil {
			if *body.BatchSize < 1 || *body.BatchSize > MaxHandoffBatchSize {
				return ErrInvalid
			}
			h.BatchSize = *body.BatchSize
		}
		if body.TargetUserID != nil {
			h.TargetUserID = strings.TrimSpace(*body.TargetUserID)
			if !identifier(&h.TargetUserID) {
				return ErrInvalid
			}
		}
		if !execute {
			return nil
		}
		if h.TargetUserID == "" {
			return ErrInvalid
		}
		h.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if body.IdempotencyKey != nil && strings.TrimSpace(*body.IdempotencyKey) != "" {
			h.IdempotencyKey = strings.TrimSpace(*body.IdempotencyKey)
		}
		if h.IdempotencyKey == "" || len(h.IdempotencyKey) > MaxHandoffKeyLength || strings.ContainsFunc(h.IdempotencyKey, unicode.IsControl) {
			return ErrInvalid
		}
		return nil
	}
}

func groupAdd(w http.ResponseWriter, r *http.Request, input *Request) error {
	var body struct {
		User  *string `json:"user_id"`
		Group *string `json:"group_id"`
	}
	if err := decode(w, r, &body); err != nil {
		return err
	}
	switch {
	case body.User != nil && body.Group == nil:
		input.Grant.Subject = Subject{"user", *body.User}
	case body.Group != nil && body.User == nil:
		input.Grant.Subject = Subject{"group", *body.Group}
	default:
		return ErrInvalid
	}
	if !validSubject(&input.Grant.Subject) {
		return ErrInvalid
	}
	return nil
}

func groupRemove(kind, key string) parse {
	return func(_ http.ResponseWriter, r *http.Request, input *Request) error {
		input.Grant.Subject = Subject{kind, r.PathValue(key)}
		if !validSubject(&input.Grant.Subject) {
			return ErrInvalid
		}
		return nil
	}
}

func driveMemberSet(subjectFromPath bool) parse {
	return func(w http.ResponseWriter, r *http.Request, input *Request) error {
		if err := decode(w, r, &input.Grant); err != nil {
			return err
		}
		if subjectFromPath {
			return driveMemberRemove(w, r, input)
		}
		input.MemberCreate = true
		input.Grant.Resource = Resource{"drive", input.ID}
		if !validSubject(&input.Grant.Subject) {
			return ErrInvalid
		}
		return nil
	}
}

func driveMemberRemove(_ http.ResponseWriter, r *http.Request, input *Request) error {
	input.Grant.Subject = Subject{r.PathValue("kind"), r.PathValue("sid")}
	input.Grant.Resource = Resource{"drive", input.ID}
	if !validSubject(&input.Grant.Subject) {
		return ErrInvalid
	}
	return nil
}

func grantList(_ http.ResponseWriter, r *http.Request, input *Request) error {
	q := r.URL.Query()
	input.Grant.Resource = Resource{q.Get("resource_type"), q.Get("resource_id")}
	if !validResource(&input.Grant.Resource) {
		return ErrInvalid
	}
	return nil
}

// resourcePage reads the contract the two grant listings share. An unknown
// resource type is ignored; an unknown sort axis is refused by name.
func resourcePage(defaultOrder string, orders []string) parse {
	return func(_ http.ResponseWriter, r *http.Request, input *Request) error {
		q := r.URL.Query()
		page := &input.Resources
		page.Order, page.Limit = defaultOrder, DefaultResourceLimit
		if raw := q.Get("limit"); raw != "" {
			limit, err := strconv.ParseUint(raw, 10, 32)
			if err != nil {
				return ErrInvalid
			}
			page.Limit = int(min(max(limit, 1), MaxResourceLimit))
		}
		page.Cursor = q.Get("cursor")
		if len(page.Cursor) > maxCursorLength {
			return ErrInvalid
		}
		switch q.Get("reverse") {
		case "":
		case "false":
		case "true":
			page.Reverse = true
		default:
			return ErrInvalid
		}
		if raw := q.Get("order_by"); raw != "" && raw != defaultOrder {
			if !slices.Contains(orders, raw) {
				return &Error{Status: 400, Code: "invalid_order_by", Message: "Unsupported order_by. Accepted: " + strings.Join(orders, ", ")}
			}
			page.Order = raw
		}
		for _, kind := range strings.Split(q.Get("resource_types"), ",") {
			if kind = strings.TrimSpace(kind); slices.Contains(ResourceKinds, kind) {
				page.ResourceTypes = append(page.ResourceTypes, kind)
			}
		}
		return nil
	}
}

func policyPatch(w http.ResponseWriter, r *http.Request, input *Request) error {
	bag, err := decodePolicies(w, r)
	if err != nil {
		return err
	}
	for knob, value := range bag {
		if string(value) == "null" {
			delete(bag, knob)
			input.Remove = append(input.Remove, knob)
		}
	}
	input.Policies = bag
	return nil
}

// policyDefaults accepts only the literal true or false for dry_run. A
// truthy-looking ?dry_run=1 must fail the request instead of reading as
// false and saving what the caller meant to preview.
func policyDefaults(w http.ResponseWriter, r *http.Request, input *Request) error {
	query, dryRun := r.URL.Query(), r.URL.Query().Get("dry_run")
	switch {
	case !query.Has("dry_run"), dryRun == "false":
	case dryRun == "true":
		input.DryRun = true
	default:
		return ErrInvalid
	}
	bag, err := decodePolicies(w, r)
	input.Policies = bag
	return err
}

func decodePolicies(w http.ResponseWriter, r *http.Request) (PolicyBag, error) {
	var object map[string]json.RawMessage
	if err := decode(w, r, &object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, ErrInvalid
	}
	return object, ValidatePolicyBag(object)
}

func grantWrite(w http.ResponseWriter, r *http.Request, input *Request) error {
	if err := decode(w, r, &input.Grant); err != nil {
		return err
	}
	if !validSubject(&input.Grant.Subject) || !validResource(&input.Grant.Resource) {
		return ErrInvalid
	}
	return nil
}

func respondError(w http.ResponseWriter, r *http.Request, err error) {
	var teamErr *Error
	var uploadErr *upload.Error
	switch {
	case errors.As(err, &teamErr):
		respond(w, teamErr.Status, map[string]string{"error_type": teamErr.Code, "message": teamErr.Message})
	case errors.As(err, &uploadErr):
		respond(w, uploadErr.Status, map[string]string{"error_type": uploadErr.Type, "message": uploadErr.Message})
	default:
		slog.Error("team request failed", "route", r.Pattern, "error", err)
		respond(w, 503, map[string]string{"error_type": "unavailable", "message": "Request temporarily unavailable"})
	}
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
