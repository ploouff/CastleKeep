//go:build !js

package wallet

import (
	"math/big"
	"testing"
)

// The number in the recipe goes up with every vault, also when the node says
// it doesn't, or other people's deposits come in between.
func TestBookNumbers(t *testing.T) {
	we := &WEth{}
	last := int64(0)
	for _, next := range []int64{5, 5, 5, 3, 0, 9, 9, 4} {
		n, err := we.bookNumber(big.NewInt(next))
		if err != nil || n <= last || n < next {
			t.Fatalf("next vault %d: number %d after %d (%v)", next, n, last, err)
		}
		we.books, last = n, n
	}
	if _, err := we.bookNumber(new(big.Int).Lsh(big.NewInt(1), 200)); err == nil {
		t.Fatal("took a number that can't be")
	}
	for _, off := range []int64{0, -1, 3, -booksOff, booksOff} {
		found := false
		for _, n := range booksNear(big.NewInt(20)) {
			found = found || n == 20+off
		}
		if !found {
			t.Errorf("%d away isn't tried", off)
		}
	}
}
