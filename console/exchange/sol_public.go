package exchange

import (
	"fmt"
	"time"

	"castlekeep-console/nodes"
)

// solSetup is evmSetup for Solana (x.mu held): the vault program first, then
// the one for dollars.
func (x *Exchange) solSetup(xe *XEth) {
	c := xe.C
	have := nodes.EVMContracts{Main: c.Contract}
	usd := x.EVM[nodes.USDOn(xe.ID)]
	if usd != nil {
		have.USD = usd.C.Contract
	}
	if have.Main != "" {
		if usd != nil && have.USD == "" && x.solSetupUSD(xe, usd) {
			have.USD = usd.C.Contract
		}
		if xe.announced != have && xe.Announce != nil && time.Since(xe.lastTry) >= 2*nodes.SetupEvery {
			xe.lastTry = time.Now()
			if xe.Announce(have) == nil {
				xe.announced = have
			}
		}
		return
	}
	if time.Since(xe.lastTry) < nodes.SetupEvery {
		return
	}
	xe.lastTry = time.Now()
	if xe.Lookup != nil && len(c.Sol.Sent) == 0 {
		// One program for all the exchanges: use the one another exchange put there.
		if at := xe.Lookup().Main; at != "" && c.CodeOK(at) {
			c.Contract, xe.SetupNote, xe.lastTry = at, "", time.Time{}
			fmt.Printf("%s: using the CastleVault program at %s\n", nodes.EVMName(xe.ID), at)
			return
		}
	}
	addr, note, err := c.SolDeploy(xe.key)
	if err != nil {
		note = "Couldn't put the program on the network yet: " + err.Error()
		xe.lastTry = time.Now().Add(5 * nodes.SetupEvery) // try again in about 30 s
	}
	if note != "" && note != xe.SetupNote {
		fmt.Printf("%s: %s\n", nodes.EVMName(xe.ID), note)
	}
	xe.SetupNote = note
	if err == nil && addr != "" {
		c.Contract, xe.SetupNote, xe.lastTry = addr, "", time.Time{}
		fmt.Printf("%s: the exchange put the CastleVault program at %s\n", nodes.EVMName(xe.ID), addr)
	}
}
