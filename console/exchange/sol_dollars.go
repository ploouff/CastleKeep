package exchange

import (
	"fmt"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

// solStock is usdStock on Solana (x.mu held): the token, the exchange's own
// account for it, and enough dollars in it.
func (x *Exchange) solStock(xe *XEth) {
	p, err := xe.C.SolProgram()
	me, err2 := nodes.ParseSolAddr(xe.Addr)
	if err != nil || err2 != nil {
		return
	}
	token, _, err := xe.C.Sol.Node.Data(nodes.SolToken, p.Dollar())
	if err != nil {
		return
	}
	mine, err := xe.C.SolPurseOf(me)
	if err != nil {
		return
	}
	has := int64(0)
	if mine != nil {
		has = int64(min(mine.Units, 1<<62))
	}
	xe.Stocked, xe.SetupNote = has > 0, ""
	if has >= basics.USDStockLow {
		return
	}
	var steps []nodes.SolStep
	if token == nil {
		steps = append(steps, p.MakeDollar(me))
	}
	if mine == nil {
		steps = append(steps, p.MakeAccount(me, me))
	}
	steps = append(steps, p.Mint(p.DollarsOf(me), basics.USDStockMint))
	const what = "Making test dollars"
	hash, err := xe.C.SendRaw(map[string]string{"from": xe.Addr, "to": xe.C.Contract, "data": nodes.SolData(steps)}, &talk.TxInfo{Label: what}, "sent", "refused")
	if err != nil {
		xe.SetupNote, xe.lastTry = "Couldn't get its test dollars yet: "+nodes.RevertReason(err), time.Now().Add(5*nodes.SetupEvery)
		return
	}
	xe.deployTx, xe.SetupNote = hash, what+" (transaction "+hash+")."
}

// solSetupUSD puts the dollar program on the network after the first one.
// done: it's there. (x.mu held)
func (x *Exchange) solSetupUSD(xe, usd *XEth) (done bool) {
	c := usd.C
	if c.Contract != "" {
		return true
	}
	if time.Since(xe.lastTry) < nodes.SetupEvery {
		return false
	}
	xe.lastTry = time.Now()
	if xe.Lookup != nil && len(c.Sol.Sent) == 0 {
		if at := xe.Lookup().USD; at != "" && c.CodeOK(at) {
			c.Contract, xe.SetupNote, xe.lastTry = at, "", time.Time{}
			fmt.Printf("%s: using the CastleVaultUSD program at %s\n", nodes.EVMName(xe.ID), at)
			return true
		}
	}
	addr, note, err := c.SolDeploy(xe.key)
	if err != nil {
		note = "Couldn't put the dollar program on the network yet: " + err.Error()
		xe.lastTry = time.Now().Add(5 * nodes.SetupEvery)
	}
	if note != "" {
		note = "Dollars: " + note
	}
	if note != "" && note != xe.SetupNote {
		fmt.Printf("%s: %s\n", nodes.EVMName(xe.ID), note)
	}
	xe.SetupNote = note
	if err == nil && addr != "" {
		c.Contract, xe.SetupNote, xe.lastTry = addr, "", time.Time{}
		fmt.Printf("%s: the exchange put the CastleVaultUSD program at %s\n", nodes.EVMName(xe.ID), addr)
	}
	return c.Contract != ""
}
