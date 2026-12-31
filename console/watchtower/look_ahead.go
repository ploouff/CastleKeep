package watchtower

import (
	"math/big"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// lookAhead is the same for the watchtower (t.mu not held).
func (t *Tower) lookAhead(now time.Time) (use func()) {
	utxos, evms := map[string]*nodes.UTXOLook{}, map[string]*nodes.EVMLook{}
	t.Mu.Lock()
	for id, tc := range t.Chains {
		utxos[id] = &nodes.UTXOLook{C: tc.C, Asks: map[string][]chainhash.Hash{}, Looked: tc.checked, Turn: &nodes.Turns{}}
	}
	for id, te := range t.EVM {
		evms[id] = &nodes.EVMLook{C: te.C, Reads: map[string]func() (nodes.EthChainVault, error){}, Looked: te.looked, Window: te.window(), Turn: &te.turn}
		if c := te.C; c.Public {
			evms[id].More = []func(){func() { c.ChainTime() }}
		}
	}
	for acct, tw := range t.Wallets {
		for key, v := range tw.UTXO {
			l := utxos[v.Chain]
			if l == nil || v.Done {
				continue
			}
			name := acct + "/" + key
			l.Names, l.Asks[name] = append(l.Names, name), v.Asks()
		}
		for key, v := range tw.EVM {
			l, te := evms[v.Chain], t.EVM[v.Chain]
			if l == nil || v.Done || v.Index < 0 {
				continue
			}
			id, ok := nodes.VaultNumber(v.Chain, v.VaultID)
			at := te.contractOf(v, id, ok)
			if !ok || at == "" || !te.knows(at, v.PQ) {
				continue // Tick checks the contract first
			}
			name := acct + "/" + key
			c := te.C
			if c.Sol != nil {
				l.Reads[name] = func() (nodes.EthChainVault, error) { return c.SolReadVault(id) }
			} else {
				l.Reads[name] = func() (nodes.EthChainVault, error) { return c.ReadVaultAt(at, id) }
			}
			if v.Exiting || !v.Seen {
				l.Busy = append(l.Busy, name)
			} else {
				l.Names = append(l.Names, name)
			}
		}
	}
	t.Mu.Unlock()

	var chains []func()
	for _, l := range utxos {
		chains = append(chains, func(l *nodes.UTXOLook) func() {
			return func() {
				if h := l.C.HeightSoon(); h > 0 && h != l.Looked { // (it looks once per block)
					l.Ask(now)
				}
			}
		}(l))
	}
	for _, l := range evms {
		chains = append(chains, func(l *nodes.EVMLook) func() { return func() { l.Ask(now) } }(l))
	}
	basics.AllAtOnce(chains)
	return func() {
		for id, l := range utxos {
			tc := t.Chains[id]
			if tc.C.Ahead, tc.due = l.Said, l.Due != nil; tc.due {
				tc.checked = l.Height
			}
		}
		for id, l := range evms {
			te := t.EVM[id]
			te.looked, te.ahead, te.direct = l.Height, l.Said, 0
		}
	}
}

// contractOf is the contract a vault is on ("": not known).
func (te *TowerEVM) contractOf(v *talk.TowerEVMVault, id *big.Int, ok bool) string {
	switch {
	case v.Contract != "":
		return v.Contract
	case ok && nodes.OnOldContract(id) && te.C.Sol == nil && !te.C.Dollars && te.C.OldContract != "":
		return te.C.OldContract // (an old wallet, which didn't say)
	}
	return te.C.Contract
}

// knows: this contract was already checked and is a vault contract (isVaults).
func (te *TowerEVM) knows(addr string, pq bool) bool { return te.known[te.knownAs(addr, pq)].yes }

// window is the shortest exit window of the vaults seen here, in seconds.
func (te *TowerEVM) window() int64 {
	if te.shortest == 0 {
		return 60
	}
	return te.shortest
}
