package wallet

import (
	"fmt"
	"math/big"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// solSendTo quotes or sends a payment (bal: what's free to spend, in wei).
func (w *Wallet) solSendTo(we *WEth, to string, bal *big.Int, r SendReq, send bool) (SendQuote, error) {
	const t = "SOL"
	fee, have := nodes.SolUnits(basics.SolSignFee), nodes.FromWei(bal)
	q := SendQuote{Chain: r.Chain, Address: to, Who: r.who, pay: r.pay, Kind: "address", Fee: fee,
		Note: "Network fee: " + basics.FmtCoin(fee, t)}
	keep := int64(0)
	if w.solOpen() {
		keep = nodes.SolUnits(basics.SolKeep)
		q.Warn = fmt.Sprintf("Your vault is open, so %s stays in your wallet for the fees of leaving it alone if you ever need to.", basics.FmtCoin(keep, t))
	}
	q.Most = max(0, have-fee-keep)
	q.Sats = r.Sats
	if r.All {
		q.Sats = q.Most
	}
	least := nodes.SolUnits(basics.SolEmptyRent)
	q.Total, q.Left = q.Sats+fee, max(0, have-q.Sats-fee)
	there, err := we.C.BalanceOf(to)
	switch {
	case err != nil:
		return SendQuote{}, basics.UserErr("Couldn't ask the Solana node about that address: %v", err)
	case q.Most <= 0:
		return SendQuote{}, basics.UserErr("Your wallet holds %s, which doesn't cover the network fee%s.", basics.FmtCoin(have, t), map[bool]string{true: " and what's kept back for your vault", false: ""}[keep > 0])
	case q.Sats > q.Most:
		return SendQuote{}, basics.UserErr("You can send at most %s: the network fee comes out of your wallet too.", basics.FmtCoin(q.Most, t))
	case there.Sign() == 0 && q.Sats < least:
		return SendQuote{}, basics.UserErr("That address is empty, and Solana wants a little in every address that's used: send %s or more.", basics.FmtCoin(least, t))
	case q.Left > 0 && q.Left < least:
		return SendQuote{}, basics.UserErr("That would leave %s in your wallet. Solana wants a little in every address that isn't empty: leave %s or more, or press Max to send it all.", basics.FmtCoin(q.Left, t), basics.FmtCoin(least, t))
	}
	if !send {
		return q, nil
	}
	value := nodes.ToWei(q.Sats)
	if r.All && keep == 0 { // to the last lamport: a rest that small isn't allowed
		value = new(big.Int).Sub(bal, nodes.LamportsWei(basics.SolSignFee))
	}
	return w.evmPay(we, q, map[string]string{"from": we.Addr, "to": to, "value": "0x" + value.Text(16)})
}
