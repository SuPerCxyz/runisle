//go:build unix

package connector

import (
	"os"
	"syscall"
)

const scanOpenFlags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
