//go:build !unix

package connector

import "os"

const scanOpenFlags = os.O_RDONLY
