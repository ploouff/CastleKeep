package exchange

import (
	"fmt"
	"time"

	"castlekeep-console/nodes"
)

// evmSetup puts the contracts on a public network once the exchange's
// address has test coins (CastleVault2 first, then CastleVaultPQ2 and, on the
// networks with dollars, CastleVaultUSD), and tells the chains program where they are
// (x.mu held).
func (x *Exchange) evmSetup(xe *XEth) {
	if !xe.C.Public {
		return
	}
	if xe.C.Sol != nil {
		x.solSetup(xe)
		return
	}
	have := nodes.EVMContracts{Main: xe.C.Contract, PQ: xe.Q.Contract}
	usd := x.EVM[nodes.USDOn(xe.ID)]
	if usd != nil {
		have.USD = usd.C.Contract
	}
	if have.Main != "" {
		if xe.announced != have && xe.Announce != nil && time.Since(xe.lastTry) >= 2*nodes.SetupEvery {
			xe.lastTry = time.Now()
			if err := xe.Announce(have); err == nil {
				xe.announced = have
			}
		}
		if have.PQ != "" && (usd == nil || have.USD != "") {
			return
		}
	}
	// The contract to put on the network next.
	c, bin, name := xe.C, nodes.CastleVaultBin, "CastleVault2"
	if have.PQ != "" && have.Main != "" {
		c, bin, name = usd.C, nodes.CastleVaultUSDBin, "CastleVaultUSD (dollars)"
	} else if have.Main != "" {
		c, bin, name = xe.Q, nodes.CastleVaultPQBin, "CastleVaultPQ2 (quantum-resistant)"
	}
	if time.Since(xe.lastTry) < nodes.SetupEvery {
		return
	}
	xe.lastTry = time.Now()
	if xe.deployTx != "" {
		switch xe.C.Receipt(xe.deployTx) {
		case 0:
			if !xe.C.Lost(xe.deployTx) {
				return
			}
		case 1:
			if addr := xe.C.CreatedAt(xe.deployTx); addr != "" && c.CodeIs(addr, bin) {
				c.Contract, xe.SetupNote, xe.deployTx = addr, "", ""
				fmt.Printf("%s: the exchange put the %s contract at %s\n", nodes.EVMName(xe.ID), name, addr)
				xe.lastTry = time.Time{}
				return
			}
		}
		xe.deployTx = "" // failed: try again
		return
	}
	if xe.Lookup != nil {
		// One contract for all the exchanges: use the one another exchange put there.
		at := xe.Lookup()
		addr := at.Main
		if c == xe.Q {
			addr = at.PQ
		} else if c.Dollars {
			addr = at.USD
		}
		if addr != "" && c.CodeIs(addr, bin) {
			c.Contract, xe.SetupNote, xe.lastTry = addr, "", time.Time{}
			fmt.Printf("%s: using the %s contract at %s\n", nodes.EVMName(xe.ID), name, addr)
			return
		}
	}
	if nodes.FromWei(xe.C.Balance(xe.Addr)) == 0 {
		xe.SetupNote = "Waiting for test coins at the address above, to put the contract on this network."
		return
	}
	hash, err := xe.C.Deploy(xe.Addr, bin)
	if err != nil {
		note := "Couldn't put the " + name + " contract on the network yet: " + nodes.RevertReason(err)
		if note != xe.SetupNote {
			fmt.Printf("%s: %s\n", nodes.EVMName(xe.ID), note)
		}
		xe.SetupNote, xe.lastTry = note, time.Now().Add(5*nodes.SetupEvery) // try again in about 30 s
		return
	}
	xe.deployTx = hash
	xe.SetupNote = "Putting the " + name + " contract on the network (transaction " + hash + ")."
	fmt.Printf("%s: putting the %s contract on the network (transaction %s)\n", nodes.EVMName(xe.ID), name, hash)
}
