package wallet

import (
	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// solUSDSend quotes or sends dollars on Solana (usdSendTo; w.mu held). free
// is what the wallet can send of them.
func (w *Wallet) solUSDSend(we *WEth, to string, r SendReq, sats, free, most int64, send bool) (SendQuote, error) {
	quiet := basics.UserErr("Couldn't ask the network just now. Try again in a moment.")
	p, err := we.C.SolProgram()
	who, err2 := nodes.ParseSolAddr(to)
	me, err3 := nodes.ParseSolAddr(we.Addr)
	if err != nil || err2 != nil || err3 != nil {
		return SendQuote{}, quiet
	}
	n := we.C.Sol.Node
	if _, _, err := n.Data(nodes.SolSystem, who); nodes.NodeQuiet(err) {
		return SendQuote{}, quiet
	} else if err != nil {
		return SendQuote{}, basics.UserErr("That address is an account of a program (a token account, say), not somebody's wallet. Ask for the wallet's own address.")
	}
	theirs, _, err := n.Data(nodes.SolToken, p.DollarsOf(who))
	if err != nil {
		return SendQuote{}, quiet
	}
	fee := uint64(basics.SolSignFee)
	steps := []nodes.SolStep{nodes.SolMove(me, p.DollarsOf(me), p.DollarsOf(who), uint64(sats))}
	note := "The network fee comes out of your SOL, not your dollars"
	if theirs == nil {
		steps = append([]nodes.SolStep{p.MakeAccount(me, who)}, steps...)
		fee += nodes.SolTokenRent
		note = "They have never had these dollars, so your wallet makes them an account for it: that's most of the fee. It comes out of your SOL, not your dollars"
	} else if a := nodes.ParseSolPurse(theirs); a == nil || a.Owner != who {
		return SendQuote{}, basics.UserErr("That address can't take dollars: its dollar account belongs to somebody else now.")
	}
	keep := uint64(0)
	if w.solOpen() {
		keep = basics.SolKeep
	}
	bal, err := we.C.SolFree(we.Addr)
	if err != nil {
		return SendQuote{}, quiet
	}
	// What stays in the wallet has to be nothing, or enough for an address to exist.
	need := fee + max(keep, basics.SolEmptyRent)
	if bal.Cmp(nodes.LamportsWei(need)) < 0 && (keep > 0 || bal.Cmp(nodes.LamportsWei(fee)) != 0) {
		return SendQuote{}, basics.UserErr("Sending dollars needs up to %s of test SOL in your wallet for Solana's network fee%s, and it has %s.", basics.FmtCoin(nodes.SolUnits(need), "SOL"),
			map[bool]string{true: " and for leaving your open vault alone", false: ""}[keep > 0], basics.FmtCoin(nodes.FromWei(bal), "SOL"))
	}
	q := SendQuote{Chain: we.id, Address: to, Who: r.who, pay: r.pay, Kind: "address on Solana", Sats: sats, Fee: nodes.SolUnits(fee), FeeIn: "SOL", Total: sats, Left: free - sats, Most: most,
		Note: note, Warn: "They're test dollars: whoever gets them needs a Castlekeep wallet to see them."}
	if !send {
		return q, nil
	}
	return w.evmPay(we, q, map[string]string{"from": we.Addr, "to": to, "data": nodes.SolData(steps)})
}

// solOpen: a vault of this wallet's on Solana is open, of SOL or of dollars
// (w.mu held).
func (w *Wallet) solOpen() bool {
	return w.anyOpen(basics.SolID, false) || w.anyOpen(nodes.USDOn(basics.SolID), false)
}
