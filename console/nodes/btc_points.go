package nodes

// The signing library (secp256k1) comes with a table of 8,192 points that makes
// signatures quick. It's 0.6 MB that doesn't get smaller for the download, and
// a sixth of the browser wallet. So the browser wallet is built without it
// (leaveOut in app_web.go) and works the table out itself when it first signs
// something, in a fraction of a second. A hash of the whole table is checked
// before it's used, so it's the same one.

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

// pointTable has, for byte i of a number (the highest first) and every value v
// of it, the point v * 256^(31-i) * G.
type pointTable = [32][256][2]secp256k1.FieldVal

const pointTableHash = "e4e28d43fee1dc396c19470cf4f04511e54afa5069fd4fbae1ce6c5f6fa1eb12"

func makePoints() *pointTable {
	var t pointTable
	var gx, gy secp256k1.FieldVal
	gx.SetByteSlice(secp256k1.Params().Gx.Bytes())
	gy.SetByteSlice(secp256k1.Params().Gy.Bytes())
	var one secp256k1.FieldVal
	one.SetInt(1)
	base := secp256k1.MakeJacobianPoint(&gx, &gy, &one)
	for i := 31; i >= 0; i-- {
		var at [256]secp256k1.JacobianPoint // (0 is no point at all: zeros)
		at[1] = base
		for v := 2; v < 256; v++ {
			secp256k1.AddNonConst(&at[v-1], &base, &at[v])
		}
		// Dividing by all the Zs with one division: by their product, and then
		// back from there.
		var upTo [256]secp256k1.FieldVal
		upTo[0].SetInt(1)
		for v := 1; v < 256; v++ {
			upTo[v].Mul2(&upTo[v-1], &at[v].Z)
		}
		inv := upTo[255]
		inv.Inverse()
		for v := 255; v > 0; v-- {
			var z, z2 secp256k1.FieldVal
			z.Mul2(&inv, &upTo[v-1]) // 1/Z
			inv.Mul(&at[v].Z)
			z2.SquareVal(&z)
			t[i][v][0].Mul2(&at[v].X, &z2).Normalize()
			t[i][v][1].Mul2(&at[v].Y, &z2).Mul(&z).Normalize()
		}
		secp256k1.AddNonConst(&at[255], &base, &base) // 256 times as far
	}
	return &t
}

// pointsHash is a hash of everything in a table.
func pointsHash(t *pointTable) string {
	b := make([]byte, 0, 32*256*64)
	for i := range t {
		for v := range t[i] {
			x, y := t[i][v][0].Bytes(), t[i][v][1].Bytes()
			b = append(append(b, x[:]...), y[:]...)
		}
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
