package sharing

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

// Regression pin: the collection box takes the file and nothing else. A
// visitor that smuggles folder_id, conflict or file_id into the declaration
// would aim the session at another folder or at replacing an existing
// entry, so the body is closed and both fields reach the mint empty.
type boxStore struct{ mode string }

func (boxStore) Owner(context.Context, contract.Principal, OwnerRequest) (any, error) {
	return nil, ErrDenied
}

func (s boxStore) Open(_ context.Context, token string, _ Visit, _ *string) (Link, string, time.Time, error) {
	if token != "upload-only-fixture-token" {
		return Link{}, "", time.Time{}, ErrMissing
	}
	return Link{Target: Target{ID: "11111111-1111-4111-8111-111111111111", Kind: "folder"},
		ID: "22222222-2222-4222-8222-222222222222", Name: "Drop box", Mode: s.mode,
	}, "33333333-3333-4333-8333-333333333333", time.Now().Add(time.Hour), nil
}

// apiError stands in for an upload refusal, which sharing renders without
// importing the upload package.
type apiError struct{ status int }

func (apiError) Error() string { return "api" }
func (e apiError) ApiResponse() (int, string, string) {
	return e.status, "quota_exceeded", "The upload would exceed quota"
}

const (
	boxToken       = "upload-only-fixture-token"
	boxKey         = "44444444-4444-4444-8444-444444444444"
	boxDeclaration = `{"name":"notes.txt","size_bytes":31,"sha256":"` +
		"0000000000000000000000000000000000000000000000000000000000000000" + `"}`
)

// boxVisitor opens an upload-only link once, so the client holds the ring
// seat every later request is authenticated by.
func boxVisitor(t *testing.T, mode string, mint MintUpload) (*http.Client, string) {
	t.Helper()
	browser, err := NewBrowser(boxStore{mode}, sha256.Sum256([]byte("box fixture")), false)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	browser.RegisterPublic(mux, nil)
	browser.RegisterPublicUpload(mux, mint)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	status, body := request(t, c, http.MethodGet, server.URL+"/api/s/"+boxToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("open => %d %s", status, body)
	}
	return c, server.URL
}

func request(t *testing.T, c *http.Client, method, url, body string, key []string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("Origin", "http://"+r.Host)
	for _, k := range key {
		r.Header.Add("Idempotency-Key", k)
	}
	response, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw := new(strings.Builder)
	if _, err := io.Copy(raw, response.Body); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, raw.String()
}

func TestUploadOnlyEndpointHandsTheServerTheDestination(t *testing.T) {
	var got struct {
		session string
		token   string
		key     string
		create  contract.CreateUpload
	}
	mint := func(_ context.Context, visit Visit, token, key string, input contract.CreateUpload) (contract.UploadStatus, bool, error) {
		got.session, got.token, got.key, got.create = visit.SessionIDs[0], token, key, input
		return contract.UploadStatus{ID: boxKey, State: contract.Uploading, Parts: []contract.Part{}}, true, nil
	}
	c, base := boxVisitor(t, ModeUploadOnly, mint)
	status, body := request(t, c, http.MethodPost, base+"/api/s/"+boxToken+"/uploads", boxDeclaration, []string{boxKey})
	if status != http.StatusCreated || !strings.Contains(body, `"id":"`+boxKey+`"`) {
		t.Fatalf("create => %d %s", status, body)
	}
	if got.token != boxToken || got.key != boxKey || got.session != "33333333-3333-4333-8333-333333333333" ||
		got.create.FolderID != "" || got.create.Conflict != "" || got.create.Name != "notes.txt" || got.create.SizeBytes != 31 {
		t.Fatalf("mint received %+v", got)
	}
	// A replay of the same key renders as 200, like the ordinary upload route.
	replay := func(_ context.Context, _ Visit, _, _ string, _ contract.CreateUpload) (contract.UploadStatus, bool, error) {
		return contract.UploadStatus{ID: boxKey, State: contract.Uploading}, false, nil
	}
	c, base = boxVisitor(t, ModeUploadOnly, replay)
	if status, _ = request(t, c, http.MethodPost, base+"/api/s/"+boxToken+"/uploads", boxDeclaration, []string{boxKey}); status != http.StatusOK {
		t.Fatalf("replay => %d", status)
	}
}

func TestUploadOnlyEndpointRefusesVisitorChosenFields(t *testing.T) {
	var reached int
	mint := func(context.Context, Visit, string, string, contract.CreateUpload) (contract.UploadStatus, bool, error) {
		reached++
		return contract.UploadStatus{ID: boxKey, State: contract.Uploading}, true, nil
	}
	c, base := boxVisitor(t, ModeUploadOnly, mint)
	url := base + "/api/s/" + boxToken + "/uploads"
	for name, body := range map[string]string{
		"folder_id": strings.Replace(boxDeclaration, `"name"`, `"folder_id":"11111111-1111-4111-8111-111111111111","name"`, 1),
		"conflict":  strings.Replace(boxDeclaration, `"name"`, `"conflict":"replace","name"`, 1),
		"file_id":   strings.Replace(boxDeclaration, `"name"`, `"file_id":"11111111-1111-4111-8111-111111111111","name"`, 1),
		"no digest": `{"name":"notes.txt","size_bytes":31}`,
	} {
		if status, _ := request(t, c, http.MethodPost, url, body, []string{boxKey}); status != http.StatusBadRequest {
			t.Fatalf("%s => %d, expected 400", name, status)
		}
	}
	for name, key := range map[string][]string{"no key": nil, "two keys": {boxKey, boxKey}, "bad key": {"not-a-key"}} {
		if status, _ := request(t, c, http.MethodPost, url, boxDeclaration, key); status != http.StatusBadRequest {
			t.Fatalf("%s => %d, expected 400", name, status)
		}
	}
	if reached != 0 {
		t.Fatalf("%d refused declarations reached the mint", reached)
	}
	// A download link is not a collection box. The mint resolves the link and
	// answers ErrMissing for any other mode, whatever the body says; the
	// endpoint must render that as the same 404 a stranger gets.
	c, base = boxVisitor(t, ModeDownload, func(context.Context, Visit, string, string, contract.CreateUpload) (contract.UploadStatus, bool, error) {
		return contract.UploadStatus{}, false, ErrMissing
	})
	if status, body := request(t, c, http.MethodPost, base+"/api/s/"+boxToken+"/uploads", boxDeclaration, []string{boxKey}); status != http.StatusNotFound {
		t.Fatalf("download link => %d %s, expected 404", status, body)
	}
}

func TestUploadOnlyEndpointRendersUploadRefusals(t *testing.T) {
	mint := func(context.Context, Visit, string, string, contract.CreateUpload) (contract.UploadStatus, bool, error) {
		return contract.UploadStatus{}, false, apiError{http.StatusInsufficientStorage}
	}
	c, base := boxVisitor(t, ModeUploadOnly, mint)
	status, body := request(t, c, http.MethodPost, base+"/api/s/"+boxToken+"/uploads", boxDeclaration, []string{boxKey})
	if status != http.StatusInsufficientStorage || !strings.Contains(body, `"error_type":"quota_exceeded"`) {
		t.Fatalf("refusal => %d %s", status, body)
	}
	// Without a ring seat the endpoint reveals nothing about the token.
	stranger, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, _ = request(t, &http.Client{Jar: stranger}, http.MethodPost, base+"/api/s/"+boxToken+"/uploads", boxDeclaration, []string{boxKey}); status != http.StatusNotFound {
		t.Fatalf("stranger => %d, expected 404", status)
	}
}

func TestOpenCarriesTheLinkMode(t *testing.T) {
	c, base := boxVisitor(t, ModeUploadOnly, nil)
	_, body := request(t, c, http.MethodGet, base+"/api/s/"+boxToken, "", nil)
	var link Link
	if err := json.Unmarshal([]byte(body), &link); err != nil {
		t.Fatal(err)
	}
	if link.Mode != ModeUploadOnly || !strings.Contains(body, `"mode":"upload_only"`) || link.Target.ID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("open => %+v %s", link, body)
	}
}
