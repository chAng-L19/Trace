package agent

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The reserved namespace belongs to the Store, not the process cwd or a tool
// installation. No user path, goal, worker label or historical file is an owner.
const workdirPrefix = "work-"

func validPurgeHex(s string, bytes int) bool {
	if len(s) != 2*bytes {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (s *Store) workdirPath(id string) (string, error) {
	if !validPurgeHex(id, 16) {
		return "", fmt.Errorf("invalid workdir run ID %q", id)
	}
	return filepath.Abs(filepath.Join(s.root, workdirPrefix+id))
}

func (s *Store) ensureRunWorkdir(id string) (string, error) {
	path, err := s.workdirPath(id)
	if err != nil {
		return "", err
	}
	if err = os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err = checkWorkdirDirectory(path); err != nil {
		return "", err
	}
	return path, nil
}

// Keep scratch files under the existing Run owner so purge needs no second ledger.
func (s *Store) ensureRunProcessDirectories(id string) (string, string, error) {
	dir, err := s.ensureRunWorkdir(id)
	if err != nil {
		return "", "", err
	}
	temp := filepath.Join(dir, ".trace-tmp")
	if err = os.Mkdir(temp, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", "", err
	}
	if err = checkWorkdirDirectory(temp); err != nil {
		return "", "", err
	}
	return dir, temp, nil
}

func runTempEnvironment(temp string) []string {
	return []string{"TMPDIR=" + temp, "TMP=" + temp, "TEMP=" + temp}
}

func (s *Store) runFilePath(id, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("path is required")
	}
	if filepath.IsAbs(path) {
		return path, nil
	}
	dir, err := s.ensureRunWorkdir(id)
	if err != nil {
		return "", err
	}
	return dir + string(os.PathSeparator) + path, nil
}

// Keep the OS component order for I/O. filepath.Abs/Join would collapse '..'
// before the kernel can follow an earlier symlink.
func absoluteFileAccessPath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return cwd + string(os.PathSeparator) + path, nil
}
