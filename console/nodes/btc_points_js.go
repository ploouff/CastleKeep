//go:build js

package nodes

import (
	"sync"
	_ "unsafe"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

// libPoints is where the signing library looks for its table. In the browser
// wallet its own one is left out (nodes/btc_points.go).
//
//go:linkname libPoints github.com/decred/dcrd/dcrec/secp256k1/v4.s256BytePoints
var libPoints func() *[32][256][2]secp256k1.FieldVal

func init() {
	libPoints = sync.OnceValue(func() *pointTable {
		t := makePoints()
		if pointsHash(t) != pointTableHash {
			panic("this browser works out signatures wrong, so the wallet doesn't start")
		}
		return t
	})
}
