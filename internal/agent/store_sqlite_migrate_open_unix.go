//go:build unix

package agent

import (
	"os"
	"syscall"
)

func openMigrationFile(path string, _ bool) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
