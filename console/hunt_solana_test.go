//go:build !js

package main

// The random test and the interrupted trades with Solana in Ethereum's place.

import (
	"math/big"
	"testing"
)

// third is the third chain of the tests that use three: "eth", or "sol".
var third = "eth"

// usdThird is the dollars there.
var usdThird = usdID

func onSolana(t *testing.T) {
	thirdIs(t, solID)
}

func thirdIs(t *testing.T, net string) {
	third, usdThird, huntChains = net, usdOn(net), []string{"btc", "ltc", net}
	t.Cleanup(func() { third, usdThird, huntChains = "eth", usdID, []string{"btc", "ltc", "eth"} })
}

func TestHuntSolana(t *testing.T) {
	onSolana(t)
	TestHunt(t)
}

func TestFinishTradesSolana(t *testing.T)   { onSolana(t); TestFinishTrades(t) }
func TestFinishSwapsSolana(t *testing.T)    { onSolana(t); TestFinishSwaps(t) }
func TestFinishFillsSolana(t *testing.T)    { onSolana(t); TestFinishFills(t) }
func TestFinishCapacitySolana(t *testing.T) { onSolana(t); TestFinishCapacity(t) }
func TestFinishDepositSolana(t *testing.T)  { onSolana(t); TestFinishDeposit(t) }

// solHuntKind is the kind of program (huntKinds) a vault is on.
func solHuntKind(v *solVault) string { return map[bool]string{true: usdThird}[v.USD] }

// watchSolana writes down what each vault pays: its account goes away later.
func (h *hunt) watchSolana() {
	sim := h.ee.sol.sim
	h.solPaid, h.solOld = map[string]huntPaid{}, map[string]bool{}
	see := func(accts map[string]*simAcct, each func(key string, v *solVault)) {
		for k, a := range accts {
			if a.Owner != solSimProgram && a.Owner != solSimDollars {
				continue
			}
			if v, err := parseSolVault(a.Data); err == nil {
				each(solHuntKind(v)+" "+solVaultID(mustSolAddr(k), v.Opened).String(), v)
			}
		}
	}
	sim.mu.Lock()
	defer sim.mu.Unlock()
	see(sim.Accts, func(key string, v *solVault) { h.solOld[key] = true })
	sim.saw = func(accts map[string]*simAcct) {
		see(accts, func(key string, v *solVault) {
			if v.Status != 0 && v.UserPaid && v.ExchPaid && !h.solOld[key] {
				units := solUnits
				if v.USD {
					units = func(n uint64) int64 { return int64(n) }
				}
				h.solPaid[key] = huntPaid{v.User.String(), v.Exchange.String(), units(v.UserAmount), units(v.Amount - v.UserAmount),
					map[byte]string{1: "Settled", 2: "Finalized"}[v.Status]}
			}
		})
	}
	h.t.Cleanup(func() { sim.saw = nil })
}

// vaultIDs are the vaults opened since the test started.
func (h *hunt) vaultIDs(kind string) (ids []*big.Int) {
	if third != solID {
		for id := h.ledger.evm[h.contract(kind)]; id < h.nextID(kind); id++ {
			ids = append(ids, big.NewInt(id))
		}
		return ids
	}
	program := map[string]solAddr{"": solSimProgram, usdThird: solSimDollars}[kind] // (there's no "q")
	sim := h.ee.sol.sim
	sim.mu.Lock()
	defer sim.mu.Unlock()
	for k, a := range sim.Accts {
		if v, err := parseSolVault(a.Data); err == nil && a.Owner == program {
			if id := solVaultID(mustSolAddr(k), v.Opened); !h.solOld[kind+" "+id.String()] {
				ids = append(ids, id)
			}
		}
	}
	return ids
}
