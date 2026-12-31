package exchange

import (
	"fmt"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// quiet: nothing is going on at this vault, as far as the exchange has seen.
func (v *XVault) quiet() bool {
	return v.Closed == "" && !v.Exiting && (v.SpliceTx == nil || v.spliceFinished)
}

// asks are the transactions the exchange looks for at an open vault.
func (v *XVault) asks() (ids []chainhash.Hash) {
	add := func(tx *wire.MsgTx) {
		if tx != nil {
			ids = append(ids, tx.TxHash())
		}
	}
	add(v.settleTx)
	if !v.spliceFinished {
		add(v.SpliceTx)
	}
	for _, g := range v.Gens {
		add(g.ExitTx)
	}
	return
}

// lookAhead asks the nodes what the next round needs (x.mu not held; one
// round at a time). use puts the answers in place, with the lock.
func (x *Exchange) lookAhead(now time.Time) (use func()) {
	utxos, evms := map[string]*nodes.UTXOLook{}, map[string]*nodes.EVMLook{}
	x.Mu.Lock()
	for id, xc := range x.Chains {
		utxos[id] = &nodes.UTXOLook{C: xc.C, Asks: map[string][]chainhash.Hash{}, Looked: xc.looked, Turn: &xc.turn}
	}
	for id, v := range x.Vaults {
		l := utxos[v.Chain]
		if l == nil || !v.Opened || len(v.Gens) == 0 || v.Closed != "" {
			continue
		}
		if l.Asks[id] = v.asks(); v.quiet() {
			l.Names = append(l.Names, id)
		} else {
			l.Busy = append(l.Busy, id)
		}
	}
	for id, xe := range x.EVM {
		l := &nodes.EVMLook{C: xe.C, Reads: map[string]func() (nodes.EthChainVault, error){}, Looked: xe.looked, Window: xe.delay, Turn: &xe.turn}
		evms[id] = l
		if c := xe.C; c.Public {
			l.More = append(l.More, func() { c.ChainTime() })
			if addr := xe.Addr; time.Since(xe.SpareAt) >= SpareEvery {
				l.More = append(l.More, func() { c.CoinsOf(addr) })
			}
		}
		for key, v := range xe.Vaults {
			if v.Closed || len(v.States) == 0 {
				continue
			}
			l.Reads[key] = xe.Cv(v).VaultReader(v.ID)
			if v.Exiting || v.Settling || !v.seen {
				l.Busy = append(l.Busy, key)
			} else {
				l.Names = append(l.Names, key)
			}
		}
	}
	x.Mu.Unlock()

	var chains []func()
	for _, l := range utxos {
		chains = append(chains, func(l *nodes.UTXOLook) func() { return func() { l.Ask(now) } }(l))
	}
	for _, l := range evms {
		chains = append(chains, func(l *nodes.EVMLook) func() { return func() { l.Ask(now) } }(l))
	}
	basics.AllAtOnce(chains)
	return func() {
		for id, l := range utxos {
			xc := x.Chains[id]
			xc.looked, xc.due, xc.C.Ahead = l.Height, l.Due, l.Said
			if down := l.Due == nil; down != xc.Down {
				if xc.Down = down; down {
					fmt.Printf("%s: the node isn't answering. Its vaults wait; the other coins go on.\n", xc.Cfg.Info.Name)
				} else {
					fmt.Printf("%s: the node answers again.\n", xc.Cfg.Info.Name)
				}
			}
		}
		for id, l := range evms {
			x.EVM[id].looked, x.EVM[id].ahead = l.Height, l.Said
		}
	}
}
