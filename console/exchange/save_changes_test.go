//go:build !js

package exchange

import (
	"math/big"
	"testing"
)

// TestSavedFillPlace: an offer's record says which fill it's for by its place
// in the list of fills. When one before it leaves the list, the record of a
// vault that nobody touched has to follow.
func TestSavedFillPlace(t *testing.T) {
	first, mine := &FillLeg{Order: &BookOrder{ID: 1}}, &FillLeg{Order: &BookOrder{ID: 2}}
	x := &Exchange{Books: map[string]*book{"eth": {Legs: []*FillLeg{first, mine}}}}
	v := &XEthVault{ID: big.NewInt(1), VaultBase: VaultBase{Chain: "eth"}, Pend: &xEthPend{Deal: Deal{Kind: "order", leg: mine}}}
	if r := x.ethVaultRecord(v, false); r.Pend.Leg != 2 {
		t.Fatalf("the offer's fill is saved as number %d, not 2", r.Pend.Leg)
	}
	x.Books["eth"].Legs = []*FillLeg{mine}
	if r := x.ethVaultRecord(v, false); r.Pend.Leg != 1 {
		t.Fatalf("a fill before it is gone, and it's still saved as number %d", r.Pend.Leg)
	}
}
