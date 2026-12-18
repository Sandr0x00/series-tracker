package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/jmoiron/sqlx"
)

const (
	kindSeries = "series"
	kindManga  = "manga"

	stateActive   = "active"
	stateFinished = "finished"
	stateDropped  = "dropped"
)

var (
	// IMDB IDs are tt + 7 or 8 digits (new titles use 8). Anchored so
	// tt1234567890 is rejected instead of substring-matching tt1234567.
	imdbIDRe       = regexp.MustCompile(`^tt[0-9]{7,8}$`)
	anilistIDRe    = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
	seriesStatusRe = regexp.MustCompile(`^(S[0-9]{2}E[0-9]{2}|E[0-9]{5})$`)
	mangaStatusRe  = regexp.MustCompile(`^C[0-9]{5}$`)
	legacyFinished = regexp.MustCompile(`^(SxxExx|Exxxxx)$`)
)

type Media struct {
	Kind       string  `db:"kind"`
	ExternalID string  `db:"external_id"`
	Title      string  `db:"title"`
	Status     *string `db:"status"` // nil = no position
	State      string  `db:"state"`
	Modified   string  `db:"modified"`
}

func validKind(kind string) bool {
	return kind == kindSeries || kind == kindManga
}

// validID must pass before an ID is used in any URL or file path.
func validID(kind, id string) bool {
	switch kind {
	case kindSeries:
		return imdbIDRe.MatchString(id)
	case kindManga:
		return anilistIDRe.MatchString(id)
	}
	return false
}

func validStatus(kind string, status *string) bool {
	if status == nil {
		return true
	}
	switch kind {
	case kindSeries:
		return seriesStatusRe.MatchString(*status)
	case kindManga:
		return mangaStatusRe.MatchString(*status)
	}
	return false
}

func validState(state string) bool {
	return state == stateActive || state == stateFinished || state == stateDropped
}

func (m *Media) valid() bool {
	return validID(m.Kind, m.ExternalID) && validStatus(m.Kind, m.Status) && validState(m.State)
}

// normalizeLegacy maps the old finish markers (SxxExx / Exxxxx) to
// state=finished without a position. Only import and /api/upload use it.
func (m *Media) normalizeLegacy() {
	if m.Status != nil && legacyFinished.MatchString(*m.Status) {
		m.Status = nil
		m.State = stateFinished
	}
}

func coverPath(kind, id string) string {
	if kind == kindManga {
		return filepath.Join("data", "img", "manga", id+".jpg")
	}
	return filepath.Join("data", "img", id+".jpg")
}

func coverURL(kind, id string) string {
	if kind == kindManga {
		return "/img/manga/" + id + ".jpg"
	}
	return "/img/" + id + ".jpg"
}

// saveJPEG writes via a temp file so a failed encode never leaves a broken cover.
func saveJPEG(path string, img image.Image) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cover-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := jpeg.Encode(tmp, img, &jpeg.Options{Quality: 95}); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ensureMedia returns the catalog id for (kind, externalID), creating the row
// from a source lookup if it doesn't exist yet. lookedUp reports whether the
// source was asked.
func ensureMedia(ctx context.Context, db *sqlx.DB, p Provider, kind, externalID string) (id int64, lookedUp bool, err error) {
	id, found, err := findMedia(db, kind, externalID)
	if err != nil || found {
		return id, false, err
	}

	hit, err := p.Lookup(ctx, externalID)
	if err != nil {
		return 0, true, err
	}
	id, err = createMedia(db, kind, externalID, hit.Title, hit.Year)
	if err != nil {
		return 0, true, err
	}

	path := coverPath(kind, externalID)
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) && hit.CoverURL != "" {
		// A missing cover isn't worth failing the add for; unknown.jpg is shown instead.
		if err := downloadCover(ctx, hit.CoverURL, path); err != nil {
			log.Printf("cover for %s %s: %v", kind, externalID, err)
		}
	}
	return id, true, nil
}

type invalidEntryError struct {
	Index int
	Entry Media
}

func (e invalidEntryError) Error() string {
	status := "null"
	if e.Entry.Status != nil {
		status = *e.Entry.Status
	}
	return fmt.Sprintf("entry %d is invalid (id %q, status %s, state %q)", e.Index, e.Entry.ExternalID, status, e.Entry.State)
}

type lookupError struct {
	ID  string
	Err error
}

func (e lookupError) Error() string { return e.ID + ": " + e.Err.Error() }
func (e lookupError) Unwrap() error { return e.Err }

type importResult struct {
	Imported int `json:"imported"`
	Removed  int `json:"removed"`
	LookedUp int `json:"lookedUp"`
}

// importMedia replaces all of a user's entries of one kind. Everything is
// validated before the first lookup, and every lookup succeeds before the
// user's data is touched. Catalog rows created on the way stay either way.
func importMedia(ctx context.Context, db *sqlx.DB, p Provider, userID int64, kind string, entries []Media) (importResult, error) {
	var res importResult
	now := time.Now().Format(time.RFC3339)
	for i := range entries {
		e := &entries[i]
		e.Kind = kind
		if e.State == "" {
			e.State = stateActive
		}
		e.normalizeLegacy()
		if _, err := time.Parse(time.RFC3339, e.Modified); err != nil {
			e.Modified = now
		}
		if !e.valid() {
			return res, invalidEntryError{i, *e}
		}
	}

	items := make([]progress, 0, len(entries))
	for _, e := range entries {
		id, lookedUp, err := ensureMedia(ctx, db, p, kind, e.ExternalID)
		if lookedUp {
			res.LookedUp++
		}
		if err != nil {
			if lookedUp {
				return res, lookupError{e.ExternalID, err}
			}
			return res, err
		}
		items = append(items, progress{MediaID: id, Status: e.Status, State: e.State, Modified: e.Modified})
	}

	removed, err := replaceProgress(db, userID, kind, items)
	if err != nil {
		return res, err
	}
	res.Imported, res.Removed = len(items), removed
	return res, nil
}
