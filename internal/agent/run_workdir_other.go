//go:build !linux

package agent

import (
	"errors"
	"fmt"
	"os"
)

func checkWorkdirDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", path)
	}
	return nil
}

// Never substitute RemoveAll on platforms without the mount-safe fd traversal.
func walkStagedWorkdir(stage, name string, remove bool) error {
	return errors.New("mount-safe workdir deletion requires Linux")
}

func restoreWorkdir(staged, target string) error {
	return errors.New("mount-safe workdir restore requires Linux")
}
