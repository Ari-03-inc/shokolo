// Package state owns the local SQLite database for one VFS root.
package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

func DefaultDir(root string) (string, error) {
	digest := sha256.Sum256([]byte(filepath.Clean(root)))
	hash := hex.EncodeToString(digest[:16])

	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "shokolo", hash), nil
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if cfg, err := os.UserConfigDir(); err == nil && filepath.IsAbs(cfg) {
			return filepath.Join(cfg, "shokolo", "state", hash), nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		return filepath.Join(home, ".local", "state", "shokolo", hash), nil
	}
	return "", errors.New("state: cannot determine persistent default state_dir; configure state_dir explicitly or set XDG_STATE_HOME/HOME")
}

type Store struct {
	db  *sql.DB
	dir string
}

func (s *Store) Dir() string  { return s.dir }
func (s *Store) Close() error { return s.db.Close() }

// Open binds a directory to one root so a configuration change cannot
// accidentally apply another library's ownership records.
func Open(dir, root string) (*Store, error) {
	if dir == "" {
		var err error
		dir, err = DefaultDir(root)
		if err != nil {
			return nil, err
		}
	}
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) || dir == "/" {
		return nil, errors.New("state: expected an absolute state directory")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("state: state directory must be a real directory")
	}
	path := filepath.Join(dir, "state.db")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("state: expected a regular state.db")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	s := &Store{db: db, dir: dir}
	unlock, err := lockInit(dir)
	if err != nil {
		db.Close()
		return nil, err
	}
	defer unlock()
	if err := s.init(filepath.Clean(root)); err != nil {
		db.Close()
		return nil, fmt.Errorf("state: initialize %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) init(root string) error {
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return fmt.Errorf("expected WAL, got %s", mode)
	}
	return s.Update(context.Background(), func(tx *Tx) error {
		var version int
		if err := tx.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		switch version {
		case 0:
			if _, err := tx.sql.Exec(schema); err != nil {
				return err
			}
			_, err := tx.sql.Exec("INSERT INTO journal_meta(id,generation_id,vfs_root) VALUES(1,?,?)", uuid.NewString(), root)
			return err
		case 1:
			var owner string
			if err := tx.sql.QueryRow("SELECT vfs_root FROM journal_meta WHERE id=1").Scan(&owner); err != nil {
				return err
			}
			if owner != root {
				return fmt.Errorf("directory already in use by VFS root %q", owner)
			}
			return nil
		default:
			return fmt.Errorf("unsupported schema version %d", version)
		}
	})
}

// Tx groups writes that become visible together. Keep network and filesystem
// work outside the callback so other writers can make progress.
type Tx struct{ sql *sql.Tx }

func (s *Store) Update(ctx context.Context, fn func(*Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(&Tx{tx}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Get(key string, dest any) (bool, error) {
	return decodeValue(s.db.QueryRow("SELECT value FROM kv_state WHERE key=?", key), dest)
}
func (tx *Tx) Get(key string, dest any) (bool, error) {
	return decodeValue(tx.sql.QueryRow("SELECT value FROM kv_state WHERE key=?", key), dest)
}
func decodeValue(row *sql.Row, dest any) (bool, error) {
	var data []byte
	err := row.Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(data, dest)
}

func (tx *Tx) Put(key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.sql.Exec("INSERT OR REPLACE INTO kv_state(key,value) VALUES(?,?)", key, data)
	return err
}

func (s *Store) Put(ctx context.Context, key string, value any) error {
	return s.Update(ctx, func(tx *Tx) error { return tx.Put(key, value) })
}

// OpenPreview never initializes the configured directory or acquires a writer
// lock. With no prior installation, all baseline tables are private to memory.
func OpenPreview(dir, root string) (*Store, error) {
	path := filepath.Join(dir, "state.db")
	info, err := os.Lstat(path)
	fresh := os.IsNotExist(err)
	if err != nil && !fresh {
		return nil, err
	}
	dsn := ":memory:"
	if !fresh {
		if !info.Mode().IsRegular() {
			return nil, errors.New("state: expected a regular state.db")
		}
		// An idle WAL database has no shared memory or log. Immutable mode avoids
		// SQLite creating either file. Read an active database through its live WAL.
		query := "mode=ro&_pragma=query_only(1)"
		if _, err := os.Stat(path + "-wal"); os.IsNotExist(err) {
			query += "&immutable=1"
		} else if err != nil {
			return nil, err
		} else if _, err := os.Stat(path + "-shm"); err != nil {
			return nil, fmt.Errorf("state: cannot preview an unrecovered WAL: %w", err)
		}
		u := url.URL{Scheme: "file", Path: path, RawQuery: query}
		dsn = u.String()
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if fresh {
		_, err = db.Exec(schema + "; PRAGMA query_only=ON")
	} else {
		var owner string
		err = db.QueryRow("SELECT vfs_root FROM journal_meta WHERE id=1").Scan(&owner)
		if err == nil && owner != root {
			err = fmt.Errorf("state: directory belongs to VFS root %q", owner)
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, dir: dir}, nil
}
