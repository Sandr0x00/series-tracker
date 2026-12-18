package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/sessions"
)

// ---------- fake providers ----------

type fakeProvider struct {
	mu         sync.Mutex
	kind       string
	items      map[string]Hit
	errs       map[string]error
	searchHits []Hit
	searchErr  error
	lookupErr  error
	lookups    int
}

func newFake(kind, source string, titles map[string]string) *fakeProvider {
	f := &fakeProvider{kind: kind, items: map[string]Hit{}, errs: map[string]error{}}
	for id, title := range titles {
		f.items[id] = Hit{Kind: kind, ExternalID: id, Title: title, Year: 2000, Source: source}
	}
	return f
}

func (f *fakeProvider) Search(_ context.Context, _ string) ([]Hit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.searchHits, f.searchErr
}

func (f *fakeProvider) Lookup(_ context.Context, id string) (Hit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if f.lookupErr != nil {
		return Hit{}, f.lookupErr
	}
	if err := f.errs[id]; err != nil {
		return Hit{}, err
	}
	h, ok := f.items[id]
	if !ok {
		return Hit{}, errNotFound
	}
	return h, nil
}

func (f *fakeProvider) lookupCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookups
}

// ---------- test harness ----------

type testEnv struct {
	srv    *httptest.Server
	server *server
	series *fakeProvider
	manga  *fakeProvider
}

// newTestEnv runs the real route table (minus the secure middleware, whose
// AllowedHosts would reject localhost) against a fresh SQLite DB in a
// per-test tempdir. cwd is switched there so data/ paths stay out of the repo.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	dir := t.TempDir()
	prevDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("data/img/manga", 0o755); err != nil {
		t.Fatal(err)
	}

	// Session cookies are Secure unless DEV; httptest speaks plain http.
	prevDEV := DEV
	DEV = true

	db, err := initStorage(dbPath)
	if err != nil {
		t.Fatalf("initStorage: %v", err)
	}

	e := &testEnv{
		series: newFake(kindSeries, sourceOMDB, map[string]string{
			"tt0000001":  "Alpha Show",
			"tt0000002":  "Alpha Two",
			"tt0000003":  "Zeta",
			"tt7654321":  "Red Show",
			"tt12345678": "Eight Digit Show",
			"tt0000100":  "100% Pure",
			"tt0000101":  "1000 Pure",
			"tt0000110":  "A_B",
			"tt0000111":  "AxB",
			"tt0000200":  "Shared Name",
		}),
		manga: newFake(kindManga, sourceAniList, map[string]string{
			"30002": "Berserk",
			"200":   "Shared Name",
		}),
	}
	e.manga.errs["99"] = errNoEnglishTitle

	e.server = &server{
		db:            db,
		sessions:      sessions.NewCookieStore([]byte("test-cookie-key-not-a-secret!")),
		providers:     map[string]Provider{kindSeries: e.series, kindManga: e.manga},
		allowRegister: true,
		authLimit:     newRateLimiter(1000, time.Minute),
	}
	e.srv = httptest.NewServer(e.server.routes())

	t.Cleanup(func() {
		e.srv.Close()
		db.Close()
		DEV = prevDEV
		os.Chdir(prevDir)
	})
	return e
}

type client struct {
	t    *testing.T
	base string
	http *http.Client
}

func (e *testEnv) anon(t *testing.T) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: e.srv.URL, http: &http.Client{Jar: jar}}
}

// user registers name (which logs the client in) and returns that client.
func (e *testEnv) user(t *testing.T, name string) *client {
	t.Helper()
	c := e.anon(t)
	if code, body := c.do("POST", "/register", `{"username":"`+name+`","password":"pw-`+name+`"}`); code != http.StatusOK {
		t.Fatalf("register %s: want 200, got %d: %s", name, code, body)
	}
	return c
}

func (c *client) do(method, path, body string) (int, string) {
	c.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (c *client) mustDo(method, path, body string, want int) string {
	c.t.Helper()
	code, out := c.do(method, path, body)
	if code != want {
		c.t.Fatalf("%s %s: want %d, got %d: %s", method, path, want, code, out)
	}
	return out
}

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return v
}

func (e *testEnv) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.server.db.Get(&n, query, args...); err != nil {
		t.Fatal(err)
	}
	return n
}

func strp(s string) *string { return &s }

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// ---------- auth ----------

func TestAuthRequiredWithoutSession(t *testing.T) {
	e := newTestEnv(t)
	c := e.anon(t)
	for _, p := range []string{"/api/series", "/api/manga", "/api/search?kind=series&q=al"} {
		if code, _ := c.do("GET", p, ""); code != http.StatusUnauthorized {
			t.Errorf("GET %s without session: want 401, got %d", p, code)
		}
	}
}

func TestLoginLogout(t *testing.T) {
	e := newTestEnv(t)
	e.user(t, "alice")

	c := e.anon(t)
	if code, _ := c.do("POST", "/login", `{"username":"alice","password":"wrong"}`); code != http.StatusUnauthorized {
		t.Errorf("wrong password: want 401, got %d", code)
	}
	if code, _ := c.do("POST", "/login", `{"username":"nobody","password":"x"}`); code != http.StatusUnauthorized {
		t.Errorf("unknown user: want 401, got %d", code)
	}
	if code, _ := c.do("POST", "/login", `not json`); code != http.StatusBadRequest {
		t.Errorf("bad body: want 400, got %d", code)
	}

	c.mustDo("POST", "/login", `{"username":"alice","password":"pw-alice"}`, http.StatusOK)
	c.mustDo("GET", "/api/series", "", http.StatusOK)
	c.mustDo("POST", "/logout", "", http.StatusNoContent)
	if code, _ := c.do("GET", "/api/series", ""); code != http.StatusUnauthorized {
		t.Errorf("after logout: want 401, got %d", code)
	}
}

func TestRegister(t *testing.T) {
	e := newTestEnv(t)
	e.user(t, "frank")
	c := e.anon(t)

	code, body := c.do("POST", "/register", `{"username":"frank","password":"other"}`)
	if code != http.StatusBadRequest || !strings.Contains(body, "User frank already exists") {
		t.Errorf("duplicate: want 400 + message, got %d: %s", code, body)
	}
	if strings.Contains(body, "$2a$") {
		t.Errorf("response leaks the bcrypt hash: %s", body)
	}

	for _, b := range []string{
		`{"username":"","password":"x"}`,
		`{"username":"x","password":""}`,
		`{"username":"` + strings.Repeat("a", 65) + `","password":"x"}`,
		`{"username":"x","password":"` + strings.Repeat("a", 73) + `"}`,
	} {
		if code, _ := c.do("POST", "/register", b); code != http.StatusBadRequest {
			t.Errorf("register %s: want 400, got %d", b, code)
		}
	}

	e.server.allowRegister = false
	if code, _ := c.do("POST", "/register", `{"username":"new","password":"x"}`); code != http.StatusForbidden {
		t.Errorf("registration disabled: want 403, got %d", code)
	}
}

func TestAuthRateLimit(t *testing.T) {
	e := newTestEnv(t)
	e.server.authLimit = newRateLimiter(3, time.Minute)
	c := e.anon(t)
	for i := 0; i < 3; i++ {
		c.do("POST", "/login", `{"username":"x","password":"y"}`)
	}
	if code, _ := c.do("POST", "/login", `{"username":"x","password":"y"}`); code != http.StatusTooManyRequests {
		t.Errorf("4th attempt: want 429, got %d", code)
	}
}

func TestCookieKey(t *testing.T) {
	t.Setenv("COOKIEKEY", "configured-key")
	if got := string(cookieKey()); got != "configured-key" {
		t.Errorf("want configured key, got %q", got)
	}

	t.Setenv("COOKIEKEY", "")
	a, b := cookieKey(), cookieKey()
	if len(a) != 64 {
		t.Errorf("random key: want 64 bytes, got %d", len(a))
	}
	if bytes.Equal(a, b) {
		t.Error("random keys should differ between calls")
	}
}

// ---------- series / manga entries ----------

func TestSeriesRoundtrip(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "alice")

	if got := c.mustDo("GET", "/api/series", "", http.StatusOK); strings.TrimSpace(got) != "[]" {
		t.Errorf("empty list: want [], got %s", got)
	}

	// Title from the client is ignored; it comes from the source.
	list := decode[[]seriesOut](t, c.mustDo("POST", "/api/series",
		`{"ImdbID":"tt0000001","Title":"Hacked","Status":"S01E02"}`, http.StatusOK))
	if len(list) != 1 || list[0].Title != "Alpha Show" || deref(list[0].Status) != "S01E02" || list[0].State != stateActive {
		t.Fatalf("after create: %+v", list)
	}

	list = decode[[]seriesOut](t, c.mustDo("POST", "/api/series",
		`{"ImdbID":"tt0000001","Title":"Hacked again","Status":"S01E03"}`, http.StatusOK))
	if len(list) != 1 || list[0].Title != "Alpha Show" || deref(list[0].Status) != "S01E03" {
		t.Fatalf("after update: %+v", list)
	}
	if n := e.series.lookupCount(); n != 1 {
		t.Errorf("update must not look up again: %d lookups", n)
	}

	// The old frontend sends lowercase imdbID; JSON keys match case-insensitively.
	c.mustDo("POST", "/api/series", `{"imdbID":"tt12345678","Status":"E00001"}`, http.StatusOK)

	list = decode[[]seriesOut](t, c.mustDo("GET", "/api/series", "", http.StatusOK))
	if len(list) != 2 {
		t.Errorf("want 2 entries: %+v", list)
	}

	b64 := c.mustDo("GET", "/api/series?b64", "", http.StatusOK)
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(decode[[]seriesOut](t, string(raw))) != 2 {
		t.Errorf("b64 export: %v %s", err, raw)
	}
}

func TestStatusAndStateValidation(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "bob")

	cases := []struct {
		path, body string
		ok         bool
	}{
		{"/api/series", `{"ImdbID":"tt0000001","Status":"S01E01"}`, true},
		{"/api/series", `{"ImdbID":"tt0000001","Status":"E00001"}`, true},
		{"/api/series", `{"ImdbID":"tt0000001","Status":null}`, true},
		{"/api/series", `{"ImdbID":"tt0000001","Status":""}`, true},
		{"/api/series", `{"ImdbID":"tt0000001","Status":"S01E01","State":"dropped"}`, true},
		{"/api/series", `{"ImdbID":"tt0000001","Status":"SxxExx"}`, false},
		{"/api/series", `{"ImdbID":"tt0000001","Status":"Exxxxx"}`, false},
		{"/api/series", `{"ImdbID":"tt0000001","Status":"C00001"}`, false},
		{"/api/series", `{"ImdbID":"tt0000001","Status":"S1E1"}`, false},
		{"/api/series", `{"ImdbID":"tt0000001","State":"paused"}`, false},
		{"/api/series", `{"ImdbID":"tt123456","Status":"S01E01"}`, false},
		{"/api/series", `{"ImdbID":"tt123456789","Status":"S01E01"}`, false},
		{"/api/series", `{"ImdbID":"../../x","Status":"S01E01"}`, false},
		{"/api/series", `not json`, false},
		{"/api/manga", `{"AniListID":"30002","Status":"C00012"}`, true},
		{"/api/manga", `{"AniListID":"30002","Status":null}`, true},
		{"/api/manga", `{"AniListID":"30002","Status":"Cxxxxx"}`, false},
		{"/api/manga", `{"AniListID":"30002","Status":"C12"}`, false},
		{"/api/manga", `{"AniListID":"30002","Status":"C123456"}`, false},
		{"/api/manga", `{"AniListID":"30002","Status":"E00012"}`, false},
		{"/api/manga", `{"AniListID":"30002","Status":"V01C00012"}`, false},
		{"/api/manga", `{"AniListID":"030002","Status":"C00012"}`, false},
		{"/api/manga", `{"ImdbID":"tt0000001","Status":"C00012"}`, false},
	}
	for _, tc := range cases {
		code, body := c.do("POST", tc.path, tc.body)
		if tc.ok && code != http.StatusOK {
			t.Errorf("POST %s %s: want 200, got %d: %s", tc.path, tc.body, code, body)
		}
		if !tc.ok && code != http.StatusBadRequest {
			t.Errorf("POST %s %s: want 400, got %d: %s", tc.path, tc.body, code, body)
		}
	}
}

func TestFinishAndDropKeepStatus(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "carol")
	for _, state := range []string{stateFinished, stateDropped, stateActive} {
		list := decode[[]seriesOut](t, c.mustDo("POST", "/api/series",
			`{"ImdbID":"tt0000001","Status":"S02E03","State":"`+state+`"}`, http.StatusOK))
		if list[0].State != state || deref(list[0].Status) != "S02E03" {
			t.Errorf("state %s: %+v", state, list[0])
		}
	}
}

func TestMangaRoundtrip(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "dave")

	list := decode[[]mangaOut](t, c.mustDo("POST", "/api/manga", `{"AniListID":"30002","Status":"C00012"}`, http.StatusOK))
	if len(list) != 1 || list[0].AniListID != "30002" || list[0].Title != "Berserk" || deref(list[0].Status) != "C00012" {
		t.Fatalf("manga list: %+v", list)
	}
	if !strings.Contains(c.mustDo("GET", "/api/manga", "", http.StatusOK), `"AniListID":"30002"`) {
		t.Error("GET /api/manga should use the AniListID key")
	}
	if got := c.mustDo("GET", "/api/series", "", http.StatusOK); strings.TrimSpace(got) != "[]" {
		t.Errorf("manga must not show up in series: %s", got)
	}

	if code, body := c.do("POST", "/api/manga", `{"AniListID":"99","Status":"C00001"}`); code != http.StatusUnprocessableEntity {
		t.Errorf("no English title: want 422, got %d: %s", code, body)
	}
}

func TestAddLookupFailureWritesNothing(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "erin")

	if code, _ := c.do("POST", "/api/series", `{"ImdbID":"tt9999999","Status":"S01E01"}`); code != http.StatusUnprocessableEntity {
		t.Errorf("unknown at source: want 422, got %d", code)
	}
	e.series.lookupErr = errors.New("upstream down")
	if code, _ := c.do("POST", "/api/series", `{"ImdbID":"tt0000001","Status":"S01E01"}`); code != http.StatusBadGateway {
		t.Errorf("source failure: want 502, got %d", code)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM media"); n != 0 {
		t.Errorf("media rows: want 0, got %d", n)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM user_media"); n != 0 {
		t.Errorf("user_media rows: want 0, got %d", n)
	}
}

func TestSharedCatalogIndependentProgress(t *testing.T) {
	e := newTestEnv(t)
	a, b := e.user(t, "ann"), e.user(t, "ben")

	a.mustDo("POST", "/api/series", `{"ImdbID":"tt0000001","Status":"S01E01"}`, http.StatusOK)
	b.mustDo("POST", "/api/series", `{"ImdbID":"tt0000001","Status":"S03E07","State":"finished"}`, http.StatusOK)

	if n := e.count(t, "SELECT COUNT(*) FROM media"); n != 1 {
		t.Errorf("want one shared media row, got %d", n)
	}
	if n := e.series.lookupCount(); n != 1 {
		t.Errorf("second user must reuse the catalog row: %d lookups", n)
	}
	la := decode[[]seriesOut](t, a.mustDo("GET", "/api/series", "", http.StatusOK))
	lb := decode[[]seriesOut](t, b.mustDo("GET", "/api/series", "", http.StatusOK))
	if deref(la[0].Status) != "S01E01" || la[0].State != stateActive || deref(lb[0].Status) != "S03E07" || lb[0].State != stateFinished {
		t.Errorf("progress not independent: a=%+v b=%+v", la, lb)
	}
}

func TestDelete(t *testing.T) {
	e := newTestEnv(t)
	a, b := e.user(t, "ann"), e.user(t, "ben")
	a.mustDo("POST", "/api/series", `{"ImdbID":"tt0000001","Status":"S01E01"}`, http.StatusOK)
	b.mustDo("POST", "/api/series", `{"ImdbID":"tt0000001","Status":"S01E05"}`, http.StatusOK)

	a.mustDo("DELETE", "/api/series/tt0000001", "", http.StatusNoContent)
	if got := a.mustDo("GET", "/api/series", "", http.StatusOK); strings.TrimSpace(got) != "[]" {
		t.Errorf("a's list after delete: %s", got)
	}
	if lb := decode[[]seriesOut](t, b.mustDo("GET", "/api/series", "", http.StatusOK)); len(lb) != 1 {
		t.Errorf("b's entry must survive: %+v", lb)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM media"); n != 1 {
		t.Errorf("catalog row must stay, got %d rows", n)
	}

	a.mustDo("DELETE", "/api/series/tt0000001", "", http.StatusNotFound)
	a.mustDo("DELETE", "/api/series/tt1", "", http.StatusBadRequest)
	a.mustDo("DELETE", "/api/manga/tt0000001", "", http.StatusBadRequest)

	// Re-adding comes straight from the catalog.
	before := e.series.lookupCount()
	a.mustDo("POST", "/api/series", `{"ImdbID":"tt0000001","Status":"S01E01"}`, http.StatusOK)
	if e.series.lookupCount() != before {
		t.Error("re-adding a known title must not call the source")
	}
}

// ---------- search ----------

func TestSearchLocalFirstAndDedup(t *testing.T) {
	e := newTestEnv(t)
	a, b := e.user(t, "ann"), e.user(t, "ben")
	a.mustDo("POST", "/api/series", `{"ImdbID":"tt0000001","Status":"S01E01"}`, http.StatusOK)
	a.mustDo("POST", "/api/series", `{"ImdbID":"tt0000003","Status":"S01E01"}`, http.StatusOK)

	e.series.searchHits = []Hit{
		{Kind: kindSeries, ExternalID: "tt0000001", Title: "Alpha Show", Source: sourceOMDB},
		{Kind: kindSeries, ExternalID: "tt0000002", Title: "Alpha Two", Source: sourceOMDB},
		{Kind: kindSeries, ExternalID: "tt0000003", Title: "Zeta", Source: sourceOMDB},
	}

	res := decode[SearchResult](t, a.mustDo("GET", "/api/search?kind=series&q=alpha", "", http.StatusOK))
	if len(res.Hits) != 3 {
		t.Fatalf("want 3 hits, got %+v", res.Hits)
	}
	h0, h1, h2 := res.Hits[0], res.Hits[1], res.Hits[2]
	if h0.ExternalID != "tt0000001" || h0.Source != sourceLocal || !h0.Following || h0.CoverURL != "/img/tt0000001.jpg" {
		t.Errorf("first hit should be the local, followed one: %+v", h0)
	}
	if h1.ExternalID != "tt0000002" || h1.Source != sourceOMDB || h1.Following {
		t.Errorf("second hit: %+v", h1)
	}
	// Followed but not a local title match: still flagged.
	if h2.ExternalID != "tt0000003" || !h2.Following {
		t.Errorf("third hit: %+v", h2)
	}

	res = decode[SearchResult](t, b.mustDo("GET", "/api/search?kind=series&q=alpha", "", http.StatusOK))
	for _, h := range res.Hits {
		if h.Following {
			t.Errorf("ben follows nothing: %+v", h)
		}
	}
}

func TestSearchRemoteErrorKeepsLocal(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "ann")
	c.mustDo("POST", "/api/series", `{"ImdbID":"tt0000001","Status":"S01E01"}`, http.StatusOK)
	e.series.searchErr = errors.New("rate limited")

	res := decode[SearchResult](t, c.mustDo("GET", "/api/search?kind=series&q=Alpha", "", http.StatusOK))
	if len(res.Hits) != 1 || res.Hits[0].Source != sourceLocal || res.RemoteError == "" {
		t.Errorf("want local hit + remoteError, got %+v", res)
	}
}

func TestSearchValidation(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "ann")
	for _, q := range []string{
		"/api/search?kind=series",
		"/api/search?kind=series&q=a",
		"/api/search?kind=series&q=%20a%20",
		"/api/search?kind=series&q=" + strings.Repeat("a", 101),
		"/api/search?kind=movies&q=alpha",
		"/api/search?q=alpha",
	} {
		if code, _ := c.do("GET", q, ""); code != http.StatusBadRequest {
			t.Errorf("GET %s: want 400, got %d", q, code)
		}
	}
}

func TestSearchLikeEscapingAndKindScope(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "ann")
	for _, id := range []string{"tt0000100", "tt0000101", "tt0000110", "tt0000111", "tt0000200"} {
		c.mustDo("POST", "/api/series", `{"ImdbID":"`+id+`"}`, http.StatusOK)
	}
	c.mustDo("POST", "/api/manga", `{"AniListID":"200"}`, http.StatusOK)

	titles := func(kind, q string) []string {
		res := decode[SearchResult](t, c.mustDo("GET", "/api/search?kind="+kind+"&q="+q, "", http.StatusOK))
		var out []string
		for _, h := range res.Hits {
			out = append(out, h.Kind+":"+h.Title)
		}
		return out
	}
	if got := titles(kindSeries, "0%25"); len(got) != 1 || got[0] != "series:100% Pure" {
		t.Errorf("%% must match literally: %v", got)
	}
	if got := titles(kindSeries, "A_B"); len(got) != 1 || got[0] != "series:A_B" {
		t.Errorf("_ must match literally: %v", got)
	}
	if got := titles(kindManga, "shared"); len(got) != 1 || got[0] != "manga:Shared Name" {
		t.Errorf("search must be scoped to the kind: %v", got)
	}
}

// ---------- upload / import ----------

func TestUploadMapsLegacyAndReplaces(t *testing.T) {
	e := newTestEnv(t)
	a, b := e.user(t, "ann"), e.user(t, "ben")
	a.mustDo("POST", "/api/series", `{"ImdbID":"tt7654321","Status":"S01E01"}`, http.StatusOK)
	b.mustDo("POST", "/api/series", `{"ImdbID":"tt0000001","Status":"S04E04"}`, http.StatusOK)

	res := decode[importResult](t, a.mustDo("POST", "/api/upload", `[
		{"ImdbID":"tt0000001","Title":"ignored","Status":"SxxExx","Modified":"2020-01-02T03:04:05+01:00"},
		{"ImdbID":"tt0000002","Status":"Exxxxx"},
		{"ImdbID":"tt0000003","Status":"S02E01"}
	]`, http.StatusOK))
	if res.Imported != 3 || res.Removed != 1 {
		t.Errorf("result: %+v", res)
	}

	got := map[string]seriesOut{}
	for _, s := range decode[[]seriesOut](t, a.mustDo("GET", "/api/series", "", http.StatusOK)) {
		got[s.ImdbID] = s
	}
	if len(got) != 3 {
		t.Fatalf("want the 3 uploaded entries only, got %+v", got)
	}
	if s := got["tt0000001"]; s.State != stateFinished || s.Status != nil || s.Title != "Alpha Show" || s.Modified != "2020-01-02T03:04:05+01:00" {
		t.Errorf("SxxExx: %+v", s)
	}
	if s := got["tt0000002"]; s.State != stateFinished || s.Status != nil {
		t.Errorf("Exxxxx: %+v", s)
	}
	if s := got["tt0000003"]; s.State != stateActive || deref(s.Status) != "S02E01" {
		t.Errorf("active: %+v", s)
	}

	// Ben shares tt0000001 with Ann; Ann's replace must not touch his entry.
	lb := decode[[]seriesOut](t, b.mustDo("GET", "/api/series", "", http.StatusOK))
	if len(lb) != 1 || deref(lb[0].Status) != "S04E04" {
		t.Errorf("ben's entries changed: %+v", lb)
	}
}

func TestUploadRejectsWithoutChanges(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "ann")
	c.mustDo("POST", "/api/series", `{"ImdbID":"tt7654321","Status":"S01E01"}`, http.StatusOK)
	before := c.mustDo("GET", "/api/series", "", http.StatusOK)

	c.mustDo("POST", "/api/upload", `[{"ImdbID":"tt0000001","Status":"S01E01"},{"ImdbID":"bad","Status":"S01E01"}]`, http.StatusBadRequest)
	c.mustDo("POST", "/api/upload", `[{"ImdbID":"tt0000001","Status":"S01E01"},{"ImdbID":"tt9999999"}]`, http.StatusUnprocessableEntity)
	c.mustDo("POST", "/api/upload?kind=books", `[]`, http.StatusBadRequest)

	if after := c.mustDo("GET", "/api/series", "", http.StatusOK); after != before {
		t.Errorf("data changed:\nbefore %s\nafter  %s", before, after)
	}
	// Validation runs before any lookup: the first upload makes none, the
	// second looks up both IDs before failing on tt9999999.
	if n := e.series.lookupCount(); n != 3 {
		t.Errorf("want 3 lookups (initial add + 2 in the second upload), got %d", n)
	}
}

func TestImportMedia(t *testing.T) {
	e := newTestEnv(t)
	e.user(t, "ann")
	uid, _, _, _ := getUser(e.server.db, "ann")
	ctx := context.Background()

	res, err := importMedia(ctx, e.server.db, e.series, uid, kindSeries, []Media{
		{ExternalID: "tt0000001", Status: strp("S01E01")},
		{ExternalID: "tt0000002", Status: strp("SxxExx")},
	})
	if err != nil || res.Imported != 2 || res.LookedUp != 2 {
		t.Fatalf("first import: %+v %v", res, err)
	}

	res, err = importMedia(ctx, e.server.db, e.series, uid, kindSeries, []Media{
		{ExternalID: "tt0000001", Status: strp("S01E02")},
	})
	if err != nil || res.Imported != 1 || res.Removed != 2 || res.LookedUp != 0 {
		t.Fatalf("second import: %+v %v", res, err)
	}

	_, err = importMedia(ctx, e.server.db, e.series, uid, kindSeries, []Media{
		{ExternalID: "tt0000003"}, {ExternalID: "tt0000001", Status: strp("bogus")},
	})
	var invalid invalidEntryError
	if !errors.As(err, &invalid) || invalid.Index != 1 {
		t.Errorf("want invalidEntryError at index 1, got %v", err)
	}

	_, err = importMedia(ctx, e.server.db, e.series, uid, kindSeries, []Media{
		{ExternalID: "tt0000003"}, {ExternalID: "tt9999999"},
	})
	var lookup lookupError
	if !errors.As(err, &lookup) || lookup.ID != "tt9999999" {
		t.Errorf("want lookupError for tt9999999, got %v", err)
	}

	list, _ := listMedia(e.server.db, uid, kindSeries)
	if len(list) != 1 || list[0].ExternalID != "tt0000001" || deref(list[0].Status) != "S01E02" {
		t.Errorf("failed imports must not change data: %+v", list)
	}
}

func TestRunImport(t *testing.T) {
	e := newTestEnv(t)
	e.user(t, "ann")
	if err := os.WriteFile("empty.json", []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runImport([]string{"--user", "nobody", "empty.json"}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("unknown user: %v", err)
	}
	if err := runImport([]string{"empty.json"}); err == nil {
		t.Error("missing --user must fail")
	}
	if err := runImport([]string{"--user", "ann", "--kind", "books", "empty.json"}); err == nil {
		t.Error("unknown kind must fail")
	}
	// An empty file needs no lookups, so this runs offline.
	if err := runImport([]string{"--user", "ann", "--kind", "manga", "empty.json"}); err != nil {
		t.Errorf("empty import: %v", err)
	}
}

// ---------- images ----------

func postImage(t *testing.T, c *client, fields map[string]string) int {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for k, v := range fields {
		w.WriteField(k, v)
	}
	w.Close()
	req, _ := http.NewRequest("POST", c.base+"/api/image", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func redJPEGDataURL(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestPostImage(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "ann")
	data := redJPEGDataURL(t)

	if code := postImage(t, c, map[string]string{"id": "tt7654321", "file": data}); code != http.StatusOK {
		t.Fatalf("series image: %d", code)
	}
	if code := postImage(t, c, map[string]string{"kind": "manga", "id": "30002", "file": data}); code != http.StatusOK {
		t.Fatalf("manga image: %d", code)
	}
	for _, p := range []string{"data/img/tt7654321.jpg", "data/img/manga/30002.jpg"} {
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			t.Errorf("%s: %v", p, err)
		}
	}

	// A non-data URL (existing poster) is a no-op.
	if code := postImage(t, c, map[string]string{"id": "tt9999999", "file": "/img/tt9999999.jpg"}); code != http.StatusOK {
		t.Errorf("url field: want 200, got %d", code)
	}
	if _, err := os.Stat("data/img/tt9999999.jpg"); !os.IsNotExist(err) {
		t.Errorf("no file should have been written: %v", err)
	}

	for _, f := range []map[string]string{
		{"id": "../../static/x", "file": data},
		{"id": "tt1234567/../../x", "file": data},
		{"id": "", "file": data},
		{"kind": "manga", "id": "tt7654321", "file": data},
		{"kind": "books", "id": "tt7654321", "file": data},
	} {
		if code := postImage(t, c, f); code != http.StatusBadRequest {
			t.Errorf("%v: want 400, got %d", f, code)
		}
	}
}

func TestCoverDownloadedOnCreate(t *testing.T) {
	e := newTestEnv(t)
	c := e.user(t, "ann")

	var pngBuf bytes.Buffer
	png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 3, 3)))
	covers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok.png" {
			w.Write(pngBuf.Bytes())
			return
		}
		http.NotFound(w, r)
	}))
	defer covers.Close()

	e.series.items["tt0000300"] = Hit{Kind: kindSeries, ExternalID: "tt0000300", Title: "With Cover", CoverURL: covers.URL + "/ok.png"}
	e.series.items["tt0000301"] = Hit{Kind: kindSeries, ExternalID: "tt0000301", Title: "Broken Cover", CoverURL: covers.URL + "/missing.png"}

	c.mustDo("POST", "/api/series", `{"ImdbID":"tt0000300"}`, http.StatusOK)
	f, err := os.Open("data/img/tt0000300.jpg")
	if err != nil {
		t.Fatalf("cover not saved: %v", err)
	}
	defer f.Close()
	if _, err := jpeg.Decode(f); err != nil {
		t.Errorf("cover is not a JPEG: %v", err)
	}

	// A failing cover download doesn't fail the add.
	c.mustDo("POST", "/api/series", `{"ImdbID":"tt0000301"}`, http.StatusOK)
	if _, err := os.Stat("data/img/tt0000301.jpg"); !os.IsNotExist(err) {
		t.Errorf("no cover expected: %v", err)
	}
}

// ---------- storage ----------

func TestInitStorageVersions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	db, err := initStorage(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = initStorage(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	db.MustExec("PRAGMA user_version = 99")
	db.Close()

	if _, err := initStorage(path); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("newer schema must be refused: %v", err)
	}
}

// ---------- real providers against recorded payloads ----------

func TestOMDBProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("apikey") != "k-secret" {
			w.Write([]byte(`{"Response":"False","Error":"Invalid API key!"}`))
			return
		}
		switch {
		case q.Get("s") == "alpha" && q.Get("type") == "series":
			w.Write([]byte(`{"Search":[
				{"Title":"Alpha Show","Year":"2011–2019","imdbID":"tt0000001","Type":"series","Poster":"https://img.example/a.jpg"},
				{"Title":"Weird","Year":"N/A","imdbID":"bogus","Type":"series","Poster":"N/A"},
				{"Title":"Alpha Two","Year":"2019–","imdbID":"tt00000002","Type":"series","Poster":"N/A"}
			],"totalResults":"3","Response":"True"}`))
		case q.Get("s") != "":
			w.Write([]byte(`{"Response":"False","Error":"Series not found!"}`))
		case q.Get("i") == "tt0000001":
			w.Write([]byte(`{"Title":"Alpha Show","Year":"2011–2019","Poster":"https://img.example/a.jpg","Response":"True"}`))
		default:
			w.Write([]byte(`{"Response":"False","Error":"Incorrect IMDb ID."}`))
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	p := &omdbProvider{baseURL: srv.URL + "/", apiKey: "k-secret"}

	hits, err := p.Search(ctx, "alpha")
	if err != nil || len(hits) != 2 {
		t.Fatalf("search: %+v %v", hits, err)
	}
	if hits[0] != (Hit{Kind: kindSeries, ExternalID: "tt0000001", Title: "Alpha Show", Year: 2011, CoverURL: "https://img.example/a.jpg", Source: sourceOMDB}) {
		t.Errorf("hit 0: %+v", hits[0])
	}
	if hits[1].ExternalID != "tt00000002" || hits[1].Year != 2019 || hits[1].CoverURL != "" {
		t.Errorf("hit 1: %+v", hits[1])
	}
	if hits, err := p.Search(ctx, "nothing"); err != nil || len(hits) != 0 {
		t.Errorf("no results: %+v %v", hits, err)
	}

	if h, err := p.Lookup(ctx, "tt0000001"); err != nil || h.Title != "Alpha Show" || h.ExternalID != "tt0000001" {
		t.Errorf("lookup: %+v %v", h, err)
	}
	if _, err := p.Lookup(ctx, "tt9999999"); !errors.Is(err, errNotFound) {
		t.Errorf("unknown id: want errNotFound, got %v", err)
	}
	if _, err := (&omdbProvider{baseURL: srv.URL + "/", apiKey: "wrong"}).Lookup(ctx, "tt0000001"); err == nil || errors.Is(err, errNotFound) {
		t.Errorf("bad key: want a non-notfound error, got %v", err)
	}
	if _, err := (&omdbProvider{baseURL: srv.URL + "/"}).Search(ctx, "alpha"); err == nil {
		t.Error("missing key must fail")
	}

	// Connection errors must not leak the API key.
	dead := httptest.NewServer(nil)
	deadURL := dead.URL
	dead.Close()
	_, err = (&omdbProvider{baseURL: deadURL + "/", apiKey: "k-secret"}).Lookup(ctx, "tt0000001")
	if err == nil || strings.Contains(err.Error(), "k-secret") {
		t.Errorf("want an error without the key, got %v", err)
	}
}

func TestAniListProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if _, ok := req.Variables["q"]; ok {
			w.Write([]byte(`{"data":{"Page":{"media":[
				{"id":30002,"title":{"english":"Berserk"},"startDate":{"year":1989},"coverImage":{"large":"https://img.example/b.jpg"}},
				{"id":99,"title":{"english":null},"startDate":{"year":null},"coverImage":{"large":null}}
			]}}}`))
			return
		}
		switch req.Variables["id"] {
		case float64(30002):
			w.Write([]byte(`{"data":{"Media":{"id":30002,"title":{"english":"Berserk"},"startDate":{"year":1989},"coverImage":{"large":"https://img.example/b.jpg"}}}}`))
		case float64(99):
			w.Write([]byte(`{"data":{"Media":{"id":99,"title":{"english":null},"startDate":{"year":2001},"coverImage":{"large":null}}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"errors":[{"message":"Not Found.","status":404}],"data":{"Media":null}}`))
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	p := &anilistProvider{endpoint: srv.URL}

	hits, err := p.Search(ctx, "berserk")
	if err != nil || len(hits) != 1 {
		t.Fatalf("search must drop entries without an English title: %+v %v", hits, err)
	}
	if hits[0] != (Hit{Kind: kindManga, ExternalID: "30002", Title: "Berserk", Year: 1989, CoverURL: "https://img.example/b.jpg", Source: sourceAniList}) {
		t.Errorf("hit: %+v", hits[0])
	}

	if h, err := p.Lookup(ctx, "30002"); err != nil || h.Title != "Berserk" {
		t.Errorf("lookup: %+v %v", h, err)
	}
	if _, err := p.Lookup(ctx, "99"); !errors.Is(err, errNoEnglishTitle) {
		t.Errorf("no English title: got %v", err)
	}
	if _, err := p.Lookup(ctx, "12345"); !errors.Is(err, errNotFound) {
		t.Errorf("unknown id: got %v", err)
	}
}
