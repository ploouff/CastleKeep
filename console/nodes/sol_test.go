//go:build !js

package nodes

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
)

func TestSolanaAddresses(t *testing.T) {
	for i := 0; i < 200; i++ {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		if !solOnCurve([32]byte(pub)) {
			t.Fatalf("%x is a real key", pub)
		}
	}
	on := 0
	for i := 0; i < 400; i++ {
		var a [32]byte
		rand.Read(a[:])
		if solOnCurve(a) {
			on++
		}
	}
	if on < 140 || on > 260 {
		t.Fatalf("%d of 400 random addresses are on the curve, about half should be", on)
	}
	for _, bad := range []string{"", "0x1234", "abc", "0OIl", SolSystem.String() + "1", "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq"} {
		if _, err := ParseSolAddr(bad); err == nil {
			t.Errorf("%q was taken as an address", bad)
		}
	}
	// (these answers are from Solana's own tool: solana find-program-derived-address)
	p := MustSolAddr("BPFLoaderUpgradeab1e11111111111111111111111")
	u, x := MustSolAddr("Vote111111111111111111111111111111111111111"), solIxList
	for i, want := range []string{
		"HDLkseQoSVcsVYXVdfitSeTgNEsmUV3VXiGwbb8gBDVc",
		"ELHxYt5fSsdGAZhho6mwis46JvJwJF7iZ7M7FSD3QShH",
		"3MkFJEXbjnLCraWL1HELH4aumrhbzcvvdhNRfNdEFUmR",
		"2eCJFp1cLnMdfnzvjdNiq1RkpaqQBroQAF3HGz1eZk3E",
		"6FnEeM9L4M5HoEZ1L8XppwD55xwboErwnNy3WL2rTqch",
		"9kArL5uYXaPbY7v8x3D2kSmP1GMXcjQLUEz3fDrsKyJ4",
	} {
		if a := SolVaultAddr(p, u, x, uint64(i+1)*1000003); a.String() != want || solOnCurve(a) {
			t.Fatalf("vault %d: %s, Solana's tool says %s", i, a, want)
		}
	}
}
