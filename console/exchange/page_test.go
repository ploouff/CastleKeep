//go:build !js

package exchange

import (
	"testing"

	"castlekeep-console/talk"
)

// TestPageReadsSame: the exchange answers in one request exactly the reads a
// wallet puts together in one (talk/reads.go).
func TestPageReadsSame(t *testing.T) {
	for p := range talk.PageReads {
		if _, ok := pageKinds[p]; !ok {
			t.Errorf("wallets ask for %s with a page's reads, and the exchange doesn't answer it", p)
		}
	}
	for p := range pageKinds {
		if !talk.PageReads[p] {
			t.Errorf("the exchange answers %s with a page's reads, and wallets don't know", p)
		}
	}
}
