//go:build !js

package nodes

import (
	"strings"
	"testing"
)

func TestOtherNetworkMessage(t *testing.T) {
	err := SameChain("wallet-alice.json", "btc", SignetBlock1, &ChainConn{tagged: strings.Repeat("ab", 32)})
	if err == nil || !strings.Contains(err.Error(), "-network testnets") {
		t.Fatalf("a signet file on the private chains: %v", err)
	}
	err = SameChain("wallet-alice.json", "btc", strings.Repeat("ab", 32), &ChainConn{tagged: SignetBlock1})
	if err == nil || !strings.Contains(err.Error(), "without -network") {
		t.Fatalf("a private-chains file on signet: %v", err)
	}
	err = SameChain("wallet-alice.json", "btc", strings.Repeat("ab", 32), &ChainConn{tagged: strings.Repeat("cd", 32)})
	if err == nil || !strings.Contains(err.Error(), "started fresh") {
		t.Fatalf("a file from before the chains were started fresh: %v", err)
	}
}
