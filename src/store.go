package main

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/jmoiron/sqlx"
	"github.com/mattn/go-sqlite3"
)

//go:embed schema.sql
var schemaSQL string

const schemaVersion = 1

var errUserExists = errors.New("user already exists")

func initStorage(path string) (*sqlx.DB, error) {
	db, err := sqlx.Open("sqlite3", "file:"+path+"?_journal_mode=WAL&_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	// One connection: serialises writes (no SQLITE_BUSY) and keeps the
	// per-connection pragmas from the DSN in effect everywhere.
	db.SetMaxOpenConns(1)

	var version int
	if err := db.Get(&version, "PRAGMA user_version"); err != nil {
		db.Close()
		return nil, fmt.Errorf("read schema version: %w", err)
	}
	switch {
	case version == 0:
		if _, err := db.Exec(schemaSQL); err != nil {
			db.Close()
			return nil, fmt.Errorf("apply schema: %w", err)
		}
	case version > schemaVersion:
		db.Close()
		return nil, fmt.Errorf("db schema version %d is newer than this binary (%d)", version, schemaVersion)
	}
	return db, nil
}

func createUser(db *sqlx.DB, username string, hash []byte) (int64, error) {
	res, err := db.Exec("INSERT INTO users (username, password) VALUES (?, ?)", username, hash)
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.ExtendedCode == sqlite3.ErrConstraintUnique {
		return 0, errUserExists
	}
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// getUser returns found=false (and no error) for an unknown username.
func getUser(db *sqlx.DB, username string) (id int64, hash []byte, found bool, err error) {
	var row struct {
		ID       int64  `db:"id"`
		Password []byte `db:"password"`
	}
	err = db.Get(&row, "SELECT id, password FROM users WHERE username = ?", username)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, err
	}
	return row.ID, row.Password, true, nil
}

func listMedia(db *sqlx.DB, userID int64, kind string) ([]Media, error) {
	list := []Media{}
	err := db.Select(&list, `
		SELECT m.kind, m.external_id, m.title, um.status, um.state, um.modified
		FROM user_media um
		JOIN media m ON m.id = um.media_id
		WHERE um.user_id = ? AND m.kind = ?
		ORDER BY um.modified DESC, m.title`, userID, kind)
	return list, err
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// searchMedia is the local catalog search: case-insensitive (ASCII) substring
// match on the title, prefix matches first.
func searchMedia(db *sqlx.DB, userID int64, kind, query string) ([]Hit, error) {
	var rows []struct {
		ExternalID string        `db:"external_id"`
		Title      string        `db:"title"`
		Year       sql.NullInt64 `db:"year"`
		Following  bool          `db:"following"`
	}
	q := escapeLike(query)
	err := db.Select(&rows, `
		SELECT m.external_id, m.title, m.year,
		       EXISTS (SELECT 1 FROM user_media um WHERE um.media_id = m.id AND um.user_id = ?) AS following
		FROM media m
		WHERE m.kind = ? AND m.title LIKE '%' || ? || '%' ESCAPE '\'
		ORDER BY (m.title LIKE ? || '%' ESCAPE '\') DESC, m.title
		LIMIT 10`, userID, kind, q, q)
	if err != nil {
		return nil, err
	}
	hits := make([]Hit, 0, len(rows))
	for _, r := range rows {
		hits = append(hits, Hit{
			Kind:       kind,
			ExternalID: r.ExternalID,
			Title:      r.Title,
			Year:       int(r.Year.Int64),
			CoverURL:   coverURL(kind, r.ExternalID),
			Source:     sourceLocal,
			Following:  r.Following,
		})
	}
	return hits, nil
}

// followedIDs returns which of the given external IDs the user tracks.
func followedIDs(db *sqlx.DB, userID int64, kind string, ids []string) (map[string]bool, error) {
	followed := map[string]bool{}
	if len(ids) == 0 {
		return followed, nil
	}
	query, args, err := sqlx.In(`
		SELECT m.external_id
		FROM user_media um
		JOIN media m ON m.id = um.media_id
		WHERE um.user_id = ? AND m.kind = ? AND m.external_id IN (?)`, userID, kind, ids)
	if err != nil {
		return nil, err
	}
	var found []string
	if err := db.Select(&found, query, args...); err != nil {
		return nil, err
	}
	for _, id := range found {
		followed[id] = true
	}
	return followed, nil
}

func findMedia(db *sqlx.DB, kind, externalID string) (id int64, found bool, err error) {
	err = db.Get(&id, "SELECT id FROM media WHERE kind = ? AND external_id = ?", kind, externalID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// createMedia never overwrites an existing catalog row (titles are source-owned
// and set once).
func createMedia(db *sqlx.DB, kind, externalID, title string, year int) (int64, error) {
	var y sql.NullInt64
	if year > 0 {
		y = sql.NullInt64{Int64: int64(year), Valid: true}
	}
	_, err := db.Exec(`
		INSERT INTO media (kind, external_id, title, year) VALUES (?, ?, ?, ?)
		ON CONFLICT (kind, external_id) DO NOTHING`, kind, externalID, title, y)
	if err != nil {
		return 0, err
	}
	id, _, err := findMedia(db, kind, externalID)
	return id, err
}

type progress struct {
	MediaID  int64
	Status   *string
	State    string
	Modified string
}

const upsertProgressSQL = `
	INSERT INTO user_media (user_id, media_id, status, state, modified) VALUES (?, ?, ?, ?, ?)
	ON CONFLICT (user_id, media_id) DO UPDATE
	SET status = excluded.status, state = excluded.state, modified = excluded.modified`

func upsertProgress(db *sqlx.DB, userID int64, p progress) error {
	_, err := db.Exec(upsertProgressSQL, userID, p.MediaID, p.Status, p.State, p.Modified)
	return err
}

func deleteProgress(db *sqlx.DB, userID int64, kind, externalID string) (found bool, err error) {
	res, err := db.Exec(`
		DELETE FROM user_media
		WHERE user_id = ?
		  AND media_id = (SELECT id FROM media WHERE kind = ? AND external_id = ?)`, userID, kind, externalID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// replaceProgress swaps all of a user's entries of one kind for items, atomically.
func replaceProgress(db *sqlx.DB, userID int64, kind string, items []progress) (removed int, err error) {
	tx, err := db.Beginx()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`
		DELETE FROM user_media
		WHERE user_id = ? AND media_id IN (SELECT id FROM media WHERE kind = ?)`, userID, kind)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	for _, p := range items {
		if _, err := tx.Exec(upsertProgressSQL, userID, p.MediaID, p.Status, p.State, p.Modified); err != nil {
			return 0, err
		}
	}
	return int(n), tx.Commit()
}
