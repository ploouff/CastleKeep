//go:build !js

package nodes

import (
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

// TestPointTable: the table the browser wallet works out is the library's.
func TestPointTable(t *testing.T) {
	tab := makePoints()
	if h := pointsHash(tab); h != pointTableHash {
		t.Fatalf("the table's hash is %s", h)
	}
	var one secp256k1.FieldVal
	one.SetInt(1)
	for i := range tab {
		for v := range tab[i] {
			var k [32]byte
			k[i] = byte(v)
			var n secp256k1.ModNScalar
			n.SetBytes(&k)
			var p secp256k1.JacobianPoint
			secp256k1.ScalarBaseMultNonConst(&n, &p)
			p.ToAffine()
			if !p.X.Equals(&tab[i][v][0]) || !p.Y.Equals(&tab[i][v][1]) {
				t.Fatalf("byte %d, value %d is another point", i, v)
			}
		}
	}
}
