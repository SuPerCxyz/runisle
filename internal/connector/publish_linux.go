//go:build linux

package connector

import (
	"os"

	"golang.org/x/sys/unix"
)

func publishGitDirectory(parent *os.Root, staged, name string) error {
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	// The destination may have appeared after the initial check.
	return unix.Renameat2(int(dir.Fd()), staged, int(dir.Fd()), name, unix.RENAME_NOREPLACE)
}
