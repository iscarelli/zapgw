package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// --- T-275: `zapgw instance copy-profile` ---------------------------------------
//
// After a number swap (T-274) the new number is born with an empty business
// profile. These tests drive the command against a fake Graph API and a fake
// picture host; synthetic ids only.

type graphCall struct {
	method string
	path   string
	auth   string
	body   map[string]any
}

type profileFake struct {
	mu    sync.Mutex
	calls []graphCall
}

func (f *profileFake) snapshot() []graphCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]graphCall(nil), f.calls...)
}

// callTo returns the calls matching method + path.
func (f *profileFake) callsTo(method, path string) []graphCall {
	var out []graphCall
	for _, c := range f.snapshot() {
		if c.method == method && c.path == path {
			out = append(out, c)
		}
	}
	return out
}

// startProfileGraph fakes the Graph API. `originProfile` is the JSON object
// served as the origin's profile item.
func startProfileGraph(t *testing.T, originProfile string) (*httptest.Server, *profileFake) {
	t.Helper()
	fake := &profileFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		fake.mu.Lock()
		fake.calls = append(fake.calls, graphCall{r.Method, r.URL.Path, r.Header.Get("Authorization"), body})
		fake.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/PNID_OLD/whatsapp_business_profile"):
			_, _ = w.Write([]byte(`{"data":[` + originProfile + `]}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/app"):
			_, _ = w.Write([]byte(`{"id":"APP1"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/APP1/uploads"):
			_, _ = w.Write([]byte(`{"id":"upload:SESSION?sig=SIG"}`))
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/upload:SESSION"):
			_, _ = w.Write([]byte(`{"h":"HANDLE-1"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/whatsapp_business_profile"):
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"unexpected","code":100}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, fake
}

// startPictureHost serves a tiny PNG over TLS and points the command's
// picture client at it (strict verification: the client trusts the test
// server's certificate, nothing is turned off).
func startPictureHost(t *testing.T, status int) *httptest.Server {
	t.Helper()
	pic := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfake-png-bytes"))
	}))
	t.Cleanup(pic.Close)
	old := profilePictureClient
	profilePictureClient = newPictureClient(pic.Client().Transport)
	t.Cleanup(func() { profilePictureClient = old })
	return pic
}

func copyProfileEnv(t *testing.T, graphURL string) map[string]string {
	t.Helper()
	vars := provisionedForRotation(t, "lojinha")
	vars["ZAPGW_GRAPH_BASE"] = graphURL
	return vars
}

func TestCopyProfileCopiesTheFilledFieldsAndThePicture(t *testing.T) {
	pic := startPictureHost(t, http.StatusOK)
	graph, fake := startProfileGraph(t,
		`{"about":"Open daily","description":"The synthetic shop","profile_picture_url":"`+pic.URL+`/p.png"}`)
	vars := copyProfileEnv(t, graph.URL)

	var out bytes.Buffer
	err := dispatch([]string{"instance", "copy-profile", "--slug", "lojinha", "--from-phone-number-id", "PNID_OLD"},
		&out, fakeEnvironment(vars))
	if err != nil {
		t.Fatalf("dispatch: %v\n%s", err, out.String())
	}

	writes := fake.callsTo(http.MethodPost, "/PNID1/whatsapp_business_profile")
	if len(writes) != 1 {
		t.Fatalf("profile writes on the destination = %d, want 1", len(writes))
	}
	body := writes[0].body
	if body["about"] != "Open daily" || body["description"] != "The synthetic shop" || body["profile_picture_handle"] != "HANDLE-1" {
		t.Errorf("write body = %v, want about+description+profile_picture_handle", body)
	}
	for _, absent := range []string{"address", "email", "websites", "vertical"} {
		if _, has := body[absent]; has {
			t.Errorf("the write carried %q, which was empty at the origin (would erase it)", absent)
		}
	}
	if len(fake.callsTo(http.MethodGet, "/PNID_OLD/whatsapp_business_profile")) != 1 {
		t.Error("the origin profile was not read exactly once")
	}
	if writes[0].auth != "Bearer "+oldSend {
		t.Errorf("destination write used the wrong credential")
	}
	text := out.String()
	for _, want := range []string{"about", "description", "address", "email"} {
		if !strings.Contains(text, want) {
			t.Errorf("the output does not name %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, oldSend) {
		t.Errorf("the send token leaked into the output:\n%s", text)
	}
}

func TestCopyProfilePictureFailureKeepsTheTextsAndFails(t *testing.T) {
	pic := startPictureHost(t, http.StatusNotFound)
	graph, fake := startProfileGraph(t,
		`{"about":"Open daily","profile_picture_url":"`+pic.URL+`/gone.png"}`)
	vars := copyProfileEnv(t, graph.URL)

	var out bytes.Buffer
	err := dispatch([]string{"instance", "copy-profile", "--slug", "lojinha", "--from-phone-number-id", "PNID_OLD"},
		&out, fakeEnvironment(vars))
	if err == nil {
		t.Fatalf("a failed picture was reported as success:\n%s", out.String())
	}
	writes := fake.callsTo(http.MethodPost, "/PNID1/whatsapp_business_profile")
	if len(writes) != 1 || writes[0].body["about"] != "Open daily" {
		t.Fatalf("the texts were not written: %+v", writes)
	}
	if _, has := writes[0].body["profile_picture_handle"]; has {
		t.Error("a handle was sent although the picture failed")
	}
	if !strings.Contains(strings.ToLower(out.String()+err.Error()), "picture") {
		t.Errorf("the output does not say the picture failed:\n%s\n%v", out.String(), err)
	}
}

func TestCopyProfileFromTheRecordedNumberFailsWithoutTouchingTheNetwork(t *testing.T) {
	graph, fake := startProfileGraph(t, `{"about":"x"}`)
	vars := copyProfileEnv(t, graph.URL)

	var out bytes.Buffer
	err := dispatch([]string{"instance", "copy-profile", "--slug", "lojinha", "--from-phone-number-id", "PNID1"},
		&out, fakeEnvironment(vars))
	if err == nil {
		t.Fatal("copying a number onto itself was accepted")
	}
	if got := len(fake.snapshot()); got != 0 {
		t.Errorf("calls to the Graph API = %d, want 0", got)
	}
}

func TestCopyProfileRefusesAnInstagramInstanceWithoutTouchingTheNetwork(t *testing.T) {
	graph, fake := startProfileGraph(t, `{"about":"x"}`)
	vars := instagramProvisionedForRotation(t, "insta-loja", "IGID_SINTETICO")
	vars["ZAPGW_GRAPH_BASE"] = graph.URL

	var out bytes.Buffer
	err := dispatch([]string{"instance", "copy-profile", "--slug", "insta-loja", "--from-phone-number-id", "PNID_OLD"},
		&out, fakeEnvironment(vars))
	if err == nil {
		t.Fatal("copy-profile was accepted on an instagram instance")
	}
	if got := len(fake.snapshot()); got != 0 {
		t.Errorf("calls to the Graph API = %d, want 0", got)
	}
}

func TestRotatePhoneNumberPrintsTheCopyProfileLineWithTheOldID(t *testing.T) {
	vars := provisionedForRotation(t, "lojinha")

	var out bytes.Buffer
	err := dispatch([]string{"instance", "rotate", "--slug", "lojinha", "--phone-number-id", "PNID2"},
		&out, fakeEnvironment(vars))
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if !strings.Contains(out.String(), "optional") {
		t.Errorf("the copy-profile step is not presented as optional:\n%s", out.String())
	}
	want := "zapgw instance copy-profile --slug lojinha --from-phone-number-id PNID1"
	if !strings.Contains(out.String(), want) {
		t.Errorf("the output does not carry %q:\n%s", want, out.String())
	}
}

// T-281: the picture URL comes from the origin's profile, which is outside
// our control. A redirect from https to plain http would send the download
// (and the request) in clear, so it must fail and download nothing.
func TestCopyProfileRefusesAPictureRedirectToPlainHTTP(t *testing.T) {
	var reached atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfake-png-bytes"))
	}))
	defer plain.Close()
	pic := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/p.png", http.StatusFound)
	}))
	defer pic.Close()
	old := profilePictureClient
	profilePictureClient = newPictureClient(pic.Client().Transport)
	t.Cleanup(func() { profilePictureClient = old })

	graph, fake := startProfileGraph(t,
		`{"about":"Open daily","profile_picture_url":"`+pic.URL+`/p.png"}`)
	vars := copyProfileEnv(t, graph.URL)

	var out bytes.Buffer
	err := dispatch([]string{"instance", "copy-profile", "--slug", "lojinha", "--from-phone-number-id", "PNID_OLD"},
		&out, fakeEnvironment(vars))
	if err == nil {
		t.Fatalf("copy-profile succeeded although the picture redirected to plain http\n%s", out.String())
	}
	if n := reached.Load(); n != 0 {
		t.Fatalf("the plain-http host received %d request(s), want 0", n)
	}
	if len(fake.callsTo(http.MethodPost, "/APP1/uploads")) != 0 {
		t.Error("an upload session was opened for a picture that was never downloaded")
	}
}

func TestPictureClientHasATimeoutAndBoundsRedirects(t *testing.T) {
	c := newPictureClient(nil)
	if c.Timeout != 60*time.Second {
		t.Errorf("Timeout = %s, want 60s", c.Timeout)
	}
	https, _ := http.NewRequest(http.MethodGet, "https://example.test/p.png", nil)
	if err := c.CheckRedirect(https, make([]*http.Request, 3)); err != nil {
		t.Errorf("the third hop over https was refused: %v", err)
	}
	if err := c.CheckRedirect(https, make([]*http.Request, 4)); err == nil {
		t.Error("a fourth hop was allowed, want at most 3")
	}
}
