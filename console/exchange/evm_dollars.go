package exchange

import (
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

// attachUSD gives the exchange dollars on a network, if it has the contract
// or can put it there (x.mu held).
func (x *Exchange) attachUSD(eth *XEth, ep nodes.EthEndpoint) {
	id := nodes.USDOn(eth.ID)
	if id == "" || !ep.Public && ep.USDContract == "" {
		return
	}
	xe := &XEth{ID: id, XCoin: XCoin{Ticker: nodes.USDChain(id).Ticker, Price: basics.Dollars(1), Mode: "honest"}, C: nodes.USDLight(eth.C, ep.USDContract), delay: ep.ExitDelay,
		Vaults: map[string]*XEthVault{}}
	xe.Q = nodes.PQLight(xe.C)
	x.EVM[id] = xe
	x.usdKeys()
}

// usdKeys: dollars use their network's key and address (also after loading a file).
func (x *Exchange) usdKeys() {
	for _, n := range basics.USDNets {
		xe, net := x.EVM[n.ID], x.EVM[n.Net]
		if xe == nil || net == nil {
			continue
		}
		xe.key, xe.Addr, xe.Price = net.key, net.Addr, basics.Dollars(1)
		xe.C.SendsAs(net.Addr)
		xe.Q.SendsAs(net.Addr)
	}
}

// usdStock keeps the exchange supplied: the vault contract may take its
// dollars, and it has enough of them. On a private chain only once a wallet
// asks about dollars, so it sends nothing for nothing. (x.mu held.)
func (x *Exchange) usdStock(xe *XEth) {
	if xe.C.Contract == "" || !xe.C.Public && !xe.wanted && len(xe.Vaults) == 0 || time.Since(xe.lastTry) < nodes.SetupEvery {
		return
	}
	xe.lastTry = time.Now()
	if xe.deployTx != "" { // the last thing it sent
		if xe.C.Receipt(xe.deployTx) == 0 {
			if !xe.C.Lost(xe.deployTx) {
				return
			}
		}
		xe.deployTx = ""
	}
	if xe.C.Sol != nil {
		x.solStock(xe)
		return
	}
	may, err := xe.C.AskToken(nodes.Calldata("allowance(address,address)", nodes.WordAddr(xe.Addr), nodes.WordAddr(xe.C.Contract)))
	if err != nil {
		return
	}
	has, err := xe.C.CoinsOf(xe.Addr)
	if err != nil {
		return
	}
	xe.Stocked, xe.SetupNote = may.BitLen() >= 200 && has.Sign() > 0, ""
	send := func(what, data string) {
		hash, err := xe.C.SendRaw(map[string]string{"from": xe.Addr, "to": nodes.TokenOf(xe.C.Contract), "data": data},
			&talk.TxInfo{Label: what}, "sent", "refused")
		if err != nil {
			xe.SetupNote, xe.lastTry = "Couldn't get its test dollars yet: "+nodes.RevertReason(err), time.Now().Add(5*nodes.SetupEvery)
			return
		}
		xe.deployTx, xe.SetupNote = hash, what+" (transaction "+hash+")."
	}
	if may.BitLen() < 200 {
		send("Letting the vault contract take the exchange's test dollars", nodes.Calldata("approve(address,uint256)", nodes.WordAddr(xe.C.Contract), nodes.WordInt(nodes.MaxWord)))
	}
	if nodes.FromWei(has) < basics.USDStockLow && time.Since(xe.lastTry) >= 0 {
		send("Making test dollars", nodes.Calldata("mint(address,uint256)", nodes.WordAddr(xe.Addr), nodes.WordInt(nodes.ToWei(basics.USDStockMint))))
	}
}
