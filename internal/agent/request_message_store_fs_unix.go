//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package agent

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func writeRequestMessageFile(rootPath, runID, hash string, raw []byte, syncParents bool) error {
	root, history, run, historyCreated, runCreated, err := openRequestMessageRunDirectory(rootPath, runID, true)
	if err != nil {
		return err
	}
	defer root.Close()
	defer history.Close()
	defer run.Close()
	if syncParents {
		if err = root.Sync(); err != nil {
			return err
		}
		if err = history.Sync(); err != nil {
			return err
		}
	} else {
		if runCreated {
			if err = history.Sync(); err != nil {
				return err
			}
		}
		if historyCreated {
			if err = root.Sync(); err != nil {
				return err
			}
		}
	}
	if existing, readErr := readRequestMessageAt(int(run.Fd()), hash); readErr == nil {
		if !bytes.Equal(existing, raw) {
			return fmt.Errorf("request message content hash mismatch: %s", hash)
		}
		if syncParents || runCreated {
			return run.Sync()
		}
		return nil
	} else if !errors.Is(readErr, unix.ENOENT) {
		return readErr
	}
	var nonce [12]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	temporary := ".request-message-" + hex.EncodeToString(nonce[:])
	fd, err := unix.Openat(int(run.Fd()), temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), temporary)
	defer unix.Unlinkat(int(run.Fd()), temporary, 0)
	if _, err = file.Write(raw); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = unix.Linkat(int(run.Fd()), temporary, int(run.Fd()), hash, 0); err != nil {
		if errors.Is(err, unix.EEXIST) {
			existing, readErr := readRequestMessageAt(int(run.Fd()), hash)
			if readErr == nil && bytes.Equal(existing, raw) {
				return run.Sync()
			}
		}
		return err
	}
	return run.Sync()
}

func readRequestMessageFile(rootPath, runID, hash string) ([]byte, error) {
	root, history, run, _, _, err := openRequestMessageRunDirectory(rootPath, runID, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	defer history.Close()
	defer run.Close()
	return readRequestMessageAt(int(run.Fd()), hash)
}

func readRequestMessageAt(directoryFD int, name string) ([]byte, error) {
	fd, err := unix.Openat(directoryFD, name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var info unix.Stat_t
	if err = unix.Fstat(fd, &info); err != nil {
		return nil, err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, fmt.Errorf("request history entry is not a regular file: %s", name)
	}
	// The opened regular file already supplies its exact committed size. Avoid
	// ReadAll repeatedly growing and copying large request-message payloads.
	raw := make([]byte, info.Size+1)
	n, err := io.ReadFull(file, raw)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return raw[:n], nil
	}
	if err != nil {
		return nil, err
	}
	// External changes remain visible to the caller's content-hash check.
	tail, err := io.ReadAll(file)
	return append(raw[:n], tail...), err
}

func pruneRequestMessageFiles(rootPath, runID string, used map[string]bool) error {
	root, history, run, _, _, err := openRequestMessageRunDirectory(rootPath, runID, false)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	defer history.Close()
	entries, err := run.ReadDir(-1)
	if err != nil {
		run.Close()
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		var info unix.Stat_t
		if err = unix.Fstatat(int(run.Fd()), name, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			run.Close()
			return err
		}
		if info.Mode&unix.S_IFMT != unix.S_IFREG || (!validPurgeHex(name, 32) && !strings.HasPrefix(name, ".request-message-")) {
			run.Close()
			return fmt.Errorf("unexpected request history entry: %s", filepath.Join(rootPath, "request_messages", runID, name))
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".request-message-") || !used[name] {
			if err = unix.Unlinkat(int(run.Fd()), name, 0); err != nil {
				run.Close()
				return err
			}
		}
	}
	if err = run.Sync(); err != nil {
		run.Close()
		return err
	}
	if err = run.Close(); err != nil {
		return err
	}
	if len(used) == 0 {
		if err = unix.Unlinkat(int(history.Fd()), runID, unix.AT_REMOVEDIR); err != nil {
			return err
		}
		return history.Sync()
	}
	return nil
}

func openRequestMessageRunDirectory(rootPath, runID string, create bool) (root, history, run *os.File, historyCreated, runCreated bool, err error) {
	if !validRequestMessageRunID(runID) {
		return nil, nil, nil, false, false, fmt.Errorf("invalid request message run id")
	}
	root, err = openRequestMessageDirectory(rootPath)
	if err != nil {
		return nil, nil, nil, false, false, err
	}
	if create {
		err = unix.Mkdirat(int(root.Fd()), "request_messages", 0o700)
		if err == nil {
			historyCreated = true
		} else if !errors.Is(err, unix.EEXIST) {
			root.Close()
			return nil, nil, nil, false, false, err
		}
	}
	fd, openErr := unix.Openat(int(root.Fd()), "request_messages", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if openErr != nil {
		root.Close()
		return nil, nil, nil, false, false, openErr
	}
	history = os.NewFile(uintptr(fd), "request_messages")
	if create {
		err = unix.Mkdirat(int(history.Fd()), runID, 0o700)
		if err == nil {
			runCreated = true
		} else if !errors.Is(err, unix.EEXIST) {
			root.Close()
			history.Close()
			return nil, nil, nil, false, false, err
		}
	}
	runFD, openErr := unix.Openat(int(history.Fd()), runID, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if openErr != nil {
		root.Close()
		history.Close()
		return nil, nil, nil, false, false, openErr
	}
	run = os.NewFile(uintptr(runFD), runID)
	return root, history, run, historyCreated, runCreated, nil
}

func ensureRequestMessageRoot(path string) error {
	parent, err := openRequestMessageDirectory(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer parent.Close()
	name := filepath.Base(path)
	err = unix.Mkdirat(int(parent.Fd()), name, 0o700)
	created := err == nil
	if err != nil && !errors.Is(err, unix.EEXIST) {
		return err
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	if err = unix.Close(fd); err != nil {
		return err
	}
	if created {
		return parent.Sync()
	}
	return nil
}

func requestMessageDirectoriesEqual(sourceParent, sourceName, targetParent, targetName string) (bool, error) {
	source, err := openRequestMessageDirectory(sourceParent)
	if err != nil {
		return false, err
	}
	defer source.Close()
	target, err := openRequestMessageDirectory(targetParent)
	if err != nil {
		return false, err
	}
	defer target.Close()
	sourceFD, err := unix.Openat(int(source.Fd()), sourceName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	sourceDir := os.NewFile(uintptr(sourceFD), sourceName)
	defer sourceDir.Close()
	targetFD, err := unix.Openat(int(target.Fd()), targetName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	targetDir := os.NewFile(uintptr(targetFD), targetName)
	defer targetDir.Close()
	readEntries := func(directory *os.File) (map[string][]byte, error) {
		entries, readErr := directory.ReadDir(-1)
		if readErr != nil {
			return nil, readErr
		}
		contents := make(map[string][]byte, len(entries))
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".request-message-") {
				continue
			}
			if !validPurgeHex(name, 32) {
				return nil, fmt.Errorf("unexpected request history entry: %s", name)
			}
			content, contentErr := readRequestMessageAt(int(directory.Fd()), name)
			if contentErr != nil {
				return nil, contentErr
			}
			contents[name] = content
		}
		return contents, nil
	}
	sourceFiles, err := readEntries(sourceDir)
	if err != nil {
		return false, err
	}
	targetFiles, err := readEntries(targetDir)
	if err != nil {
		return false, err
	}
	if len(sourceFiles) > len(targetFiles) {
		return false, nil
	}
	for name, content := range sourceFiles {
		if !bytes.Equal(content, targetFiles[name]) {
			return false, nil
		}
	}
	return true, nil
}

func removeRequestMessageDirectory(dir string) error {
	parentPath, name := filepath.Dir(dir), filepath.Base(dir)
	parent, err := openRequestMessageDirectory(parentPath)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer parent.Close()
	var info unix.Stat_t
	if err = unix.Fstatat(int(parent.Fd()), name, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return parent.Sync()
		}
		return err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("not an owned request history directory: %s", dir)
	}
	childFD, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	child := os.NewFile(uintptr(childFD), dir)
	entries, err := child.ReadDir(-1)
	if err != nil {
		child.Close()
		return err
	}
	for _, entry := range entries {
		var entryInfo unix.Stat_t
		if err = unix.Fstatat(childFD, entry.Name(), &entryInfo, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			child.Close()
			return err
		}
		if entryInfo.Mode&unix.S_IFMT != unix.S_IFREG || !validRequestMessageFileName(entry.Name()) {
			child.Close()
			return fmt.Errorf("unexpected request history entry: %s", filepath.Join(dir, entry.Name()))
		}
	}
	for _, entry := range entries {
		if err = unix.Unlinkat(childFD, entry.Name(), 0); err != nil {
			child.Close()
			return err
		}
	}
	if err = child.Close(); err != nil {
		return err
	}
	if err = unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR); err != nil {
		return err
	}
	return parent.Sync()
}

func removeRequestMessagePurgeSymlink(parentPath, name string) error {
	parent, err := openRequestMessageDirectory(parentPath)
	if err != nil {
		return err
	}
	defer parent.Close()
	var info unix.Stat_t
	if err = unix.Fstatat(int(parent.Fd()), name, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFLNK {
		return fmt.Errorf("request history purge entry is not a symlink: %s", filepath.Join(parentPath, name))
	}
	if err = unix.Unlinkat(int(parent.Fd()), name, 0); err != nil {
		return err
	}
	return parent.Sync()
}

func openRequestMessageDirectory(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
