package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Pin each parent by descriptor. NO_XDEV includes bind mounts with the same
// st_dev; lstat/WalkDir followed by RemoveAll would re-resolve checked paths.
func openWorkdirAt(parent *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat2(int(parent.Fd()), name, &unix.OpenHow{
		Flags:   unix.O_DIRECTORY | unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	path := filepath.Join(parent.Name(), name)
	if err != nil {
		return nil, &os.PathError{Op: "open workdir", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

func checkWorkdirDirectory(path string) error {
	root, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := openWorkdirAt(root, filepath.Base(path))
	if err != nil {
		return err
	}
	return dir.Close()
}

// Before the commit, inspect without unlinking. After the commit, enforce the
// same boundary at every unlink. A permission/mount error leaves the stage.
func walkStagedWorkdir(stage, name string, remove bool) error {
	root, err := os.Open(filepath.Dir(stage))
	if err != nil {
		return err
	}
	defer root.Close()
	parent, err := openWorkdirAt(root, filepath.Base(stage))
	if err != nil {
		return err
	}
	defer parent.Close()
	return walkWorkdirAt(parent, name, true, remove)
}

func walkWorkdirAt(parent *os.File, name string, top, remove bool) error {
	dir, err := openWorkdirAt(parent, name)
	if err != nil {
		if top || !(errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP)) {
			return err
		}
		// Only unlink the directory entry itself (including dangling symlinks).
		if !remove {
			return nil
		}
		return unlinkWorkdirAt(parent, name, 0)
	}
	defer dir.Close()
	for {
		names, err := dir.Readdirnames(128)
		for _, child := range names {
			if err := walkWorkdirAt(dir, child, false, remove); err != nil {
				return err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if !remove {
		return nil
	}
	return unlinkWorkdirAt(parent, name, unix.AT_REMOVEDIR)
}

func unlinkWorkdirAt(parent *os.File, name string, flags int) error {
	if err := unix.Unlinkat(int(parent.Fd()), name, flags); err != nil {
		return &os.PathError{Op: "unlink workdir entry", Path: filepath.Join(parent.Name(), name), Err: err}
	}
	return nil
}

func restoreWorkdir(staged, target string) error {
	if err := unix.Renameat2(unix.AT_FDCWD, staged, unix.AT_FDCWD, target, unix.RENAME_NOREPLACE); err != nil {
		return fmt.Errorf("restore %s to %s: %w", staged, target, err)
	}
	return nil
}
