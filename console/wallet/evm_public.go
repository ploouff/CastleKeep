package wallet

import (
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// evmWarm: what the wallet's next tick looks at on the public networks.
// (The exchange and the watchtower: nodes/look_ahead.go.)
func (w *Wallet) evmWarm() {
	var reads []func()
	w.Mu.Lock()
	for _, we := range w.EVM {
		if c := we.C; c.Public && we.Vault != nil && we.Vault.Closed == "" {
			reads = append(reads, func() { c.ChainTime() }, we.Cv(we.Vault).VaultLook(we.Vault.ID))
		}
	}
	w.Mu.Unlock()
	basics.AllAtOnce(reads)
}

// evmSetup finds and checks the contracts on a public network (w.mu held).
func (w *Wallet) evmSetup(we *WEth) {
	if basics.IsUSD(we.id) {
		w.usdSetup(we)
		return
	}
	if we.C.Sol != nil {
		we.QChecked = true // there's no quantum-resistant one on Solana
	}
	if !we.C.Public || (we.Checked && we.QChecked) {
		return
	}
	if time.Since(we.lastLook) < nodes.LookEvery {
		return
	}
	we.lastLook = time.Now()
	if we.C.Sol != nil {
		if err := we.C.SolNet(); err != nil {
			if !nodes.NodeQuiet(err) {
				we.SetupNote = "Your wallet doesn't use Solana here: " + err.Error() + "."
			}
			return
		}
	}
	addr, pq := we.C.Contract, we.Q.Contract
	if (addr == "" || pq == "") && we.Lookup != nil {
		at := we.Lookup()
		if addr == "" {
			addr = at.Main
		}
		if pq == "" {
			pq = at.PQ
		}
	}
	if !we.QChecked && pq != "" {
		if we.Q.PQCodeOK(pq) {
			we.Q.Contract, we.QChecked = pq, true
		} else {
			we.Q.Contract = ""
		}
	}
	if we.Checked {
		return
	}
	if addr == "" {
		we.SetupNote = "The exchange hasn't put the " + nodes.ContractWord(we.id) + " on this network yet. It does that by itself once its address has test coins."
		return
	}
	if !we.C.CodeOK(addr) {
		we.C.Contract = ""
		we.SetupNote = "The " + nodes.ContractWord(we.id) + " at " + addr + " isn't this version's CastleVault code, so your wallet won't use it."
		return
	}
	we.C.Contract, we.Checked, we.SetupNote = addr, true, ""
}
