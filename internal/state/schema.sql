CREATE TABLE manifest_entries (
  stable_key TEXT PRIMARY KEY, logical_path TEXT NOT NULL, target_path TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE journal_meta (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  generation_id TEXT NOT NULL, last_sequence INTEGER NOT NULL DEFAULT 0,
  vfs_root TEXT NOT NULL
);
CREATE TABLE journal_entries (
  sequence INTEGER PRIMARY KEY, path TEXT NOT NULL, reconciled_at INTEGER NOT NULL
);

CREATE TABLE crawl_state (id INTEGER PRIMARY KEY CHECK (id = 1), data BLOB NOT NULL);
CREATE TABLE snapshot (
  kind TEXT NOT NULL, id INTEGER NOT NULL, data BLOB NOT NULL,
  PRIMARY KEY (kind, id)
) WITHOUT ROWID;

-- A deleted slot still reserves its number. Ordering groups distinguish
-- multiple seasons within a single series. Each scope has at most one slug.
CREATE TABLE slot_ledger (
  scope TEXT NOT NULL CHECK (scope <> ''),
  kind TEXT NOT NULL,
  shoko_id INTEGER NOT NULL,
  ordering_group TEXT NOT NULL,
  number INTEGER NOT NULL,
  slug TEXT NOT NULL,
  tombstone INTEGER NOT NULL CHECK (tombstone IN (0,1)),
  PRIMARY KEY (scope, kind, shoko_id, ordering_group),
  UNIQUE (scope, kind, number),
  CHECK (
    (kind = 'season' AND shoko_id > 0 AND number > 0 AND slug = '') OR
    (kind = 'special' AND shoko_id > 0 AND ordering_group = '' AND number BETWEEN 1 AND 99999 AND slug = '') OR
    (kind = 'folder' AND shoko_id = 0 AND ordering_group = '' AND number = 0 AND slug <> '')
  )
) WITHOUT ROWID;
CREATE TABLE refresh_queue (
  key TEXT PRIMARY KEY CHECK (key <> ''), payload BLOB NOT NULL,
  attempts INTEGER NOT NULL CHECK (attempts >= 0),
  next_attempt INTEGER NOT NULL, last_error TEXT NOT NULL
) WITHOUT ROWID;
CREATE INDEX refresh_due ON refresh_queue (next_attempt, key);

CREATE TABLE kv_state (key TEXT PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID;
PRAGMA user_version = 1;
