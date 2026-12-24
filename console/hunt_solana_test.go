package main

// The random test and the interrupted trades with Solana in Ethereum's place.

import (
	"math/big"
	"testing"
)

// third is the third chain of the tests that use three: "eth", or "sol".
var third = "eth"

func onSolana(t *testing.T) {
	third, huntChains = solID, []string{"btc", "ltc", solID}
	t.Cleanup(func() { third, huntChains = "eth", []string{"btc", "ltc", "eth"} })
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

// watchSolana writes down what each vault pays: its account goes away later.
func (h *hunt) watchSolana() {
	sim := h.ee.sol.sim
	h.solPaid, h.solOld = map[string]huntPaid{}, map[string]bool{}
	see := func(accts map[string]*simAcct, each func(key string, v *solVault)) {
		for k, a := range accts {
			if a.Owner != solSimProgram {
				continue
			}
			if v, err := parseSolVault(a.Data); err == nil {
				each(solVaultID(mustSolAddr(k), v.Opened).String(), v)
			}
		}
	}
	sim.mu.Lock()
	defer sim.mu.Unlock()
	see(sim.Accts, func(key string, v *solVault) { h.solOld[key] = true })
	sim.saw = func(accts map[string]*simAcct) {
		see(accts, func(key string, v *solVault) {
			if v.Status != 0 && v.UserPaid && v.ExchPaid && !h.solOld[key] {
				h.solPaid[key] = huntPaid{v.User.String(), v.Exchange.String(), solUnits(v.UserAmount), solUnits(v.Amount - v.UserAmount),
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
	if kind != "" {
		return nil
	}
	sim := h.ee.sol.sim
	sim.mu.Lock()
	defer sim.mu.Unlock()
	for k, a := range sim.Accts {
		if v, err := parseSolVault(a.Data); err == nil && a.Owner == solSimProgram {
			if id := solVaultID(mustSolAddr(k), v.Opened); !h.solOld[id.String()] {
				ids = append(ids, id)
			}
		}
	}
	return ids
}
