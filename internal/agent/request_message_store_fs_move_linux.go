//go:build linux

package agent

import (
	"fmt"
	"path/filepath"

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
	var sourceInfo unix.Stat_t
	if err = unix.Fstatat(int(source.Fd()), sourceName, &sourceInfo, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if sourceInfo.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("not an owned request history directory: %s", filepath.Join(sourceParent, sourceName))
	}
	if err = unix.Renameat2(int(source.Fd()), sourceName, int(target.Fd()), targetName, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	if err = target.Sync(); err != nil {
		return err
	}
	return source.Sync()
}
