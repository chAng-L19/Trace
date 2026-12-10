//go:build darwin

package agent

import (
	"fmt"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/unix"
)

func moveRequestMessageDirectory(sourceParent, sourceName, targetParent, targetName string) error {
	source, err := openRequestMessageDirectory(sourceParent)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := openRequestMessageDirectory(targetParent)
	if err != nil {
		return err
	}
	defer target.Close()
	var info unix.Stat_t
	if err = unix.Fstatat(int(source.Fd()), sourceName, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("not an owned request history directory: %s", filepath.Join(sourceParent, sourceName))
	}
	oldName, err := unix.BytePtrFromString(sourceName)
	if err != nil {
		return err
	}
	newName, err := unix.BytePtrFromString(targetName)
	if err != nil {
		return err
	}
	const renameExclusive = 0x4
	_, _, errno := unix.Syscall6(unix.SYS_RENAMEATX_NP, source.Fd(), uintptr(unsafe.Pointer(oldName)), target.Fd(), uintptr(unsafe.Pointer(newName)), renameExclusive, 0)
	if errno != 0 {
		return errno
	}
	if err = target.Sync(); err != nil {
		return err
	}
	return source.Sync()
}
