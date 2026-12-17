//go:build !linux

package connector

import (
	"errors"
	"os"
)

func publishGitDirectory(_ *os.Root, _, _ string) error {
	return errors.New("atomic offline Git publication requires Linux")
}
