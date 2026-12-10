//go:build windows

package agent

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func moveRequestMessageDirectory(sourceParent, sourceName, targetParent, targetName string) error {
	source := filepath.Join(sourceParent, sourceName)
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("not an owned request history directory: %s", source)
	}
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(targetParent, targetName))
	if err != nil {
		return err
	}
	return windows.MoveFile(from, to)
}
