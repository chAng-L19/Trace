package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func commitRunPurge(stage string) error {
	f, err := os.CreateTemp(stage, ".commit-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString("committed\n"); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(stage, "committed"))
}

// A process may stop between any two renames. The next store transaction restores an
// uncommitted closure, or finishes unlinking an already committed deletion.
// Lock files and directories outside this exact staging format are untouched.
func (s *Store) recoverRunPurgesLocked() error {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), ".run-delete-") {
			continue
		}
		stage := filepath.Join(s.root, entry.Name())
		if err := checkWorkdirDirectory(stage); err != nil {
			return err
		}
		files, err := os.ReadDir(stage)
		if err != nil {
			return err
		}
		// Validate the complete namespace, including the marker's type, before
		// reading it or changing any entry. Names never encode arbitrary paths.
		for _, file := range files {
			if !validPurgeEntry(file) {
				return fmt.Errorf("unexpected deletion staging entry: %s", filepath.Join(stage, file.Name()))
			}
		}
		committed := false
		if s.sqlite {
			committed, err = s.sqlitePurgeCommitted(stage)
			if err != nil {
				return err
			}
		} else {
			marker, e := os.ReadFile(filepath.Join(stage, "committed"))
			switch {
			case errors.Is(e, os.ErrNotExist):
			case e != nil:
				return e
			case string(marker) == "committed\n":
				committed = true
			default:
				return fmt.Errorf("invalid deletion commit marker: %s", stage)
			}
		}
		pending := false
		blockedRuns := make(map[string]bool)
		identicalRuns := make(map[string]bool)
		if !committed {
			for _, file := range files {
				if file.Type()&os.ModeSymlink != 0 {
					if runID, ok := requestMessageRunIDFromPurgeEntry(file.Name()); ok {
						blockedRuns[runID] = true
					}
					continue
				}
				runID, ok := requestMessageRunIDFromPurgeEntry(file.Name())
				if !ok || !file.IsDir() {
					continue
				}
				equal, compareErr := requestMessageDirectoriesEqual(stage, file.Name(), filepath.Join(s.root, "request_messages"), runID)
				switch {
				case compareErr == nil && equal:
					identicalRuns[runID] = true
				case compareErr == nil:
					blockedRuns[runID] = true
				case !errors.Is(compareErr, os.ErrNotExist):
					blockedRuns[runID] = true
				}
			}
		}
		for _, file := range files {
			name := file.Name()
			if runID := stagedRunID(name); blockedRuns[runID] {
				if !strings.HasSuffix(name, ".display") {
					continue
				}
				if err = os.Remove(filepath.Join(stage, name)); err != nil {
					return err
				}
				continue
			}
			if name == "committed" {
				continue
			}
			path := filepath.Join(stage, name)
			if file.Type()&os.ModeSymlink != 0 {
				if runID, ok := requestMessageRunIDFromPurgeEntry(name); ok {
					if !committed {
						blockedRuns[runID] = true
						pending = true
						slog.Warn("run deletion rollback pending; staged request history was replaced by a symlink", "path", path)
						continue
					}
					err = removeRequestMessageDirectory(filepath.Join(s.root, "request_messages", runID))
					if err == nil {
						err = removeRequestMessagePurgeSymlink(stage, name)
					}
					if err != nil {
						slog.Warn("request history symlink cleanup pending", "path", path, "committed", committed, "error", err)
						pending = true
					}
					continue
				}
			}
			if file.IsDir() {
				if runID, ok := requestMessageRunIDFromPurgeEntry(name); ok {
					target := filepath.Join(s.root, "request_messages", runID)
					if committed {
						err = removeRequestMessageDirectory(target)
						if err == nil {
							err = removeRequestMessageDirectory(path)
						}
						if err != nil {
							slog.Warn("run deletion committed; request history cleanup pending", "path", path, "error", err)
							pending = true
						}
					} else {
						if identicalRuns[runID] {
							err = removeRequestMessageDirectory(path)
						} else if blockedRuns[runID] {
							err = fmt.Errorf("request history destination contains different or unsafe data")
						} else {
							if err = ensureRequestMessageRoot(filepath.Dir(target)); err == nil {
								err = moveRequestMessageDirectory(stage, name, filepath.Dir(target), runID)
							}
						}
						if err != nil {
							blockedRuns[runID] = true
							slog.Warn("run deletion rollback pending; request history destination is occupied", "path", target, "error", err)
							pending = true
						}
					}
					continue
				}
				if !committed {
					if err = restoreWorkdir(path, filepath.Join(s.root, name)); err != nil {
						return err
					}
				} else if err = walkStagedWorkdir(stage, name, true); err != nil {
					// A committed closure stays gone. Keep its marker for retry;
					// do not make unrelated runs unreadable because a mount is busy.
					slog.Warn("run deletion committed; workdir cleanup pending", "path", path, "error", err)
					pending = true
				}
				continue
			}
			if committed || strings.HasPrefix(name, ".commit-") {
				if err = os.Remove(path); err != nil {
					return err
				}
				continue
			}
			target := filepath.Join(s.root, strings.TrimPrefix(name, "run-"))
			if strings.HasPrefix(name, "cas-") {
				target = filepath.Join(s.root, "artifacts", strings.TrimPrefix(name, "cas-"))
			}
			if err = os.Rename(path, target); err != nil {
				return err
			}
		}
		if pending {
			continue
		}
		if err = s.finishRunPurgeStage(stage, committed); err != nil {
			return err
		}
	}
	return nil
}

func stagedRunID(name string) string {
	if !strings.HasPrefix(name, "run-") {
		return ""
	}
	for _, suffix := range []string{".json", ".display"} {
		if strings.HasSuffix(name, suffix) {
			runID := strings.TrimSuffix(strings.TrimPrefix(name, "run-"), suffix)
			if validRequestMessageRunID(runID) {
				return runID
			}
		}
	}
	return ""
}

// Names are released only after stage removal is durable. A surviving old
// SQLite receipt excludes a newly allocated name before the first file move.
func (s *Store) newRunPurgeStage() (string, error) {
	for attempts := 0; attempts < 16; attempts++ {
		stage, err := os.MkdirTemp(s.root, ".run-delete-")
		if err != nil {
			return "", err
		}
		ok, err := s.admitRunPurgeStage(stage)
		if err != nil {
			return "", err
		}
		if ok {
			return stage, nil
		}
	}
	return "", fmt.Errorf("could not allocate an unused purge stage")
}

func (s *Store) admitRunPurgeStage(stage string) (bool, error) {
	if !s.sqlite {
		return true, nil
	}
	committed, err := s.sqlitePurgeCommitted(stage)
	if err != nil {
		return false, errors.Join(err, os.Remove(stage))
	}
	if !committed {
		return true, nil
	}
	// The new directory is still empty. Never move new data into a name whose
	// authority belongs to an earlier transaction.
	return false, s.finishRunPurgeStage(stage, false)
}

func (s *Store) finishRunPurgeStage(stage string, committed bool) error {
	if runtime.GOOS == "linux" {
		if err := syncStoreDirectory(stage); err != nil {
			return err
		}
	}
	if s.sqlite || runtime.GOOS == "linux" {
		artifacts := filepath.Join(s.root, "artifacts")
		if _, err := os.Stat(artifacts); err == nil {
			if err = syncStoreDirectory(artifacts); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if committed && !s.sqlite {
		if err := os.Remove(filepath.Join(stage, "committed")); err != nil {
			return err
		}
	}
	if err := os.Remove(stage); err != nil {
		return err
	}
	if s.sqlite || runtime.GOOS == "linux" {
		if err := syncStoreDirectory(s.root); err != nil {
			return err
		}
	}
	if s.sqlite {
		db, err := s.sqliteDB()
		if err != nil {
			return err
		}
		if _, err = db.Exec("DELETE FROM purge_commits WHERE stage=?", filepath.Base(stage)); err != nil {
			return err
		}
	}
	return nil
}

func validPurgeEntry(file os.DirEntry) bool {
	name := file.Name()
	if file.Type()&os.ModeSymlink != 0 {
		_, requestHistory := requestMessageRunIDFromPurgeEntry(name)
		return requestHistory
	}
	if file.IsDir() {
		_, requestHistory := requestMessageRunIDFromPurgeEntry(name)
		return (strings.HasPrefix(name, workdirPrefix) && validPurgeHex(strings.TrimPrefix(name, workdirPrefix), 16)) || requestHistory
	}
	if !file.Type().IsRegular() {
		return false
	}
	switch {
	case name == "committed", strings.HasPrefix(name, ".commit-"):
		return true
	case strings.HasPrefix(name, "cas-"):
		return validPurgeHex(name[len("cas-"):], 32)
	case strings.HasPrefix(name, "run-"):
		ext := filepath.Ext(name)
		return (ext == ".json" || ext == ".display") && validPurgeHex(strings.TrimSuffix(name[len("run-"):], ext), 16)
	}
	return false
}
