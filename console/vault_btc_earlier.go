package main

// Earlier vaults, for Bitcoin and Litecoin. When a vault is closed with a
// published state, the user's share can only be collected some blocks later
// (D2), and until the closing transaction is in a block something else could
// still close the vault instead. The user may open a new vault meanwhile. The
// wallet then keeps the earlier one here, with its keys and signatures, and
// Tick goes on watching it until nothing in it is left to collect.
//
// (EVM vaults: one contract pays everything out in one step, and EthOpen
// waits for that.)

import "fmt"

// over: the vault is closed for good and nothing in it is the user's any more.
func (v *wVault) over() bool {
	if v.closed == "" || !v.closeSure {
		return false
	}
	s := v.published
	if v.sweepKind == "penalty" {
		return v.sweepSure // (until then the exchange could still collect that share itself)
	}
	if v.closed != "published" || v.sweepKind != "" || s == nil {
		return true
	}
	if v.publishedBy == "user" {
		return s.uIdx < 0
	}
	return !s.revoked || s.rSecret == nil || s.rIdx < 0
}

// vaults are the earlier vaults and the newest one, if any.
func (wc *wChain) vaults() []*wVault {
	out := append([]*wVault(nil), wc.old...)
	if wc.vault != nil {
		out = append(out, wc.vault)
	}
	return out
}

// watchOld looks after the earlier vaults. (w.mu held.)
func (w *Wallet) watchOld(wc *wChain) {
	var keep []*wVault
	for _, v := range wc.old {
		if v.over() { // (one round later, so the separate watchtower heard of it too)
			continue
		}
		before := v.sweepKind
		w.sureOf(btcHeld{w, wc, v}, false)
		w.watch(wc, v)
		if v.closed == "" {
			w.closeOld(wc, v)
		}
		if s := v.published; before == "" && v.sweepKind != "" && s != nil {
			t := wc.cfg.Info.Ticker
			switch v.sweepKind {
			case "user":
				w.notify(wc.id, fmt.Sprintf("Collected your share of your earlier vault: %s.", fmtCoin(v.ownSweep(s).TxOut[0].Value, t)))
			case "penalty":
				w.notify(wc.id, fmt.Sprintf("The exchange published an old state of your earlier vault, so your wallet took its share of that too: %s.", fmtCoin(v.penaltySweep(s).TxOut[0].Value, t)))
			}
		}
		keep = append(keep, v)
	}
	wc.old = keep
}

// closeOld closes an earlier vault again, if what closed it didn't make it
// into a block: by itself, since the page shows only the newest vault.
func (w *Wallet) closeOld(wc *wChain, v *wVault) {
	for gi, g := range v.gens {
		switch n := wc.c.confs(g.exitTx); {
		case n > 0:
			if l := lastOfGen(v.states, gi); l != nil && w.mayPublish(wc, v, g, l) {
				tx := v.userCopy(g, l)
				w.post(wc, tx, func() func() {
					v.published, v.publishedBy, v.closeTx, v.closed = l, "user", tx, "published"
					return v.reopen
				})
			}
			return
		case wc.c.isSeen(g.exitTx):
			return // waiting for a block
		}
	}
	if wc.c.spent(v.gen().vaultOut) {
		return // whatever did that shows up in watch
	}
	v.sendExit(wc)
}

// oldNote says what's still to come from earlier vaults, for the page.
func (w *Wallet) oldNote(wc *wChain) string {
	var sum, wait int64
	for _, v := range wc.old {
		s := v.published
		if v.over() || s == nil || v.publishedBy != "user" || s.uIdx < 0 {
			continue
		}
		sum += s.uAmt
		wait = max(wait, v.def.d2-wc.c.confs(s.utx))
	}
	if sum == 0 {
		return ""
	}
	when := "with the next block"
	if wait > 1 {
		when = fmt.Sprintf("in about %d blocks", wait)
	}
	return fmt.Sprintf("Still to come from an earlier vault: %s. Your wallet collects it by itself %s.", fmtCoin(sum, wc.cfg.Info.Ticker), when)
}
