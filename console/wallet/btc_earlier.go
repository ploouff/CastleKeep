package wallet

// Earlier vaults, for Bitcoin and Litecoin. When a vault is closed with a
// published state, the user's share can only be collected some blocks later
// (D2), and until the closing transaction is in a block something else could
// still close the vault instead. The user may open a new vault meanwhile. The
// wallet then keeps the earlier one here, with its keys and signatures, and
// Tick goes on watching it until nothing in it is left to collect.
//
// (EVM vaults: one contract pays everything out in one step, and EthOpen
// waits for that.)

import (
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/rules"
)

// over: the vault is closed for good and nothing in it is the user's any more.
func (v *WVault) over() bool {
	if v.Closed == "" || !v.CloseSure {
		return false
	}
	s := v.Published
	if v.SweepKind == "penalty" {
		return v.sweepSure // (until then the exchange could still collect that share itself)
	}
	if v.Closed != "published" || v.SweepKind != "" || s == nil {
		return true
	}
	if v.PublishedBy == "user" {
		return s.UIdx < 0
	}
	return !s.Revoked || s.RSecret == nil || s.RIdx < 0
}

// Vaults are the earlier vaults and the newest one, if any.
func (wc *wChain) Vaults() []*WVault {
	out := append([]*WVault(nil), wc.Old...)
	if wc.Vault != nil {
		out = append(out, wc.Vault)
	}
	return out
}

// watchOld looks after the earlier vaults. (w.mu held.)
func (w *Wallet) watchOld(wc *wChain) {
	var keep []*WVault
	for _, v := range wc.Old {
		if v.over() { // (one round later, so the separate watchtower heard of it too)
			continue
		}
		before := v.SweepKind
		w.SureOf(BTCHeld{w, wc, v}, false)
		w.watch(wc, v)
		if v.Closed == "" {
			w.closeOld(wc, v)
		}
		if s := v.Published; before == "" && v.SweepKind != "" && s != nil {
			t := wc.Cfg.Info.Ticker
			switch v.SweepKind {
			case "user":
				w.notify(wc.ID, fmt.Sprintf("Collected your share of your earlier vault: %s.", basics.FmtCoin(v.ownSweep(s).TxOut[0].Value, t)))
			case "penalty":
				w.notify(wc.ID, fmt.Sprintf("The exchange published an old state of your earlier vault, so your wallet took its share of that too: %s.", basics.FmtCoin(v.PenaltySweep(s).TxOut[0].Value, t)))
			}
		}
		keep = append(keep, v)
	}
	wc.Old = keep
}

// closeOld closes an earlier vault again, if what closed it didn't make it
// into a block: by itself, since the page shows only the newest vault.
func (w *Wallet) closeOld(wc *wChain, v *WVault) {
	for gi, g := range v.Gens {
		switch n := wc.C.Confs(g.ExitTx); {
		case n > 0:
			if l := rules.LastOfGen(v.States, gi); l != nil && w.MayPublish(wc, v, g, l) {
				tx := v.UserCopy(g, l)
				w.post(wc, tx, func() func() {
					v.Published, v.PublishedBy, v.CloseTx, v.Closed = l, "user", tx, "published"
					return v.Reopen
				})
			}
			return
		case wc.C.IsSeen(g.ExitTx):
			return // waiting for a block
		}
	}
	if wc.C.Spent(v.Gen().VaultOut) {
		return // whatever did that shows up in watch
	}
	v.sendExit(wc)
}

// OldNote says what's still to come from earlier vaults, for the page.
func (w *Wallet) OldNote(wc *wChain) string {
	var sum, wait int64
	for _, v := range wc.Old {
		s := v.Published
		if v.over() || s == nil || v.PublishedBy != "user" || s.UIdx < 0 {
			continue
		}
		sum += s.UAmt
		wait = max(wait, v.Def.D2-wc.C.Confs(s.Utx))
	}
	if sum == 0 {
		return ""
	}
	when := "with the next block"
	if wait > 1 {
		when = fmt.Sprintf("in about %d blocks", wait)
	}
	return fmt.Sprintf("Still to come from an earlier vault: %s. Your wallet collects it by itself %s.", basics.FmtCoin(sum, wc.Cfg.Info.Ticker), when)
}
