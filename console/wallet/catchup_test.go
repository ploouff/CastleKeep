//go:build !js

package wallet

import (
	"bytes"
	"testing"
	"time"

	"castlekeep-console/basics"

	"github.com/btcsuite/btcd/btcec/v2"
)

// TestSecretsOnce: no secret comes twice for a state, however often offers
// for it are dropped, and the newest one can be found again.
func TestSecretsOnce(t *testing.T) {
	k, _ := btcec.NewPrivateKey()
	var n secrets
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		tries := 1 + 1000*(i%2)
		for j := 0; j < tries; j++ {
			s := n.secret(k, i)
			if seen[string(s)] {
				t.Fatalf("state %d: a secret came twice", i)
			}
			seen[string(s)] = true
			if j == 0 && !bytes.Equal(findSecret(k, i, basics.Hash32(s)), s) {
				t.Fatalf("state %d: its secret can't be found again", i)
			}
		}
	}
	other, _ := btcec.NewPrivateKey()
	at := time.Now()
	if findSecret(other, 0, basics.Hash32(n.secret(k, 3))) != nil {
		t.Fatal("found with another key")
	}
	t.Logf("a search that finds nothing takes %v", time.Since(at).Round(time.Millisecond))
}
