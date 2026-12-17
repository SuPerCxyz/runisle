//go:build !linux

package connector

import (
	"context"
	"errors"
	"io/fs"
	"os"
)

var errUnsupportedRegistration = errors.New("trusted Connector registration requires Linux openat2 and statx birth times; use explicit sync on unsupported systems")

func (d *directoryGrant) access(create bool) (*os.Root, *os.File, error) {
	return nil, nil, errUnsupportedRegistration
}
func inspectBoundEntry(root *os.Root, name string, entry fs.DirEntry) error {
	return errUnsupportedRegistration
}
func localInputDigest(ctx context.Context, root *os.Root, policy Policy) (string, error) {
	return "", errUnsupportedRegistration
}
func openBoundRegular(root *os.Root, name string, expected fs.FileInfo) (*os.File, error) {
	return nil, errUnsupportedRegistration
}
