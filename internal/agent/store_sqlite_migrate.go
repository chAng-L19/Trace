package agent

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// MigrateStoreToSQLite is explicit and offline: callers must stop execution
// owners first. It takes every Run lock as well as the cross-process Store lock.
// JSON is never dual-written; once the database is published it is authoritative.
// The old snapshots remain an immutable migration-time backup, not a rollback
// of subsequent commits. ExportSQLiteSnapshots is the current-state exit path.
func MigrateStoreToSQLite(root string) error {
	return migrateStoreToSQLite(root, nil)
}

func migrateStoreToSQLite(root string, beforePublish func() error) error {
	s, err := NewStore(root)
	if err != nil {
		return err
	}
	defer s.Close()
	if s.sqlite {
		return fmt.Errorf("store is already SQLite")
	}
	unlock, err := s.acquireStoreLock()
	if err != nil {
		return err
	}
	defer unlock()
	// acquireStoreLock has recovered JSON purges. A committed stage may remain
	// when workdir cleanup is pending; SQLite has no receipt for that deletion.
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), ".run-delete-") {
			return fmt.Errorf("SQLite migration deferred: JSON purge cleanup pending in %s; JSON remains authoritative", entry.Name())
		}
	}
	f, err := os.CreateTemp(root, ".sqlite-migration-*.tmp")
	if err != nil {
		return err
	}
	path := f.Name()
	if err = f.Close(); err != nil {
		return err
	}
	preserveCandidate := false
	defer func() {
		if !preserveCandidate {
			os.Remove(path)
		}
	}()
	db, err := openSQLite(path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err = db.Exec(`
 PRAGMA journal_mode=DELETE;
 CREATE TABLE runs(id TEXT PRIMARY KEY,run BLOB NOT NULL,state BLOB NOT NULL,observation BLOB NOT NULL,result_override BLOB);
 CREATE TABLE events(run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,sequence INTEGER NOT NULL CHECK(sequence>0),body BLOB NOT NULL,PRIMARY KEY(run_id,sequence)) WITHOUT ROWID;
 CREATE TABLE purge_commits(stage TEXT PRIMARY KEY);
 CREATE TABLE migration_json_pending(id TEXT PRIMARY KEY, digest BLOB NOT NULL);
 PRAGMA user_version=2;`); err != nil {
		return err
	}
	if _, err = db.Exec(displaySchemaSQL); err != nil {
		return err
	}
	if err = ensureSQLiteControlSchema(db, 2); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var imported []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		snap, digest, e := readMigrationJSON(root, id)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		// Non-Run JSON shares this directory. Lock only an imported identity,
		// retaining all such execution locks until the authority switch finishes.
		release, e := s.AcquireRunLock(id)
		if e != nil {
			return e
		}
		defer release()
		previous := 0
		for _, event := range snap.Events {
			if event.Sequence <= previous || event.Sequence > snap.Run.EventSeq {
				return fmt.Errorf("SQLite migration rejected run %s: events must have strictly increasing positive sequences within cursor %d (previous=%d, sequence=%d); JSON unchanged", id, snap.Run.EventSeq, previous, event.Sequence)
			}
			previous = event.Sequence
		}
		if err = sqliteWriteSnapshot(tx, snap); err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO migration_json_pending(id,digest) VALUES(?,?)", id, digest); err != nil {
			return err
		}
		imported = append(imported, id)
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	var mode string
	if err = db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return fmt.Errorf("SQLite WAL unavailable: %s", mode)
	}
	if err = db.Close(); err != nil {
		return err
	}
	f, err = os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	backup := filepath.Join(root, "sqlite-migration-json-backup")
	if err = prepareMigrationBackupDir(backup); err != nil {
		return err
	}
	for _, id := range imported {
		target := filepath.Join(backup, id+".json")
		if _, e := os.Lstat(target); e == nil {
			return fmt.Errorf("migration backup already exists: %s: %w", target, os.ErrExist)
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	marker, err := os.CreateTemp(root, ".sqlite-marker-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(marker.Name())
	_, err = marker.WriteString(filepath.Base(path) + "\n")
	if err == nil {
		err = marker.Sync()
	}
	ce := marker.Close()
	if err != nil {
		return err
	}
	if ce != nil {
		return ce
	}
	if err = os.Rename(marker.Name(), filepath.Join(root, sqliteStoreMarker)); err != nil {
		return err
	}
	preserveCandidate = true
	if err = syncStoreDirectory(root); err != nil {
		return err
	}
	if beforePublish != nil {
		if err = beforePublish(); err != nil {
			return err
		}
	}
	// Publication is the only authority switch. On interruption before this
	// rename JSON is untouched; afterwards JSON is ignored even if archival fails.
	if err = os.Rename(path, filepath.Join(root, sqliteStoreName)); err != nil {
		return err
	}
	if err = syncStoreDirectory(root); err != nil {
		return err
	}
	if err = finishSQLiteMigrationArchive(root); err != nil {
		return fmt.Errorf("SQLite authoritative; JSON archive pending: %w", err)
	}
	return nil
}

// A durable marker names the fully synced candidate. Recovery completes the
// authority switch, never silently rolls back to old JSON. Once published, a
// missing database plus missing candidate is corruption and must fail closed.
func recoverSQLiteMigration(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, sqliteStoreMarker))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	name := strings.TrimSpace(string(raw))
	if name == "sqlite-v1" {
		if _, err = os.Stat(filepath.Join(root, sqliteStoreName)); err != nil {
			return fmt.Errorf("legacy SQLite authority missing database: %w", err)
		}
	} else {
		if filepath.Base(name) != name || !strings.HasPrefix(name, ".sqlite-migration-") || !strings.HasSuffix(name, ".tmp") {
			return fmt.Errorf("invalid SQLite authority marker")
		}
		if _, err = os.Stat(filepath.Join(root, sqliteStoreName)); os.IsNotExist(err) {
			if err = os.Rename(filepath.Join(root, name), filepath.Join(root, sqliteStoreName)); err != nil {
				return fmt.Errorf("recover SQLite authority from candidate: %w", err)
			}
			if err = syncStoreDirectory(root); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	// The DB is authoritative. An archive collision must remain visible and
	// retryable, not turn an otherwise readable SQLite store into an outage.
	if err = finishSQLiteMigrationArchive(root); err != nil {
		slog.Warn("SQLite authoritative; JSON archive pending", "error", err)
	}
	return nil
}

func prepareMigrationBackupDir(backup string) error {
	if err := os.Mkdir(backup, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(backup)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("migration backup is not a directory: %s", backup)
	}
	return nil
}

// Check the opened descriptor, not the earlier ReadDir entry. On Unix the
// open itself cannot block on a FIFO or follow a substituted symlink.
func openRegularMigrationJSON(path string, archive bool) (*os.File, os.FileInfo, error) {
	f, err := openMigrationFile(path, archive)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("migration requires a regular snapshot: %s", path)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func readMigrationJSON(root, id string) (Snapshot, []byte, error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return Snapshot{}, nil, os.ErrNotExist
	}
	f, _, err := openRegularMigrationJSON(filepath.Join(root, id+".json"), false)
	if err != nil {
		return Snapshot{}, nil, err
	}
	defer f.Close()
	h := sha256.New()
	var snap Snapshot
	if err = decodeSnapshot(io.TeeReader(f, h), &snap); err != nil {
		return Snapshot{}, nil, err
	}
	if snap.Run.ID == "" {
		return Snapshot{}, nil, os.ErrNotExist
	}
	if snap.Run.ID != id {
		return Snapshot{}, nil, fmt.Errorf("snapshot identity mismatch: %s", id)
	}
	return snap, h.Sum(nil), nil
}

// Both paths may exist after a crash; the backup must then be the same inode.
// Only retire the SQL receipt after both directory changes are durable.
func archiveMigrationJSON(root, backup, id string, digest []byte) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) || filepath.VolumeName(id) != "" {
		return fmt.Errorf("invalid migration archive member %q", id)
	}
	source, target := filepath.Join(root, id+".json"), filepath.Join(backup, id+".json")
	f, original, err := openRegularMigrationJSON(source, true)
	moved := errors.Is(err, os.ErrNotExist)
	if moved {
		f, original, err = openRegularMigrationJSON(target, true)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), digest) {
		return fmt.Errorf("migration archive content differs from imported JSON: %s", f.Name())
	}
	if !moved {
		if err = os.Link(source, target); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	linked, err := os.Lstat(target)
	if err != nil {
		return err
	}
	if !sameGeneration(original, linked) {
		return fmt.Errorf("migration backup already exists or changed: %s: %w", target, os.ErrExist)
	}
	if err = f.Chmod(0400); err != nil {
		return err
	}
	if err = syncStoreDirectory(backup); err != nil {
		return err
	}
	if !moved {
		current, e := os.Lstat(source)
		if e != nil {
			return e
		}
		if !sameGeneration(original, current) {
			return fmt.Errorf("migration source changed: %s", source)
		}
		if err = os.Remove(source); err != nil {
			return err
		}
	}
	if err = os.Remove(filepath.Join(root, id+".display")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncStoreDirectory(root)
}

func finishSQLiteMigrationArchive(root string) error {
	db, err := openSQLite(filepath.Join(root, sqliteStoreName), false)
	if err != nil {
		return err
	}
	defer db.Close()
	var manifest bool
	if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='migration_json_pending')").Scan(&manifest); err != nil {
		return err
	}
	if !manifest {
		return errors.New("no original JSON archive manifest; leaving legacy sources untouched")
	}
	rows, err := db.Query("SELECT id,digest FROM migration_json_pending ORDER BY id")
	if err != nil {
		return err
	}
	type member struct {
		id     string
		digest []byte
	}
	var pending []member
	for rows.Next() {
		var row member
		if err = rows.Scan(&row.id, &row.digest); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, row)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err = rows.Close(); err != nil || len(pending) == 0 {
		return err
	}
	backup := filepath.Join(root, "sqlite-migration-json-backup")
	if err = prepareMigrationBackupDir(backup); err != nil {
		return err
	}
	var failures error
	for _, row := range pending {
		if err = archiveMigrationJSON(root, backup, row.id, row.digest); err == nil {
			_, err = db.Exec("DELETE FROM migration_json_pending WHERE id=?", row.id)
		}
		if err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}

func syncStoreDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

// ExportSQLiteSnapshots publishes detached JSON into a new directory, never
// switches the live backend. CAS/inputs must accompany these snapshots when
// an operator constructs a rollback root; missing CAS still fails the Judge.
func (s *Store) ExportSQLiteSnapshots(destination string) error {
	if !s.sqlite {
		return fmt.Errorf("store is not SQLite")
	}
	unlock, err := s.acquireStoreLock()
	if err != nil {
		return err
	}
	defer unlock()
	ids, err := s.sqliteIDs()
	if err != nil {
		return err
	}
	for _, id := range ids {
		release, e := s.AcquireRunLock(id)
		if e != nil {
			return e
		}
		defer release()
	}
	if err = os.Mkdir(destination, 0700); err != nil {
		return err
	}
	for _, id := range ids {
		snap, e := s.sqliteLoad(id)
		if e != nil {
			return e
		}
		raw, e := json.Marshal(snap)
		if e != nil {
			return e
		}
		f, e := os.OpenFile(filepath.Join(destination, id+".json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		_, e = f.Write(raw)
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
	}
	return syncStoreDirectory(destination)
}

func (s *Store) sqliteCommitPurge(stage string, ids []string) error {
	db, err := s.sqliteDB()
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err = tx.Exec("DELETE FROM runs WHERE id=?", id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("INSERT INTO purge_commits(stage) VALUES(?)", filepath.Base(stage)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) sqlitePurgeCommitted(stage string) (bool, error) {
	db, err := s.sqliteDB()
	if err != nil {
		return false, err
	}
	var name string
	err = db.QueryRow("SELECT stage FROM purge_commits WHERE stage=?", filepath.Base(stage)).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}
