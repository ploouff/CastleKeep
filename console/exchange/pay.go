package exchange

// What the exchange pays out of its own wallet to somebody else's: starter
// coins (exchange/starter.go) and first coins (exchange/first.go). Every
// payment is on record, and saved, before it's sent. An exchange that stops
// right after sending still knows it then, and one that stops right before
// sends it when it's back (sendAgain). A payment the node refuses is taken
// back at once, and one that can never be in a block any more later (unsent).

import (
	"fmt"
	"math/big"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// post sends a transaction of the exchange's own coins (purse.post). A node
// that didn't answer is no error here: it's sent again until it's in a block.
// (x.mu held.)
func (x *Exchange) post(xc *XChain, tx *wire.MsgTx, mark func() func()) error {
	if err := xc.Purse.Post(tx, mark, x.SaveNow, x.Save); err != nodes.ErrQuiet {
		return err
	}
	return nil
}

// payOut sends sats of coin to script (Bitcoin, Litecoin) or addr (the
// others). what says what it is; note writes it down, and answers how to take
// that back. (x.mu held.)
func (x *Exchange) payOut(coin string, script []byte, addr string, sats int64, what string, note func(talk.StarterResp) func()) (p talk.StarterResp, err error) {
	if xe := x.EVM[coin]; xe != nil {
		p, err = x.payEVM(xe, addr, sats, what, note)
	} else {
		p, err = x.PayUTXO(x.Chains[coin], script, sats, what, note)
	}
	if err != nil {
		return talk.StarterResp{}, err
	}
	fmt.Printf("Sent %s to a new wallet as %s (%s).\n", basics.FmtCoin(sats, x.coin(coin).Ticker), what, p.Tx)
	return p, nil
}

func (x *Exchange) PayUTXO(xc *XChain, script []byte, sats int64, what string, note func(talk.StarterResp) func()) (talk.StarterResp, error) {
	if !txscript.IsPayToTaproot(script) && !txscript.IsPayToWitnessPubKeyHash(script) && !txscript.IsPayToWitnessScriptHash(script) {
		return talk.StarterResp{}, basics.UserErr("That isn't an address the exchange can pay to.")
	}
	tx := wire.NewMsgTx(2)
	prevs := map[wire.OutPoint]*wire.TxOut{}
	var in int64
	// The fee is the current rate for its size (nodes/btc_fees.go): Taproot key-path
	// inputs, the payment and change.
	fee := func() int64 {
		return xc.C.FeeFor(int64(nodes.ChildOverheadB + 2*nodes.ChildOutputVB + 58*len(tx.TxIn)))
	}
	promised := x.promisedCoins(nil)
	for _, u := range xc.Coins {
		if in >= sats+fee() {
			break
		}
		if !xc.Live(u) || promised[u.Op] {
			continue
		}
		op := u.Op
		tx.AddTxIn(wire.NewTxIn(&op, nil, nil))
		prevs[op] = wire.NewTxOut(u.Amt, xc.Pay)
		in += u.Amt
	}
	if in < sats+fee() {
		return talk.StarterResp{}, basics.UserErr("The exchange's wallet doesn't hold enough %s for %s right now. Tell the server's operator, or use a faucet.", xc.Cfg.Info.Ticker, what)
	}
	tx.AddTxOut(wire.NewTxOut(sats, script))
	if ch := in - sats - fee(); ch > 546 {
		tx.AddTxOut(wire.NewTxOut(ch, xc.Pay))
	}
	if err := xc.SignInputs(tx, prevs); err != nil {
		return talk.StarterResp{}, err
	}
	p := talk.StarterResp{Sats: sats, Tx: tx.TxHash().String(), Op: wire.OutPoint{Hash: tx.TxHash(), Index: 0}}
	return p, x.post(xc, tx, func() func() { return note(p) })
}

func (x *Exchange) payEVM(xe *XEth, addr string, sats int64, what string, note func(talk.StarterResp) func()) (talk.StarterResp, error) {
	if !xe.C.AddrOK(addr) {
		return talk.StarterResp{}, basics.UserErr("That isn't an address the exchange can pay to.")
	}
	if xe.C.Sol == nil {
		// A new wallet's address has no code. Paying one that does would run
		// that code with the exchange's gas.
		if code, err := xe.C.CallStr("eth_getCode", addr, "latest"); err != nil {
			return talk.StarterResp{}, basics.UserErr("Couldn't look at your address on the network. Try again in a moment.")
		} else if len(code) > 2 {
			return talk.StarterResp{}, basics.UserErr("The exchange only sends %s to a wallet's own address, not to a contract's.", what)
		}
	}
	need := new(big.Int).Add(nodes.ToWei(sats), nodes.ToWei(starterGasRoom))
	if xe.C.Balance(xe.Addr).Cmp(need) < 0 {
		return talk.StarterResp{}, basics.UserErr("The exchange's wallet doesn't hold enough %s for %s right now. Tell the server's operator, or use a faucet.", xe.Ticker, what)
	}
	tx := map[string]string{"from": xe.Addr, "to": addr, "value": "0x" + nodes.ToWei(sats).Text(16)}
	label := strings.ToUpper(what[:1]) + what[1:]
	var undo func()
	before := func(hash string) error {
		undo = note(talk.StarterResp{Sats: sats, Tx: hash})
		return x.SaveNow()
	}
	hash, err := xe.C.SendRaw(tx, &talk.TxInfo{Label: label, Before: before}, label+" sent", label+" refused")
	if err != nil {
		if undo != nil {
			undo()
			x.Save()
		}
		return talk.StarterResp{}, basics.UserErr("Couldn't send the %s: %s", what, nodes.RevertReason(err))
	}
	x.Save() // (what's in the outbox)
	return talk.StarterResp{Sats: sats, Tx: hash}, nil
}

// unsent: payment tx of coin will never be in a block, so it's as if it was
// never made. Whoever paid for it gets the money back. (x.mu held.)
func (x *Exchange) unsent(coin, tx string) {
	for i, f := range x.Firsts {
		if f.Tx == tx && talk.FirstCoin(f.Chain) == coin {
			x.cashMove(f.Account, f.Cents)
			x.Firsts = append(x.Firsts[:i:i], x.Firsts[i+1:]...)
			fmt.Printf("First coins never arrived (%s), so the wallet got its %s back.\n", tx, basics.FmtCash(f.Cents))
			break
		}
	}
	for i, g := range x.Starter.Given {
		if g.Tx == tx && g.Chain == coin {
			x.Starter.Given = append(x.Starter.Given[:i:i], x.Starter.Given[i+1:]...)
			break
		}
	}
}

// unsentEVM looks for payments on xe's network that will never be in a block:
// those still in the outbox, so each is asked about until it's in one. (x.mu held.)
func (x *Exchange) unsentEVM(xe *XEth) {
	var txs []string
	for _, f := range x.Firsts {
		if talk.FirstCoin(f.Chain) == xe.ID {
			txs = append(txs, f.Tx)
		}
	}
	for _, g := range x.Starter.Given {
		if g.Chain == xe.ID {
			txs = append(txs, g.Tx)
		}
	}
	for _, tx := range txs {
		if xe.C.Out.Get(tx) != nil && xe.C.Failed(tx) {
			x.unsent(xe.ID, tx)
		}
	}
}
