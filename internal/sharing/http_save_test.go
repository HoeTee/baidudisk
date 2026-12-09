package sharing

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
)

// Regression pin: "save to my drive" needs two credentials at once. A signed-in
// session without a ring seat, or a ring seat without a session, must each be
// refused before the save function runs, so neither half alone can copy a link's
// item into an account.

const (
	saveToken   = "save-fixture-link-token"
	saveSession = "33333333-3333-4333-8333-333333333333"
	saveKey     = "44444444-4444-4444-8444-444444444444"
	saveTarget  = "55555555-5555-4555-8555-555555555555"
	saveBody    = `{"target_folder_id":"` + saveTarget + `","item_ids":[]}`
)

type saveStore struct{ mode string }

func (saveStore) Owner(context.Context, contract.Principal, OwnerRequest) (any, error) {
	return nil, ErrDenied
}

func (saveStore) Open(_ context.Context, token string, _ Visit, _ *string) (Link, string, time.Time, error) {
	if token != saveToken {
		return Link{}, "", time.Time{}, ErrMissing
	}
	return Link{Target: Target{ID: "11111111-1111-4111-8111-111111111111", Kind: "file"},
		ID: "22222222-2222-4222-8222-222222222222", Name: "报告.pdf", Mode: ModeDownload,
	}, saveSession, time.Now().Add(time.Hour), nil
}

// saveAuth stands in for the composition's session check: a session cookie
// admits the caller, a cross-site request or a missing CSRF token is refused.
func saveAuth(r *http.Request, _ bool) (contract.Principal, error) {
	if _, err := r.Cookie("oxicloud_session"); err != nil {
		return contract.Principal{}, download.ErrUnauthenticated
	}
	if r.Header.Get("X-CSRF-Token") == "" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return contract.Principal{}, download.ErrForbidden
	}
	return contract.Principal{UserID: "account", Kind: contract.InternalUser}, nil
}

type saveCall struct {
	session, token, key, target string
	ids                         []string
}

func saveServer(t *testing.T, save SaveShare) (*http.Client, string) {
	t.Helper()
	browser, err := NewBrowser(saveStore{}, sha256.Sum256([]byte("save fixture")), false)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	browser.RegisterPublic(mux, nil)
	browser.RegisterPublicSave(mux, saveAuth, save)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	// Open the link once so the client holds the ring seat the save reads.
	if status, body := request(t, c, http.MethodGet, server.URL+"/api/s/"+saveToken, "", nil); status != http.StatusOK {
		t.Fatalf("open => %d %s", status, body)
	}
	return c, server.URL
}

func saveRequest(t *testing.T, c *http.Client, base, body string, key []string, headers map[string]string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, base+"/api/s/"+saveToken+"/save", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+r.Host)
	r.Header.Set("X-CSRF-Token", "fixture-csrf")
	for name, value := range headers {
		r.Header.Set(name, value)
	}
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

func signIn(t *testing.T, c *http.Client, base string) {
	t.Helper()
	origin, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	c.Jar.SetCookies(origin, []*http.Cookie{{Name: "oxicloud_session", Value: "fixture"}})
}

func TestSaveEndpointNeedsBothASessionAndARingSeat(t *testing.T) {
	var got saveCall
	save := func(_ context.Context, _ contract.Principal, visit Visit, token, key string, input SaveInput) (SaveResult, bool, error) {
		got = saveCall{visit.SessionIDs[0], token, key, input.TargetFolderID, input.ItemIDs}
		return SaveResult{TargetFolderID: input.TargetFolderID, TargetDriveID: "drive", SavedCount: 1,
			Items: []SavedItem{{ID: "copied", Name: "报告 (2).pdf", Type: "file"}}}, true, nil
	}
	c, base := saveServer(t, save)
	endpoint := func(body string, key []string, headers map[string]string) (int, string) {
		return saveRequest(t, c, base, body, key, headers)
	}

	// A ring seat alone is not an account: the session check runs first.
	if status, _ := endpoint(saveBody, []string{saveKey}, nil); status != http.StatusUnauthorized {
		t.Fatalf("no session => %d, expected 401", status)
	}
	signIn(t, c, base)
	// A session with a bad CSRF token or a cross-site request is refused
	// before the ring is read.
	if status, _ := endpoint(saveBody, []string{saveKey}, map[string]string{"X-CSRF-Token": ""}); status != http.StatusForbidden {
		t.Fatalf("no csrf => %d, expected 403", status)
	}
	if status, _ := endpoint(saveBody, []string{saveKey}, map[string]string{"Sec-Fetch-Site": "cross-site"}); status != http.StatusForbidden {
		t.Fatalf("cross-site => %d, expected 403", status)
	}
	// A session alone does not prove the link was opened in this browser.
	stranger, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	anonymous := &http.Client{Jar: stranger, Timeout: 10 * time.Second}
	signIn(t, anonymous, base)
	if status, _ := saveRequest(t, anonymous, base, saveBody, []string{saveKey}, nil); status != http.StatusNotFound {
		t.Fatalf("no ring seat => %d, expected 404", status)
	}
	if got.key != "" {
		t.Fatalf("a refused request reached the save: %+v", got)
	}

	status, body := endpoint(saveBody, []string{saveKey}, nil)
	if status != http.StatusCreated || !strings.Contains(body, `"saved_count":1`) || !strings.Contains(body, `"name":"报告 (2).pdf"`) {
		t.Fatalf("save => %d %s", status, body)
	}
	if got.session != saveSession || got.token != saveToken || got.key != saveKey || got.target != saveTarget {
		t.Fatalf("save received %+v", got)
	}
	// A replay of the same key renders as 200, like the ordinary upload route.
	replay := func(context.Context, contract.Principal, Visit, string, string, SaveInput) (SaveResult, bool, error) {
		return SaveResult{SavedCount: 1, Items: []SavedItem{}}, false, nil
	}
	c, base = saveServer(t, replay)
	signIn(t, c, base)
	if status, _ := saveRequest(t, c, base, saveBody, []string{saveKey}, nil); status != http.StatusOK {
		t.Fatalf("replay => %d, expected 200", status)
	}
}

func TestSaveEndpointRefusesMalformedRequests(t *testing.T) {
	var reached int
	save := func(context.Context, contract.Principal, Visit, string, string, SaveInput) (SaveResult, bool, error) {
		reached++
		return SaveResult{}, false, nil
	}
	c, base := saveServer(t, save)
	signIn(t, c, base)
	endpoint := func(body string, key []string) (int, string) {
		return saveRequest(t, c, base, body, key, nil)
	}
	for name, body := range map[string]string{
		"unknown field":  strings.Replace(saveBody, `"item_ids"`, `"folder_id":"`+saveTarget+`","item_ids"`, 1),
		"no destination": `{"item_ids":[]}`,
		"not json":       `target_folder_id=` + saveTarget,
	} {
		if status, _ := endpoint(body, []string{saveKey}); status != http.StatusBadRequest {
			t.Fatalf("%s => %d, expected 400", name, status)
		}
	}
	for name, key := range map[string][]string{"no key": nil, "two keys": {saveKey, saveKey}, "bad key": {"not-a-key"}} {
		if status, _ := endpoint(saveBody, key); status != http.StatusBadRequest {
			t.Fatalf("%s => %d, expected 400", name, status)
		}
	}
	if reached != 0 {
		t.Fatalf("%d refused requests reached the save", reached)
	}
	// The body reaches the save as it was written, selection included.
	var got SaveInput
	recorder := func(_ context.Context, _ contract.Principal, _ Visit, _, _ string, input SaveInput) (SaveResult, bool, error) {
		got = input
		return SaveResult{Items: []SavedItem{}}, true, nil
	}
	c, base = saveServer(t, recorder)
	signIn(t, c, base)
	selection := `{"target_folder_id":"` + saveTarget + `","item_ids":["66666666-6666-4666-8666-666666666666","77777777-7777-4777-8777-777777777777"]}`
	if status, _ := saveRequest(t, c, base, selection, []string{saveKey}, nil); status != http.StatusCreated {
		t.Fatalf("selection => %d", status)
	}
	raw, _ := json.Marshal(got)
	if string(raw) != `{"target_folder_id":"`+saveTarget+`","item_ids":["66666666-6666-4666-8666-666666666666","77777777-7777-4777-8777-777777777777"]}` {
		t.Fatalf("selection reached the save as %s", raw)
	}
}

func TestSaveEndpointRendersSaveRefusals(t *testing.T) {
	for name, refusal := range map[string]struct {
		err    error
		status int
		body   string
	}{
		"collection box":  {ErrDenied, http.StatusForbidden, `"error_type":"forbidden"`},
		"expired":         {ErrExpired, http.StatusGone, `"error_type":"Expired"`},
		"quota":           {ErrQuota, http.StatusInsufficientStorage, `"error_type":"quota_exceeded"`},
		"too large":       {ErrLimit, http.StatusUnprocessableEntity, `"error_type":"limit_exceeded"`},
		"other selection": {ErrSaveConflict, http.StatusConflict, `"error_type":"idempotency_conflict"`},
		"inside itself":   {ErrCycle, http.StatusConflict, `"error_type":"folder_contains_itself"`},
		"session ended":   {download.ErrUnauthenticated, http.StatusUnauthorized, `"error_type":"unauthenticated"`},
		"destination":     {ErrMissing, http.StatusNotFound, `"error_type":"not_found"`},
	} {
		save := func(context.Context, contract.Principal, Visit, string, string, SaveInput) (SaveResult, bool, error) {
			return SaveResult{}, false, refusal.err
		}
		c, base := saveServer(t, save)
		signIn(t, c, base)
		status, body := saveRequest(t, c, base, saveBody, []string{saveKey}, nil)
		if status != refusal.status || !strings.Contains(body, refusal.body) {
			t.Fatalf("%s => %d %s, want %d and %s", name, status, body, refusal.status, refusal.body)
		}
	}
	// Without a ring seat the endpoint reveals nothing about the token.
	save := func(context.Context, contract.Principal, Visit, string, string, SaveInput) (SaveResult, bool, error) {
		return SaveResult{}, false, nil
	}
	browser, err := NewBrowser(saveStore{}, sha256.Sum256([]byte("save fixture")), false)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	browser.RegisterPublicSave(mux, saveAuth, save)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	stranger, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Jar: stranger, Timeout: 10 * time.Second}
	signIn(t, c, server.URL)
	if status, _ := saveRequest(t, c, server.URL, saveBody, []string{saveKey}, nil); status != http.StatusNotFound {
		t.Fatalf("stranger => %d, expected 404", status)
	}
}
