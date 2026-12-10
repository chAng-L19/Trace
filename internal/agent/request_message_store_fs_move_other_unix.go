//go:build dragonfly || freebsd || netbsd || openbsd

package agent

import "fmt"

func moveRequestMessageDirectory(sourceParent, sourceName, targetParent, targetName string) error {
	return fmt.Errorf("atomic no-replace request history move is unsupported on this platform")
}
