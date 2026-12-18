package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/mux"
	"github.com/gorilla/sessions"
	"github.com/jmoiron/sqlx"
	"github.com/unrolled/secure"
	"golang.org/x/crypto/bcrypt"
)

var DEV bool

const (
	sessionName   = "session"
	sessionMaxAge = 30 * 24 * 60 * 60
	dbPath        = "data/series.db"
)

type server struct {
	db            *sqlx.DB
	sessions      *sessions.CookieStore
	providers     map[string]Provider
	allowRegister bool
	authLimit     *rateLimiter
}

type Credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type ctxKey struct{}

func userID(r *http.Request) int64 {
	id, _ := r.Context().Value(ctxKey{}).(int64)
	return id
}

func (s *server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, _ := s.sessions.Get(r, sessionName)
		id, ok := session.Values["user_id"].(int64)
		if !ok || id == 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, id)))
	})
}

func (s *server) sessionOptions() *sessions.Options {
	return &sessions.Options{
		Path:     "/",
		MaxAge:   sessionMaxAge,
		Secure:   !DEV,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}

func (s *server) setSession(w http.ResponseWriter, r *http.Request, id int64, username string) error {
	session, _ := s.sessions.Get(r, sessionName)
	session.Options = s.sessionOptions()
	session.Values = map[any]any{"user_id": id, "username": username}
	return session.Save(r, w)
}

func decodeCredentials(w http.ResponseWriter, r *http.Request) (Credentials, bool) {
	var creds Credentials
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&creds); err != nil {
		returnError(w, http.StatusBadRequest, "Invalid request body.")
		return creds, false
	}
	return creds, true
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if !s.authLimit.allow(clientIP(r)) {
		returnError(w, http.StatusTooManyRequests, "Too many attempts, try again later.")
		return
	}
	creds, ok := decodeCredentials(w, r)
	if !ok {
		return
	}

	id, hash, found, err := getUser(s.db, creds.Username)
	if err != nil {
		log.Printf("login: %v", err)
		returnError(w, http.StatusInternalServerError, "Login failed.")
		return
	}
	if !found || bcrypt.CompareHashAndPassword(hash, []byte(creds.Password)) != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	if err := s.setSession(w, r, id, creds.Username); err != nil {
		log.Printf("login: save session: %v", err)
		returnError(w, http.StatusInternalServerError, "Login failed.")
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	session, _ := s.sessions.Get(r, sessionName)
	session.Options = s.sessionOptions()
	session.Options.MaxAge = -1
	session.Values = map[any]any{}
	session.Save(r, w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) register(w http.ResponseWriter, r *http.Request) {
	if !s.allowRegister {
		returnError(w, http.StatusForbidden, "Registration is disabled.")
		return
	}
	if !s.authLimit.allow(clientIP(r)) {
		returnError(w, http.StatusTooManyRequests, "Too many attempts, try again later.")
		return
	}
	creds, ok := decodeCredentials(w, r)
	if !ok {
		return
	}
	if creds.Username == "" || creds.Password == "" || utf8.RuneCountInString(creds.Username) > 64 {
		returnError(w, http.StatusBadRequest, "Username (max 64 characters) and password are required.")
		return
	}
	// bcrypt ignores everything after 72 bytes.
	if len(creds.Password) > 72 {
		returnError(w, http.StatusBadRequest, "Password must be at most 72 bytes.")
		return
	}

	log.Printf("Registering user %q\n", creds.Username)

	hash, err := bcrypt.GenerateFromPassword([]byte(creds.Password), bcrypt.DefaultCost)
	if err != nil {
		returnError(w, http.StatusInternalServerError, "Could not hash password.")
		return
	}
	id, err := createUser(s.db, creds.Username, hash)
	if errors.Is(err, errUserExists) {
		returnError(w, http.StatusBadRequest, fmt.Sprintf("User %s already exists", creds.Username))
		return
	}
	if err != nil {
		log.Printf("register: %v", err)
		returnError(w, http.StatusInternalServerError, "Error while inserting user.")
		return
	}

	if err := s.setSession(w, r, id, creds.Username); err != nil {
		log.Printf("register: save session: %v", err)
		returnError(w, http.StatusInternalServerError, "Registered, but login failed.")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// rateLimiter is a fixed-window counter per key.
type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string]*window
}

type window struct {
	start time.Time
	count int
}

func newRateLimiter(limit int, per time.Duration) *rateLimiter {
	return &rateLimiter{limit: limit, window: per, hits: map[string]*window{}}
}

func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.hits) > 10000 {
		for k, w := range l.hits {
			if now.Sub(w.start) > l.window {
				delete(l.hits, k)
			}
		}
	}
	w, ok := l.hits[key]
	if !ok || now.Sub(w.start) > l.window {
		l.hits[key] = &window{start: now, count: 1}
		return true
	}
	w.count++
	return w.count <= l.limit
}

// clientIP uses the TCP peer address. Behind a reverse proxy that's the
// proxy, so the limit then applies to all clients together.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// cookieKey returns COOKIEKEY, or a random key when it's unset. An empty key
// would let anyone sign their own session cookie.
func cookieKey() []byte {
	if k := os.Getenv("COOKIEKEY"); k != "" {
		return []byte(k)
	}
	log.Println("COOKIEKEY not set; using a random key, sessions won't survive a restart")
	key := make([]byte, 64)
	rand.Read(key)
	return key
}

func (s *server) routes() *mux.Router {
	r := mux.NewRouter()

	api := r.PathPrefix("/api").Subrouter()
	api.Use(s.auth)
	for _, kind := range []string{kindSeries, kindManga} {
		api.HandleFunc("/"+kind, s.listMedia(kind)).Methods("GET")
		api.HandleFunc("/"+kind, s.postMedia(kind)).Methods("POST")
		api.HandleFunc("/"+kind+"/{id}", s.deleteMedia(kind)).Methods("DELETE")
	}
	api.HandleFunc("/search", s.search).Methods("GET")
	api.HandleFunc("/image", s.postImage).Methods("POST")
	api.HandleFunc("/upload", s.postUpload).Methods("POST")

	r.HandleFunc("/login", s.login).Methods("POST")
	r.HandleFunc("/logout", s.logout).Methods("POST")
	r.HandleFunc("/register", s.register).Methods("POST")
	// Covers live in data/img/ (persisted at runtime, outside the Vite
	// build output). Everything else is served from static/.
	r.PathPrefix("/img/").Handler(http.StripPrefix("/img/", http.FileServer(http.Dir("data/img"))))
	r.PathPrefix("/").Handler(http.FileServer(http.Dir("static")))
	return r
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "import" {
		if err := runImport(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}

	_, DEV = os.LookupEnv("DEV")

	secureMiddleware := secure.New(secure.Options{
		AllowedHosts:         []string{"sandr0.xyz"},
		AllowedHostsAreRegex: false,
		// HostsProxyHeaders:    []string{"X-Forwarded-Host"},
		SSLRedirect: false,
		SSLHost:     "sandr0.xyz",
		// SSLProxyHeaders:       map[string]string{"X-Forwarded-Proto": "https"},
		STSSeconds:            31536000,
		STSIncludeSubdomains:  true,
		STSPreload:            true,
		ForceSTSHeader:        true,
		FrameDeny:             true,
		ContentTypeNosniff:    true,
		BrowserXssFilter:      true,
		ContentSecurityPolicy: "default-src 'self'; font-src 'self'; img-src 'self' data: https://m.media-amazon.com https://s4.anilist.co; style-src 'self' 'unsafe-inline'; script-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none';",
		PermissionsPolicy:     "camera=(), display-capture=(), fullscreen=(), geolocation=(), microphone=(), web-share=()",
		ReferrerPolicy:        "strict-origin",
		IsDevelopment:         DEV,
	})

	port := 8083

	if err := os.MkdirAll("data/img/manga", 0o755); err != nil {
		log.Fatal(err)
	}

	db, err := initStorage(dbPath)
	if err != nil {
		log.Fatal(err)
	}
	_, allowRegister := os.LookupEnv("ALLOW_REGISTER")
	s := &server{
		db:            db,
		sessions:      sessions.NewCookieStore(cookieKey()),
		providers:     newProviders(),
		allowRegister: allowRegister,
		authLimit:     newRateLimiter(10, time.Minute),
	}

	r := s.routes()
	r.Use(secureMiddleware.Handler)

	hostname, _ := os.Hostname()
	fmt.Printf("Starting server on http://%s:%d\n", hostname, port)
	if err := http.ListenAndServe(fmt.Sprintf(":%d", port), r); err != nil {
		log.Fatal(err)
	}
}
