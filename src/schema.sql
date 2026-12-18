PRAGMA user_version = 1;

CREATE TABLE IF NOT EXISTS users (
    id       INTEGER PRIMARY KEY,
    username TEXT    NOT NULL UNIQUE,
    password BLOB    NOT NULL                    -- bcrypt hash
) STRICT;

-- Catalog: one row per real title, shared by all users. title is source-owned.
CREATE TABLE IF NOT EXISTS media (
    id          INTEGER PRIMARY KEY,
    kind        TEXT    NOT NULL CHECK (kind IN ('series', 'manga')),
    external_id TEXT    NOT NULL,                -- IMDb id (series) / AniList id (manga)
    title       TEXT    NOT NULL,
    year        INTEGER,                         -- start year from the source, if known
    UNIQUE (kind, external_id),
    CHECK (kind <> 'series' OR external_id GLOB 'tt[0-9][0-9][0-9][0-9][0-9][0-9][0-9]*'),
    CHECK (kind <> 'manga'  OR (external_id GLOB '[1-9]*' AND external_id NOT GLOB '*[^0-9]*'))
) STRICT;

-- Assignment: a user's progress on a catalog entry.
CREATE TABLE IF NOT EXISTS user_media (
    user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    media_id INTEGER NOT NULL REFERENCES media(id) ON DELETE RESTRICT,
    status   TEXT,                               -- position only; NULL = none/unknown
    state    TEXT    NOT NULL DEFAULT 'active'
             CHECK (state IN ('active', 'finished', 'dropped')),
    modified TEXT    NOT NULL,                   -- RFC3339
    PRIMARY KEY (user_id, media_id)
) STRICT, WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS user_media_media ON user_media(media_id);
