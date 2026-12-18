//go:build !windows

package agent

import "os"

func openSnapshotPrefetch(path string) (*os.File, error) {
	return os.Open(path)
}
