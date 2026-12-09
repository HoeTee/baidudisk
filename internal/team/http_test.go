package team

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

func try(parse parse, method, query, body string) (*Request, error) {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, "/x"+query, nil)
	} else {
		r = httptest.NewRequest(method, "/x"+query, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	input := &Request{}
	return input, parse(httptest.NewRecorder(), r, input)
}

// TestResourcePage pins the query contract of the two grant listings. An
// unknown sort axis is refused by name rather than falling back to the
// default, which would silently return a differently ordered page.
func TestResourcePage(t *testing.T) {
	incoming := resourcePage("granted_at", IncomingOrders)
	for query, want := range map[string]func(ResourceQuery) bool{
		"": func(q ResourceQuery) bool {
			return q.Limit == DefaultResourceLimit && q.Order == "granted_at" && !q.Reverse && q.ResourceTypes == nil
		},
		"?limit=0":                    func(q ResourceQuery) bool { return q.Limit == 1 },
		"?limit=1":                    func(q ResourceQuery) bool { return q.Limit == 1 },
		"?limit=500":                  func(q ResourceQuery) bool { return q.Limit == MaxResourceLimit },
		"?limit=4294967295":           func(q ResourceQuery) bool { return q.Limit == MaxResourceLimit },
		"?reverse=false&cursor=abc":   func(q ResourceQuery) bool { return !q.Reverse && q.Cursor == "abc" },
		"?reverse=true&order_by=name": func(q ResourceQuery) bool { return q.Reverse && q.Order == "name" },
		"?order_by=granted_by":        func(q ResourceQuery) bool { return q.Order == "granted_by" },
		"?order_by=":                  func(q ResourceQuery) bool { return q.Order == "granted_at" },
		"?resource_types=file,%20drive,calendar,folder": func(q ResourceQuery) bool { return strings.Join(q.ResourceTypes, ",") == "file,drive,folder" },
		"?resource_types=calendar":                      func(q ResourceQuery) bool { return q.ResourceTypes == nil },
	} {
		got, err := try(incoming, http.MethodGet, query, "")
		if err != nil || !want(got.Resources) {
			t.Errorf("incoming %s = %+v, %v", query, got.Resources, err)
		}
	}
	outgoing := resourcePage("first_shared_at", OutgoingOrders)
	for query, want := range map[string]struct {
		code     string
		outgoing bool
	}{
		"?limit=abc": {"invalid_request", false}, "?limit=-1": {"invalid_request", false}, "?limit=1.5": {"invalid_request", false},
		"?limit=4294967296": {"invalid_request", false},
		"?reverse=1":        {"invalid_request", false}, "?reverse=yes": {"invalid_request", false}, "?reverse=on": {"invalid_request", false},
		"?reverse=TRUE":     {"invalid_request", false},
		"?order_by=subject": {"invalid_order_by", false}, "?order_by=granted_by": {"invalid_order_by", true},
	} {
		_, err := try(incoming, http.MethodGet, query, "")
		accepted := strings.Join(IncomingOrders, ", ")
		if want.outgoing {
			_, err = try(outgoing, http.MethodGet, query, "")
			accepted = strings.Join(OutgoingOrders, ", ")
		}
		var teamErr *Error
		if !errors.As(err, &teamErr) || teamErr.Status != 400 || teamErr.Code != want.code {
			t.Errorf("%s = %v, want 400 %s", query, err, want.code)
			continue
		}
		if want.code == "invalid_order_by" && !strings.HasSuffix(teamErr.Message, accepted) {
			t.Errorf("%s message %q does not name the accepted set %q", query, teamErr.Message, accepted)
		}
	}
	// The two listings accept disjoint axes: subject only exists on the
	// outgoing side, granted_by only on the incoming one.
	for query, parse := range map[string]parse{"?order_by=role": outgoing, "?order_by=first_shared_at": outgoing} {
		if got, err := try(parse, http.MethodGet, query, ""); err != nil || got.Resources.Order == "" {
			t.Errorf("outgoing %s = %+v, %v", query, got.Resources, err)
		}
	}
	var long strings.Builder
	for range maxCursorLength + 1 {
		long.WriteString("a")
	}
	if _, err := try(incoming, http.MethodGet, "?cursor="+long.String(), ""); err == nil {
		t.Error("an oversized cursor was accepted")
	}
}

// TestPolicyDefaultsQuery pins dry_run to the literal true or false. A
// truthy-looking ?dry_run=1 must fail the request instead of reading as
// false and saving what the caller meant to preview.
func TestPolicyDefaultsQuery(t *testing.T) {
	for query, dry := range map[string]bool{"": false, "?dry_run=false": false, "?dry_run=true": true} {
		got, err := try(policyDefaults, http.MethodPut, query, `{"forbid_sharing":true}`)
		if err != nil || got.DryRun != dry || len(got.Policies) != 1 || string(got.Policies["forbid_sharing"]) != "true" {
			t.Errorf("defaults %s = %+v, %v", query, got, err)
		}
	}
	for _, query := range []string{"?dry_run=1", "?dry_run=yes", "?dry_run=on", "?dry_run=True", "?dry_run="} {
		if _, err := try(policyDefaults, http.MethodPut, query, `{}`); !errors.Is(err, ErrInvalid) {
			t.Errorf("defaults %s = %v, want invalid request", query, err)
		}
	}
	for _, body := range []string{`null`, `[]`, `{"no_such_knob":true}`, `{"max_public_link_days":0}`} {
		if _, err := try(policyDefaults, http.MethodPut, "?dry_run=true", body); err == nil {
			t.Errorf("defaults accepted body %s", body)
		}
	}
	r := httptest.NewRequest(http.MethodPut, "/x?dry_run=true", strings.NewReader(`{}`))
	if err := policyDefaults(httptest.NewRecorder(), r, &Request{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a body without a JSON content type = %v", err)
	}
}

// TestPolicyPatch pins the null semantics of the per-drive patch: a knob
// sent as null drops the drive's override instead of being stored as null,
// which would shadow the inherited value with "no value".
func TestPolicyPatch(t *testing.T) {
	got, err := try(policyPatch, http.MethodPatch, "", `{"read_only":true,"max_public_link_days":null,"forbid_sharing":false}`)
	if err != nil || len(got.Policies) != 2 || string(got.Policies["read_only"]) != "true" ||
		string(got.Policies["forbid_sharing"]) != "false" || len(got.Remove) != 1 || got.Remove[0] != "max_public_link_days" {
		t.Fatalf("patch = %+v, %v", got, err)
	}
	if got, err = try(policyPatch, http.MethodPatch, "", `{}`); err != nil || got.Policies == nil || len(got.Remove) != 0 {
		t.Fatalf("empty patch = %+v, %v", got, err)
	}
	for _, body := range []string{`{"no_such_knob":true}`, `{"forbid_sharing":"true"}`, `{"max_public_link_days":-3}`, `null`} {
		if _, err := try(policyPatch, http.MethodPatch, "", body); err == nil {
			t.Errorf("patch accepted body %s", body)
		}
	}
}

type recording struct {
	operations chan Operation
	ids        chan string
}

func (r recording) Execute(_ context.Context, _ contract.Principal, q Request) (any, error) {
	r.operations <- q.Operation
	r.ids <- q.ID + "/" + q.Kind
	return nil, nil
}

func serve(method, pattern string, body string) (*httptest.ResponseRecorder, recording) {
	backend := recording{make(chan Operation, 1), make(chan string, 1)}
	mux := http.NewServeMux()
	Register(mux, backend, func(*http.Request, bool) (contract.Principal, error) { return contract.Principal{}, nil })
	r := httptest.NewRequest(method, pattern, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w, backend
}

// TestRouteTable pins every route this package owns to the operation it
// dispatches to, so a method or path that silently stops matching fails here
// rather than as a 404 in the browser.
func TestRouteTable(t *testing.T) {
	const id = "10000000-0000-4000-8000-000000000001"
	for _, want := range []struct {
		method, pattern, id, kind string
		operation                 Operation
		status                    int
	}{
		{http.MethodGet, "/api/grants/incoming/resources", "", "", GrantIncoming, http.StatusOK},
		{http.MethodGet, "/api/grants/outgoing/resources", "", "", GrantOutgoing, http.StatusOK},
		{http.MethodDelete, "/api/drives/" + id, id, "", DriveDelete, http.StatusNoContent},
		{http.MethodDelete, "/api/admin/drives/" + id, id, "", DriveDelete, http.StatusNoContent},
		{http.MethodPatch, "/api/drives/" + id + "/policies", id, "", DrivePolicySet, http.StatusOK},
		{http.MethodGet, "/api/admin/drive-policies/defaults/shared", "", "shared", PolicyDefaults, http.StatusOK},
		{http.MethodPut, "/api/admin/drive-policies/defaults/personal", "", "personal", PolicyDefaultsSet, http.StatusOK},
		{http.MethodGet, "/api/admin/drive-policies/drift", "", "", PolicyDrift, http.StatusOK},
		{http.MethodDelete, "/api/groups/" + id, id, "", GroupDelete, http.StatusNoContent},
		{http.MethodPost, "/api/admin/users/" + id + "/handoff/preview", id, "", HandoffPreview, http.StatusOK},
		{http.MethodPost, "/api/admin/users/" + id + "/handoff", id, "", HandoffExecute, http.StatusOK},
	} {
		body := ""
		if want.method == http.MethodPatch || want.method == http.MethodPut {
			body = `{"read_only":true}`
		}
		if want.operation == HandoffPreview || want.operation == HandoffExecute {
			body = `{"target_user_id":"10000000-0000-4000-8000-000000000002","idempotency_key":"route"}`
		}
		w, backend := serve(want.method, want.pattern, body)
		operation, ids := <-backend.operations, <-backend.ids
		if operation != want.operation || ids != want.id+"/"+want.kind || w.Code != want.status {
			t.Errorf("%s %s dispatched %s (%s) with %d, want %s with %d", want.method, want.pattern, operation, ids, w.Code, want.operation, want.status)
		}
	}
	// Drive roots and grant ids are uuids; an unparsable one is refused
	// before the store sees it.
	w, _ := serve(http.MethodDelete, "/api/drives/not-a-uuid", "")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"invalid_request"`) {
		t.Fatalf("malformed drive id = %d %s", w.Code, w.Body.String())
	}
}

// TestHandoffBody pins the body contract of the two offboarding routes. A
// preview may omit the recipient and an execution may not; the key falls back
// to the Idempotency-Key header only when the body has none; and a batch size
// outside its range is refused rather than clamped, because it is a knob the
// caller believes it set.
func TestHandoffBody(t *testing.T) {
	const target = "10000000-0000-4000-8000-000000000002"
	preview, execute := handoff(false), handoff(true)
	for body, want := range map[string]func(HandoffInput) bool{
		`{}`: func(h HandoffInput) bool { return h == HandoffInput{TransferSoleOwnerDrives: true, BatchSize: 200} },
		`{"target_user_id":"` + target + `"}`: func(h HandoffInput) bool {
			return h == HandoffInput{TargetUserID: target, TransferSoleOwnerDrives: true, BatchSize: 200}
		},
		`{"target_user_id":" ` + strings.ToUpper(target) + ` ","transfer_sole_owner_drives":false,"batch_size":1}`: func(h HandoffInput) bool {
			return h == HandoffInput{TargetUserID: target, BatchSize: 1}
		},
		`{"transfer_sole_owner_drives":null,"batch_size":1000}`: func(h HandoffInput) bool {
			return h == HandoffInput{TransferSoleOwnerDrives: true, BatchSize: 1000}
		},
	} {
		got, err := try(preview, http.MethodPost, "", body)
		if err != nil || !want(got.Handoff) {
			t.Errorf("preview %s = %+v, %v", body, got.Handoff, err)
		}
	}
	got, err := try(execute, http.MethodPost, "", `{"target_user_id":"`+target+`","idempotency_key":"k","transfer_sole_owner_drives":false,"batch_size":1}`)
	if err != nil || got.Handoff != (HandoffInput{TargetUserID: target, IdempotencyKey: "k", BatchSize: 1}) {
		t.Errorf("execute = %+v, %v", got.Handoff, err)
	}
	// Body key, Idempotency-Key header, and the key the request resolves to.
	for _, c := range [][3]string{
		{`{"target_user_id":"` + target + `"}`, "", ""},
		{`{"target_user_id":"` + strings.ToUpper(target) + `"}`, " from-header ", "from-header"},
		{`{"target_user_id":"` + target + `","idempotency_key":" k "}`, "header", "k"},
		{`{"target_user_id":"` + target + `","idempotency_key":""}`, "header", "header"},
	} {
		body, header, want := c[0], c[1], c[2]
		r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if header != "" {
			r.Header.Set("Idempotency-Key", header)
		}
		input := &Request{}
		err := execute(httptest.NewRecorder(), r, input)
		if want == "" {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("body %s with header %q = %v, want invalid request", body, header, err)
			}
		} else if err != nil || input.Handoff.IdempotencyKey != want {
			t.Errorf("key resolution %s with header %q = %q, %v", body, header, input.Handoff.IdempotencyKey, err)
		}
	}
	// Malformed for either route: a bad body, a bad recipient or a knob out
	// of range.
	for _, body := range []string{
		`null`, `{"target_user_id":"not-a-uuid","idempotency_key":"k"}`,
		`{"target_user_id":"` + target + `","idempotency_key":"k","batch_size":0}`,
		`{"target_user_id":"` + target + `","idempotency_key":"k","batch_size":1001}`,
		`{"target_user_id":"` + target + `","idempotency_key":"k","batch_size":200.5}`,
		`{"target_user_id":"` + target + `","idempotency_key":"k","transfer_sole_owner_drives":"no"}`,
	} {
		for name, parse := range map[string]parse{"preview": preview, "execute": execute} {
			if _, err := try(parse, http.MethodPost, "", body); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s accepted %s: %v", name, body, err)
			}
		}
	}
	// An execution alone needs a recipient and a non-blank key.
	for _, body := range []string{`{}`, `{"idempotency_key":"k"}`, `{"target_user_id":"` + target + `"}`, `{"target_user_id":"` + target + `","idempotency_key":"   "}`} {
		if _, err := try(preview, http.MethodPost, "", body); err != nil {
			t.Errorf("preview refused %s: %v", body, err)
		}
		if _, err := try(execute, http.MethodPost, "", body); !errors.Is(err, ErrInvalid) {
			t.Errorf("execute accepted %s: %v", body, err)
		}
	}
	long := strings.Repeat("k", MaxHandoffKeyLength+1)
	if _, err := try(execute, http.MethodPost, "", `{"target_user_id":"`+target+`","idempotency_key":"`+long+`"}`); !errors.Is(err, ErrInvalid) {
		t.Errorf("execute accepted a %d-character key: %v", len(long), err)
	}
	if _, err := try(execute, http.MethodPost, "", `{"target_user_id":"`+target+`","idempotency_key":"a\u0000b"}`); !errors.Is(err, ErrInvalid) {
		t.Errorf("execute accepted a control character in the key: %v", err)
	}
}
