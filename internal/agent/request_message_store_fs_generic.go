//go:build aix || solaris || windows

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func ensureRequestMessageRoot(path string) error {
	exists, err := requestMessageRootExists(path)
	if err != nil || exists {
		return err
	}
	if err = os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if _, err = requestMessageRootExists(path); err != nil {
		return err
	}
	return syncRequestMessageDirectory(filepath.Dir(path))
}

func writeRequestMessageFile(root, runID, hash string, raw []byte, syncParents bool) error {
	if !validRequestMessageRunID(runID) {
		return fmt.Errorf("invalid request message run id")
	}
	requestRoot := filepath.Join(root, "request_messages")
	if err := ensureRequestMessageRoot(requestRoot); err != nil {
		return err
	}
	dir := filepath.Join(requestRoot, runID)
	dirExists, err := requestMessageRootExists(dir)
	if err != nil {
		return err
	}
	if !dirExists {
		if err = os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if _, err = requestMessageRootExists(dir); err != nil {
			return err
		}
		if !syncParents {
			if err = syncRequestMessageDirectory(requestRoot); err != nil {
				return err
			}
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("not an owned request history directory: %s", dir)
	}
	if syncParents {
		for _, directory := range []string{root, requestRoot} {
			if err = syncRequestMessageDirectory(directory); err != nil {
				return err
			}
		}
	}
	path := filepath.Join(dir, hash)
	if existing, readErr := readRegularFile(path); readErr == nil {
		if !bytes.Equal(existing, raw) {
			return fmt.Errorf("request message content hash mismatch: %s", hash)
		}
		if syncParents {
			return syncRequestMessageDirectory(dir)
		}
		return nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	file, err := os.CreateTemp(dir, ".request-message-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if _, err = file.Write(raw); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Link(temporary, path); err != nil {
		if existing, readErr := readRegularFile(path); readErr == nil && bytes.Equal(existing, raw) {
			return syncRequestMessageDirectory(dir)
		}
		return err
	}
	return syncRequestMessageDirectory(dir)
}

func syncRequestMessageDirectory(path string) error {
	// Windows cannot sync a directory opened read-only; message files are synced before linking.
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func readRequestMessageFile(root, runID, hash string) ([]byte, error) {
	if !validRequestMessageRunID(runID) {
		return nil, fmt.Errorf("invalid request message run id")
	}
	dir := filepath.Join(root, "request_messages", runID)
	for _, path := range []string{filepath.Join(root, "request_messages"), dir} {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("not an owned request history directory: %s", path)
		}
	}
	return readRegularFile(filepath.Join(dir, hash))
}

func readRegularFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("request history entry is not a regular file: %s", path)
	}
	return os.ReadFile(path)
}

func pruneRequestMessageFiles(root, runID string, used map[string]bool) error {
	if !validRequestMessageRunID(runID) {
		return fmt.Errorf("invalid request message run id")
	}
	requestRoot := filepath.Join(root, "request_messages")
	rootInfo, err := os.Lstat(requestRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("not an owned request history directory: %s", requestRoot)
	}
	dir := filepath.Join(requestRoot, runID)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("not an owned request history directory: %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || (!validPurgeHex(name, 32) && !strings.HasPrefix(name, ".request-message-")) {
			return fmt.Errorf("unexpected request history entry: %s", path)
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".request-message-") || !used[name] {
			if err = os.Remove(filepath.Join(dir, name)); err != nil {
				return err
			}
		}
	}
	if len(used) == 0 {
		return os.Remove(dir)
	}
	return nil
}

func requestMessageDirectoriesEqual(sourceParent, sourceName, targetParent, targetName string) (bool, error) {
	sourcePath := filepath.Join(sourceParent, sourceName)
	targetPath := filepath.Join(targetParent, targetName)
	sourceInfo, err := os.Lstat(sourcePath)
	if err != nil {
		return false, err
	}
	targetInfo, err := os.Lstat(targetPath)
	if err != nil {
		return false, err
	}
	if !sourceInfo.IsDir() || sourceInfo.Mode()&os.ModeSymlink != 0 || !targetInfo.IsDir() || targetInfo.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("request history conflict contains a non-directory")
	}
	sourceEntries, err := os.ReadDir(sourcePath)
	if err != nil {
		return false, err
	}
	targetEntries, err := os.ReadDir(targetPath)
	if err != nil {
		return false, err
	}
	sourceFiles := make([]os.DirEntry, 0, len(sourceEntries))
	targetFiles := make([]os.DirEntry, 0, len(targetEntries))
	for _, entry := range sourceEntries {
		if !strings.HasPrefix(entry.Name(), ".request-message-") {
			sourceFiles = append(sourceFiles, entry)
		}
	}
	for _, entry := range targetEntries {
		if !strings.HasPrefix(entry.Name(), ".request-message-") {
			targetFiles = append(targetFiles, entry)
		}
	}
	if len(sourceFiles) > len(targetFiles) {
		return false, nil
	}
	targetNames := make(map[string]bool, len(targetFiles))
	for _, entry := range targetFiles {
		targetNames[entry.Name()] = true
	}
	for _, sourceEntry := range sourceFiles {
		if !targetNames[sourceEntry.Name()] {
			return false, nil
		}
		sourceBytes, err := readRegularFile(filepath.Join(sourcePath, sourceEntry.Name()))
		if err != nil {
			return false, err
		}
		targetBytes, err := readRegularFile(filepath.Join(targetPath, sourceEntry.Name()))
		if err != nil {
			return false, err
		}
		if !bytes.Equal(sourceBytes, targetBytes) {
			return false, nil
		}
	}
	return true, nil
}

func removeRequestMessageDirectory(dir string) error {
	parent := filepath.Dir(dir)
	parentInfo, err := os.Lstat(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !parentInfo.IsDir() || parentInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("not an owned request history parent: %s", parent)
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("not an owned request history directory: %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !entry.Type().IsRegular() || !validRequestMessageFileName(entry.Name()) {
			return fmt.Errorf("unexpected request history entry: %s", filepath.Join(dir, entry.Name()))
		}
	}
	for _, entry := range entries {
		if err = os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}

func removeRequestMessagePurgeSymlink(parentPath, name string) error {
	path := filepath.Join(parentPath, name)
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("request history purge entry is not a symlink: %s", path)
	}
	return os.Remove(path)
}
