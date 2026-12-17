package platform

import (
	"crypto/ed25519"
	"encoding/hex"
)

// Ed25519 stores y as a little-endian integer and the x sign in bit
// 255. Reject non-canonical y and every small-order point before passing
// the caller's public key to Ed25519 verification. The order-eight values
// solve d*y^4+2*y^2-1=0 for d=-121665/121666 modulo 2^255-19.
func acceptableSigningKey(key []byte) bool {
	if len(key) != ed25519.PublicKeySize {
		return false
	}
	y := [32]byte(key)
	y[31] &= 0x7f
	if y[0] >= 0xec && y[31] == 0x7f {
		high := true
		for _, v := range y[1:31] {
			if v != 0xff {
				high = false
				break
			}
		}
		if high {
			return false
		}
	}
	switch hex.EncodeToString(y[:]) {
	case "0000000000000000000000000000000000000000000000000000000000000000",
		"0100000000000000000000000000000000000000000000000000000000000000",
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05",
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a":
		return false
	}
	return true
}
