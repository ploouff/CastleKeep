package main

// What the exchange pays out of its own wallet to somebody else's: starter
// coins (exchange_starter.go) and first coins (exchange_first.go). Every
// payment is on record, and saved, before it's sent. An exchange that stops
// right after sending still knows it then, and one that stops right before
// sends it when it's back (sendAgain). A payment the node refuses is taken
// back at once, and one that can never be in a block any more later (unsent).

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// post sends a transaction of the exchange's own coins (purse.post). A node
// that didn't answer is no error here: it's sent again until it's in a block.
// (x.mu held.)
func (x *Exchange) post(xc *xChain, tx *wire.MsgTx, mark func() func()) error {
	if err := xc.purse.post(tx, mark, x.saveNow, x.save); err != errQuiet {
		return err
	}
	return nil
}

// payOut sends sats of coin to script (Bitcoin, Litecoin) or addr (the
// others). what says what it is; note writes it down, and answers how to take
// that back. (x.mu held.)
func (x *Exchange) payOut(coin string, script []byte, addr string, sats int64, what string, note func(StarterResp) func()) (p StarterResp, err error) {
	ticker := ""
	if xe := x.evm[coin]; xe != nil {
		ticker = xe.ticker
		p, err = x.payEVM(xe, addr, sats, what, note)
	} else {
		ticker = x.chains[coin].cfg.Info.Ticker
		p, err = x.payUTXO(x.chains[coin], script, sats, what, note)
	}
	if err != nil {
		return StarterResp{}, err
	}
	fmt.Printf("Sent %s to a new wallet as %s (%s).\n", fmtCoin(sats, ticker), what, p.Tx)
	return p, nil
}

func (x *Exchange) payUTXO(xc *xChain, script []byte, sats int64, what string, note func(StarterResp) func()) (StarterResp, error) {
	if !txscript.IsPayToTaproot(script) && !txscript.IsPayToWitnessPubKeyHash(script) && !txscript.IsPayToWitnessScriptHash(script) {
		return StarterResp{}, userErr("That isn't an address the exchange can pay to.")
	}
	tx := wire.NewMsgTx(2)
	prevs := map[wire.OutPoint]*wire.TxOut{}
	var in int64
	// The fee is the current rate for its size (chain_btc_fees.go): Taproot key-path
	// inputs, the payment and change.
	fee := func() int64 { return xc.c.feeFor(int64(childOverheadB + 2*childOutputVB + 58*len(tx.TxIn))) }
	promised := x.promisedCoins(nil)
	for _, u := range xc.coins {
		if in >= sats+fee() {
			break
		}
		if !xc.live(u) || promised[u.op] {
			continue
		}
		op := u.op
		tx.AddTxIn(wire.NewTxIn(&op, nil, nil))
		prevs[op] = wire.NewTxOut(u.amt, xc.pay)
		in += u.amt
	}
	if in < sats+fee() {
		return StarterResp{}, userErr("The exchange's wallet doesn't hold enough %s for %s right now. Tell the server's operator, or use a faucet.", xc.cfg.Info.Ticker, what)
	}
	tx.AddTxOut(wire.NewTxOut(sats, script))
	if ch := in - sats - fee(); ch > 546 {
		tx.AddTxOut(wire.NewTxOut(ch, xc.pay))
	}
	if err := xc.signInputs(tx, prevs); err != nil {
		return StarterResp{}, err
	}
	p := StarterResp{Sats: sats, Tx: tx.TxHash().String(), Op: wire.OutPoint{Hash: tx.TxHash(), Index: 0}}
	return p, x.post(xc, tx, func() func() { return note(p) })
}

func (x *Exchange) payEVM(xe *xEth, addr string, sats int64, what string, note func(StarterResp) func()) (StarterResp, error) {
	if !xe.c.addrOK(addr) {
		return StarterResp{}, userErr("That isn't an address the exchange can pay to.")
	}
	if xe.c.sol == nil {
		// A new wallet's address has no code. Paying one that does would run
		// that code with the exchange's gas.
		if code, err := xe.c.callStr("eth_getCode", addr, "latest"); err != nil {
			return StarterResp{}, userErr("Couldn't look at your address on the network. Try again in a moment.")
		} else if len(code) > 2 {
			return StarterResp{}, userErr("The exchange only sends %s to a wallet's own address, not to a contract's.", what)
		}
	}
	need := new(big.Int).Add(toWei(sats), toWei(starterGasRoom))
	if xe.c.balance(xe.addr).Cmp(need) < 0 {
		return StarterResp{}, userErr("The exchange's wallet doesn't hold enough %s for %s right now. Tell the server's operator, or use a faucet.", xe.ticker, what)
	}
	tx := map[string]string{"from": xe.addr, "to": addr, "value": "0x" + toWei(sats).Text(16)}
	label := strings.ToUpper(what[:1]) + what[1:]
	var undo func()
	before := func(hash string) error {
		undo = note(StarterResp{Sats: sats, Tx: hash})
		return x.saveNow()
	}
	hash, err := xe.c.sendRaw(tx, &TxInfo{Label: label, before: before}, label+" sent", label+" refused")
	if err != nil {
		if undo != nil {
			undo()
			x.save()
		}
		return StarterResp{}, userErr("Couldn't send the %s: %s", what, revertReason(err))
	}
	x.save() // (what's in the outbox)
	return StarterResp{Sats: sats, Tx: hash}, nil
}

// unsent: payment tx of coin will never be in a block, so it's as if it was
// never made. Whoever paid for it gets the money back. (x.mu held.)
func (x *Exchange) unsent(coin, tx string) {
	for i, f := range x.firsts {
		if f.Tx == tx && firstCoin(f.Chain) == coin {
			x.cashMove(f.Account, f.Cents)
			x.firsts = append(x.firsts[:i:i], x.firsts[i+1:]...)
			fmt.Printf("First coins never arrived (%s), so the wallet got its %s back.\n", tx, fmtCash(f.Cents))
			break
		}
	}
	for i, g := range x.starter.given {
		if g.Tx == tx && g.Chain == coin {
			x.starter.given = append(x.starter.given[:i:i], x.starter.given[i+1:]...)
			break
		}
	}
}

// unsentEVM looks for payments on xe's network that will never be in a block:
// those still in the outbox, so each is asked about until it's in one. (x.mu held.)
func (x *Exchange) unsentEVM(xe *xEth) {
	var txs []string
	for _, f := range x.firsts {
		if firstCoin(f.Chain) == xe.id {
			txs = append(txs, f.Tx)
		}
	}
	for _, g := range x.starter.given {
		if g.Chain == xe.id {
			txs = append(txs, g.Tx)
		}
	}
	for _, tx := range txs {
		if xe.c.out.get(tx) != nil && xe.c.failed(tx) {
			x.unsent(xe.id, tx)
		}
	}
}
