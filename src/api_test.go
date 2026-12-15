package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/gorilla/sessions"
)

// ---------- test harness ----------

// testEnv is a self-contained running instance of the app against a fresh
// bbolt DB and a scratch data/ dir, reachable through an httptest server
// with a cookie-aware client.
type testEnv struct {
	srv    *httptest.Server
	client *http.Client
	server *server
}

// newTestEnv spins up the real router against a per-test tempdir. All state
// (series.db, data/img/*) lands in the tempdir; cwd is restored on cleanup.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	// Pin cwd to a per-test tempdir so handlers' relative paths
	// (series.db, data/img/*) don't touch the repo.
	dir := t.TempDir()
	prevDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	if err := os.MkdirAll("data/img", 0o755); err != nil {
		t.Fatalf("MkdirAll data/img: %v", err)
	}

	// setCookie sets Secure=!DEV. httptest.Server speaks plain http,
	// so a Secure cookie wouldn't be echoed on follow-up requests.
	prevDEV := DEV
	DEV = true

	db, err := initStorage()
	if err != nil {
		t.Fatalf("initStorage: %v", err)
	}

	s := &server{db, sessions.NewCookieStore([]byte("test-cookie-key-not-a-secret!"))}

	// Match main()'s route table, minus the unrolled/secure middleware whose
	// AllowedHosts=sandr0.xyz would reject localhost test requests.
	r := mux.NewRouter()
	api := r.PathPrefix("/api").Subrouter()
	api.Use(s.auth)
	api.HandleFunc("/series", s.getSeries).Methods("GET")
	api.HandleFunc("/series", s.postSeries).Methods("POST")
	api.HandleFunc("/image", s.postImage).Methods("POST")
	api.HandleFunc("/upload", s.postSeriesJSON).Methods("POST")
	api.HandleFunc("/omdb", s.getOMDB).Methods("GET")
	r.HandleFunc("/login", s.login).Methods("POST")
	r.HandleFunc("/register", s.register).Methods("POST")

	httpSrv := httptest.NewServer(r)
	jar, _ := cookiejar.New(nil)

	t.Cleanup(func() {
		httpSrv.Close()
		_ = db.Close()
		DEV = prevDEV
		_ = os.Chdir(prevDir)
	})

	return &testEnv{srv: httpSrv, client: &http.Client{Jar: jar}, server: s}
}

func (e *testEnv) postJSON(t *testing.T, path, body string) *http.Response {
	t.Helper()
	resp, err := e.client.Post(e.srv.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func (e *testEnv) registerAndLogin(t *testing.T, user, pass string) {
	t.Helper()
	resp := e.postJSON(t, "/register", `{"username":"`+user+`","password":"`+pass+`"}`)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("register(%s): want 200, got %d: %s", user, resp.StatusCode, b)
	}
	// register already calls setCookie, so the client is authenticated now.
}

// ---------- tests ----------

func TestAuthRequiredWithoutSession(t *testing.T) {
	e := newTestEnv(t)

	resp, err := e.client.Get(e.srv.URL + "/api/series")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET /api/series without session: want 401, got %d", resp.StatusCode)
	}
}

func TestRegisterLoginAndSeriesRoundtrip(t *testing.T) {
	e := newTestEnv(t)
	e.registerAndLogin(t, "alice", "hunter2")

	// Register already set the session cookie, so this should succeed.
	resp, err := e.client.Get(e.srv.URL + "/api/series")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/series after register: want 200, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if strings.TrimSpace(string(body)) != "null" && !strings.HasPrefix(strings.TrimSpace(string(body)), "[") {
		t.Errorf("empty list should serialize as null or [], got: %s", body)
	}

	// Post a series.
	series := `{"ImdbID":"tt3322314","Title":"Luke Cage","Status":"S01E01"}`
	resp = e.postJSON(t, "/api/series", series)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /api/series: want 200, got %d: %s", resp.StatusCode, b)
	}

	// Get it back.
	resp, err = e.client.Get(e.srv.URL + "/api/series")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	var got []Series
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal list: %v (body=%s)", err, body)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 series, got %d: %+v", len(got), got)
	}
	if got[0].ImdbID != "tt3322314" || got[0].Title != "Luke Cage" || got[0].Status != "S01E01" {
		t.Errorf("roundtrip mismatch: %+v", got[0])
	}
	if got[0].Modified == "" {
		t.Errorf("Modified should be populated by postSeries, got empty")
	}
}

func TestPostSeriesRejectsInvalid(t *testing.T) {
	e := newTestEnv(t)
	e.registerAndLogin(t, "bob", "pw")

	cases := []struct {
		name string
		body string
	}{
		{"bad status", `{"ImdbID":"tt1234567","Title":"X","Status":"not-a-status"}`},
		{"imdb id too short", `{"ImdbID":"tt123","Title":"X","Status":"S01E01"}`},
		{"imdb id too long", `{"ImdbID":"tt123456789","Title":"X","Status":"S01E01"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp := e.postJSON(t, "/api/series", c.body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("want 400, got %d", resp.StatusCode)
			}
		})
	}
}

func TestPostSeriesAcceptsEightDigitIMDB(t *testing.T) {
	e := newTestEnv(t)
	e.registerAndLogin(t, "ivan", "pw")

	// 8-digit IDs are the new normal for recent titles.
	resp := e.postJSON(t, "/api/series", `{"ImdbID":"tt12345678","Title":"Shiny New","Status":"S01E01"}`)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST 8-digit id: want 200, got %d: %s", resp.StatusCode, b)
	}
}

func TestLoginWrongPassword(t *testing.T) {
	e := newTestEnv(t)
	e.registerAndLogin(t, "carol", "correct")

	// Drop the cookie the register handler installed so /login gets a fair run.
	e.client.Jar, _ = cookiejar.New(nil)

	resp := e.postJSON(t, "/login", `{"username":"carol","password":"wrong"}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong password: want 401, got %d", resp.StatusCode)
	}
}

func TestLoginUnknownUser(t *testing.T) {
	e := newTestEnv(t)

	resp := e.postJSON(t, "/login", `{"username":"ghost","password":"x"}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unknown user: want 401, got %d", resp.StatusCode)
	}
}

func TestPostImageStoresJPEG(t *testing.T) {
	e := newTestEnv(t)
	e.registerAndLogin(t, "dave", "pw")

	// Build a tiny red JPEG, wrap it in the data URL postImage expects.
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	var jpegBuf bytes.Buffer
	if err := jpeg.Encode(&jpegBuf, img, nil); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	dataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpegBuf.Bytes())

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.WriteField("id", "tt7654321"); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteField("file", dataURL); err != nil {
		t.Fatal(err)
	}
	w.Close()

	req, _ := http.NewRequest("POST", e.srv.URL+"/api/image", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /api/image: want 200, got %d: %s", resp.StatusCode, b)
	}

	path := filepath.Join("data", "img", "tt7654321.jpg")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
	if st.Size() == 0 {
		t.Errorf("%s has zero size", path)
	}
}

func TestPostImageWithUrlFieldIsNoop(t *testing.T) {
	// If the client posts the existing poster URL (what dialogEdit.js does
	// on edits without a new file), the server should 200 without writing
	// a file, since dialogEdit.js now short-circuits before posting.
	// This test guards the server-side half: even if someone bypasses the
	// client, posting a non-data URL doesn't error out loudly.
	e := newTestEnv(t)
	e.registerAndLogin(t, "erin", "pw")

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("id", "tt9999999")
	_ = w.WriteField("file", "/img/tt9999999.jpg")
	w.Close()

	req, _ := http.NewRequest("POST", e.srv.URL+"/api/image", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("want 200, got %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join("data", "img", "tt9999999.jpg")); !os.IsNotExist(err) {
		t.Errorf("no file should have been written; stat err=%v", err)
	}
}

// ---------- the pre-existing external OMDB check ----------
// Kept because it was here already. Requires OMDB env var + network;
// skip when neither is available so unit tests still pass in a sandbox.

func TestGetOMDB(t *testing.T) {
	if os.Getenv("OMDB") == "" {
		t.Skip("OMDB env not set; skipping external test")
	}
	e := newTestEnv(t)

	handler := http.HandlerFunc(e.server.getOMDB)
	{
		req := httptest.NewRequest("GET", "/api/omdb?imdbID=tt3322314", nil)
		rr := httptest.NewRecorder()
		handler(rr, req)

		body, _ := io.ReadAll(rr.Result().Body)
		var resp map[string]interface{}
		_ = json.Unmarshal(body, &resp)

		if resp["Response"] != "True" {
			t.Errorf("OMDB call errors: %v", resp["Error"])
		}
	}
}
