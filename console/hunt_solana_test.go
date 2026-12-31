//go:build !js

package main

// The random test and the interrupted trades with Solana in Ethereum's place.

import (
	"math/big"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// third is the third chain of the tests that use three: "eth", or "sol".
var third = "eth"

// usdThird is the dollars there.
var usdThird = basics.USDID

func onSolana(t *testing.T) {
	thirdIs(t, basics.SolID)
}

func thirdIs(t *testing.T, net string) {
	third, usdThird, huntChains = net, nodes.USDOn(net), []string{"btc", "ltc", net}
	t.Cleanup(func() { third, usdThird, huntChains = "eth", basics.USDID, []string{"btc", "ltc", "eth"} })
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
func solHuntKind(v *nodes.SolVault) string { return map[bool]string{true: usdThird}[v.USD] }

// watchSolana writes down what each vault pays: its account goes away later.
func (h *hunt) watchSolana() {
	sim := h.ee.Sol.Sim
	h.solPaid, h.solOld = map[string]huntPaid{}, map[string]bool{}
	see := func(accts map[string]*nodes.SimAcct, each func(key string, v *nodes.SolVault)) {
		for k, a := range accts {
			if a.Owner != nodes.SolSimProgram && a.Owner != nodes.SolSimDollars {
				continue
			}
			if v, err := nodes.ParseSolVault(a.Data); err == nil {
				each(solHuntKind(v)+" "+nodes.SolVaultID(nodes.MustSolAddr(k), v.Opened).String(), v)
			}
		}
	}
	sim.Mu.Lock()
	defer sim.Mu.Unlock()
	see(sim.Accts, func(key string, v *nodes.SolVault) { h.solOld[key] = true })
	sim.Saw = func(accts map[string]*nodes.SimAcct) {
		see(accts, func(key string, v *nodes.SolVault) {
			if v.Status != 0 && v.UserPaid && v.ExchPaid && !h.solOld[key] {
				units := nodes.SolUnits
				if v.USD {
					units = func(n uint64) int64 { return int64(n) }
				}
				h.solPaid[key] = huntPaid{v.User.String(), v.Exchange.String(), units(v.UserAmount), units(v.Amount - v.UserAmount),
					map[byte]string{1: "Settled", 2: "Finalized"}[v.Status]}
			}
		})
	}
	h.t.Cleanup(func() { sim.Saw = nil })
}

// vaultIDs are the vaults opened since the test started.
func (h *hunt) vaultIDs(kind string) (ids []*big.Int) {
	if third != basics.SolID {
		for id := h.ledger.evm[h.contract(kind)]; id < h.nextID(kind); id++ {
			ids = append(ids, big.NewInt(id))
		}
		return ids
	}
	program := map[string]nodes.SolAddr{"": nodes.SolSimProgram, usdThird: nodes.SolSimDollars}[kind] // (there's no "q")
	sim := h.ee.Sol.Sim
	sim.Mu.Lock()
	defer sim.Mu.Unlock()
	for k, a := range sim.Accts {
		if v, err := nodes.ParseSolVault(a.Data); err == nil && a.Owner == program {
			if id := nodes.SolVaultID(nodes.MustSolAddr(k), v.Opened); !h.solOld[kind+" "+id.String()] {
				ids = append(ids, id)
			}
		}
	}
	return ids
}
