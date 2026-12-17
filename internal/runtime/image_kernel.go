package runtime

import (
	"encoding/binary"
	"io"
)

const (
	VMKernelMin = 1 << 20
	VMKernelMax = 128 << 20
)

// ValidImageKernel checks the executable envelope without parsing kernel sections.
func ValidImageKernel(r io.ReaderAt, size int64) bool {
	var h [64]byte
	if size < VMKernelMin || size > VMKernelMax {
		return false
	}
	if _, err := r.ReadAt(h[:], 0); err != nil {
		return false
	}
	le := binary.LittleEndian
	if string(h[:7]) != "\x7fELF\x02\x01\x01" || le.Uint16(h[16:]) != 2 || le.Uint16(h[18:]) != 62 || le.Uint32(h[20:]) != 1 || le.Uint16(h[52:]) != 64 || le.Uint16(h[54:]) != 56 {
		return false
	}
	entry, table, count := le.Uint64(h[24:]), le.Uint64(h[32:]), uint64(le.Uint16(h[56:]))
	if entry == 0 || table < 64 || count == 0 || count > 128 || table > uint64(size)-count*56 {
		return false
	}
	executable := false
	for i := uint64(0); i < count; i++ {
		var p [56]byte
		if _, err := r.ReadAt(p[:], int64(table+i*56)); err != nil {
			return false
		}
		switch le.Uint32(p[:]) {
		case 3:
			return false // PT_INTERP
		case 1: // PT_LOAD
			offset, n, mem := le.Uint64(p[8:]), le.Uint64(p[32:]), le.Uint64(p[40:])
			if n > mem || n > uint64(size) || offset > uint64(size)-n {
				return false
			}
			for _, base := range []uint64{le.Uint64(p[16:]), le.Uint64(p[24:])} {
				if le.Uint32(p[4:])&1 != 0 && entry >= base && entry-base < n {
					executable = true
				}
			}
		}
	}
	return executable
}
