package wallet

import (
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// attachUSD gives the wallet dollars on a network, with its key and address
// there (w.mu held).
func (w *Wallet) attachUSD(eth *WEth, ep nodes.EthEndpoint) {
	id := nodes.USDOn(eth.id)
	if id == "" || !ep.Public && ep.USDContract == "" {
		return
	}
	we := &WEth{evmPurse: &evmPurse{id: id, ticker: nodes.USDChain(id).Ticker, C: nodes.USDLight(eth.C, ep.USDContract), Delay: ep.ExitDelay}}
	we.Q = nodes.PQLight(we.C)
	w.EVM[id] = we
	w.usdKeys()
}

func (w *Wallet) usdKeys() {
	for _, n := range basics.USDNets {
		we, net := w.EVM[n.ID], w.EVM[n.Net]
		if we == nil || net == nil {
			continue
		}
		we.Key, we.Addr = net.Key, net.Addr
		we.C.SendsAs(net.Addr)
		we.Q.SendsAs(net.Addr)
	}
}

// hasUSD: this wallet and its exchange have dollars on some network (w.mu held).
func (w *Wallet) hasUSD() bool {
	for _, n := range basics.USDNets {
		if w.EVM[n.ID] != nil {
			return true
		}
	}
	return false
}

// usdSetup finds and checks the dollar contract on a public network (w.mu held).
func (w *Wallet) usdSetup(we *WEth) {
	if !we.C.Public || we.Checked || time.Since(we.lastLook) < nodes.LookEvery {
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
	addr := we.C.Contract
	if net := w.EVM[basics.NetOf(we.id)]; addr == "" && net != nil && net.Lookup != nil {
		addr = net.Lookup().USD
	}
	if addr == "" {
		we.SetupNote = "The exchange hasn't put the dollar " + nodes.ContractWord(we.id) + " on the network yet. It does that by itself."
		return
	}
	if !we.C.CodeOK(addr) {
		we.C.Contract = ""
		we.SetupNote = "The " + nodes.ContractWord(we.id) + " at " + addr + " isn't this version's CastleVaultUSD code, so your wallet won't use it."
		return
	}
	we.C.Contract, we.Checked, we.SetupNote = addr, true, ""
}
