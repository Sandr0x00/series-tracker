package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gorilla/mux"
	_ "golang.org/x/image/webp"
)

// mediaIn is the request body for one entry. Title is accepted for backwards
// compatibility but ignored: titles are source-owned.
type mediaIn struct {
	ImdbID    string  `json:"ImdbID"`
	AniListID string  `json:"AniListID"`
	Status    *string `json:"Status"`
	State     string  `json:"State"`
	Modified  string  `json:"Modified"`
}

func (in mediaIn) toMedia(kind string) Media {
	m := Media{Kind: kind, ExternalID: in.ImdbID, Status: in.Status, State: in.State, Modified: in.Modified}
	if kind == kindManga {
		m.ExternalID = in.AniListID
	}
	if m.Status != nil && *m.Status == "" {
		m.Status = nil
	}
	return m
}

type seriesOut struct {
	ImdbID   string
	Title    string
	Status   *string
	State    string
	Modified string
}

type mangaOut struct {
	AniListID string
	Title     string
	Status    *string
	State     string
	Modified  string
}

func toOut(kind string, list []Media) any {
	if kind == kindManga {
		out := make([]mangaOut, 0, len(list))
		for _, m := range list {
			out = append(out, mangaOut{m.ExternalID, m.Title, m.Status, m.State, m.Modified})
		}
		return out
	}
	out := make([]seriesOut, 0, len(list))
	for _, m := range list {
		out = append(out, seriesOut{m.ExternalID, m.Title, m.Status, m.State, m.Modified})
	}
	return out
}

func returnError(w http.ResponseWriter, status int, text string) {
	if status >= 500 {
		log.Println(text)
	}
	writeJSON(w, status, struct{ Err string }{text})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		log.Printf("encode response: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
}

// lookupStatus maps a source lookup error to an HTTP status.
func lookupStatus(err error) int {
	if errors.Is(err, errNotFound) || errors.Is(err, errNoEnglishTitle) {
		return http.StatusUnprocessableEntity
	}
	return http.StatusBadGateway
}

func (s *server) writeList(w http.ResponseWriter, r *http.Request, kind string) {
	list, err := listMedia(s.db, userID(r), kind)
	if err != nil {
		returnError(w, http.StatusInternalServerError, "Could not load entries: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, toOut(kind, list))
}

func (s *server) listMedia(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, b64 := r.URL.Query()["b64"]; b64 {
			list, err := listMedia(s.db, userID(r), kind)
			if err != nil {
				returnError(w, http.StatusInternalServerError, "Could not load entries: "+err.Error())
				return
			}
			b, _ := json.Marshal(toOut(kind, list))
			w.Write([]byte(base64.StdEncoding.EncodeToString(b)))
			return
		}
		s.writeList(w, r, kind)
	}
}

func (s *server) postMedia(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in mediaIn
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			returnError(w, http.StatusBadRequest, "Invalid request body.")
			return
		}
		m := in.toMedia(kind)
		if m.State == "" {
			m.State = stateActive
		}
		if !m.valid() {
			returnError(w, http.StatusBadRequest, fmt.Sprintf("Posted %s entry is not valid.", kind))
			return
		}

		mediaID, lookedUp, err := ensureMedia(r.Context(), s.db, s.providers[kind], kind, m.ExternalID)
		if err != nil {
			if lookedUp {
				returnError(w, lookupStatus(err), "Lookup failed: "+err.Error())
			} else {
				returnError(w, http.StatusInternalServerError, "Could not save entry: "+err.Error())
			}
			return
		}
		p := progress{MediaID: mediaID, Status: m.Status, State: m.State, Modified: time.Now().Format(time.RFC3339)}
		if err := upsertProgress(s.db, userID(r), p); err != nil {
			returnError(w, http.StatusInternalServerError, "Could not save entry: "+err.Error())
			return
		}
		s.writeList(w, r, kind)
	}
}

func (s *server) deleteMedia(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := mux.Vars(r)["id"]
		if !validID(kind, id) {
			returnError(w, http.StatusBadRequest, "Invalid ID.")
			return
		}
		found, err := deleteProgress(s.db, userID(r), kind, id)
		if err != nil {
			returnError(w, http.StatusInternalServerError, "Could not delete entry: "+err.Error())
			return
		}
		if !found {
			returnError(w, http.StatusNotFound, "Entry not found.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if !validKind(kind) {
		returnError(w, http.StatusBadRequest, "Parameter 'kind' must be series or manga.")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if n := utf8.RuneCountInString(q); n < 2 || n > 100 {
		returnError(w, http.StatusBadRequest, "Parameter 'q' must be 2 to 100 characters.")
		return
	}
	uid := userID(r)

	hits, err := searchMedia(s.db, uid, kind, q)
	if err != nil {
		returnError(w, http.StatusInternalServerError, "Search failed: "+err.Error())
		return
	}
	res := SearchResult{Hits: hits}

	remote, err := s.providers[kind].Search(r.Context(), q)
	if err != nil {
		log.Printf("search %s %q: %v", kind, q, err)
		res.RemoteError = "Online search unavailable."
		writeJSON(w, http.StatusOK, res)
		return
	}

	seen := map[string]bool{}
	for _, h := range hits {
		seen[h.ExternalID] = true
	}
	var fresh []Hit
	var ids []string
	for _, h := range remote {
		if !seen[h.ExternalID] {
			seen[h.ExternalID] = true
			fresh = append(fresh, h)
			ids = append(ids, h.ExternalID)
		}
	}
	// A followed title can be missing from the local hits (limit, other spelling).
	followed, err := followedIDs(s.db, uid, kind, ids)
	if err != nil {
		returnError(w, http.StatusInternalServerError, "Search failed: "+err.Error())
		return
	}
	for _, h := range fresh {
		h.Following = followed[h.ExternalID]
		res.Hits = append(res.Hits, h)
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *server) postImage(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		returnError(w, http.StatusBadRequest, "Image too large.")
		return
	}
	kind := r.FormValue("kind")
	if kind == "" {
		kind = kindSeries
	}
	id := r.FormValue("id")
	// The ID becomes part of the file path; reject anything that could escape data/img/.
	if !validKind(kind) || !validID(kind, id) {
		returnError(w, http.StatusBadRequest, "Invalid ID.")
		return
	}
	f64 := r.FormValue("file")
	if !strings.HasPrefix(f64, "data:") {
		writeJSON(w, http.StatusOK, struct{}{})
		return
	}
	f64 = f64[strings.Index(f64, ",")+1:]
	dec, err := base64.StdEncoding.DecodeString(f64)
	if err != nil {
		returnError(w, http.StatusBadRequest, "Base64 decode error: "+err.Error())
		return
	}
	img, _, err := image.Decode(bytes.NewReader(dec))
	if err != nil {
		returnError(w, http.StatusBadRequest, "Image decode error: "+err.Error())
		return
	}
	if err := saveJPEG(coverPath(kind, id), img); err != nil {
		returnError(w, http.StatusInternalServerError, "Can't save image: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"img": coverURL(kind, id)})
}

// postUpload replaces all of the user's entries of one kind (default series).
func (s *server) postUpload(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = kindSeries
	}
	if !validKind(kind) {
		returnError(w, http.StatusBadRequest, "Parameter 'kind' must be series or manga.")
		return
	}
	var in []mediaIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 10<<20)).Decode(&in); err != nil {
		returnError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	entries := make([]Media, 0, len(in))
	for _, e := range in {
		entries = append(entries, e.toMedia(kind))
	}

	res, err := importMedia(r.Context(), s.db, s.providers[kind], userID(r), kind, entries)
	var invalid invalidEntryError
	var lookup lookupError
	switch {
	case errors.As(err, &invalid):
		returnError(w, http.StatusBadRequest, err.Error())
	case errors.As(err, &lookup):
		returnError(w, lookupStatus(err), "Lookup failed: "+err.Error())
	case err != nil:
		returnError(w, http.StatusInternalServerError, "Import failed: "+err.Error())
	default:
		writeJSON(w, http.StatusOK, res)
	}
}
