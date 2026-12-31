package main

// The coins a program holds itself on Bitcoin or Litecoin, outside every vault:
// a wallet's or the exchange's. Everything that spends them goes through post,
// which writes a payment down before it's sent, so a program that stops in
// between never forgets one, and never pays twice.

import (
	"fmt"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// purse is a program's own coins on one chain, with their keys. A wallet that
// uses several exchanges (wallet_exchanges.go) has one, shared by all of them.
type purse struct {
	id        string
	cfg       UTXOConfig
	c         *chainConn
	key       *btcec.PrivateKey // the first key: a Taproot address (the exchange's only one; wallets made before wallet_addresses.go received here)
	pay       []byte
	hd        *hdWallet // a wallet's new addresses, one per use (wallet_addresses.go); nil: the exchange
	coins     []utxo
	spent     map[wire.OutPoint]bool   // coins spent by transactions that may still be waiting for a block
	lastScan  time.Time                // signet: last look for coins sent here
	scans     int                      // signet: looks so far (chain_btc_signet.go)
	oldAt     uint32                   // signet: the older address to look at next (scan)
	firstSeen map[chainhash.Hash]int64 // when each waiting transaction was first seen (chain_btc_fees.go)
}

// live: the coin is unspent, and not spent by one of this program's own
// transactions still waiting for a block (the node's gettxout only sees
// spends once they're in a block).
func (p *purse) live(u utxo) bool {
	if p.spent[u.op] {
		return false
	}
	return p.c.stillThere(u.op)
}

// pruneSpent forgets marked coins the node itself now shows as spent.
func (p *purse) pruneSpent() {
	for op := range p.spent {
		if p.c.spent(op) {
			delete(p.spent, op)
		}
	}
}

// markSpent remembers the coins tx spends (see live).
func (p *purse) markSpent(tx *wire.MsgTx) {
	if p.spent == nil {
		p.spent = map[wire.OutPoint]bool{}
	}
	for _, in := range tx.TxIn {
		p.spent[in.PreviousOutPoint] = true
	}
}

// learn adds any output of tx that pays this purse, and marks the
// coins tx spends as spent (tx was sent, or seen on the chain).
func (p *purse) learn(tx *wire.MsgTx) {
	for i, o := range tx.TxOut {
		if p.ours(o.PkScript) {
			p.addCoin(wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i)}, o.Value, o.PkScript)
		}
	}
	for _, in := range tx.TxIn {
		for _, u := range p.coins {
			if u.op == in.PreviousOutPoint {
				if p.spent == nil {
					p.spent = map[wire.OutPoint]bool{}
				}
				p.spent[u.op] = true
			}
		}
	}
}

// unlearn takes back what learn noted for a transaction that didn't happen:
// the coins it paid here never were, and those it spent are free again.
func (p *purse) unlearn(tx *wire.MsgTx) {
	for _, in := range tx.TxIn {
		delete(p.spent, in.PreviousOutPoint)
	}
	hash := tx.TxHash()
	var coins []utxo
	for _, u := range p.coins {
		if u.op.Hash != hash {
			coins = append(coins, u)
		}
	}
	p.coins = coins
}

// ours reports whether coins paid to script belong here.
func (p *purse) ours(script []byte) bool {
	if string(script) == string(p.pay) {
		return true
	}
	if p.hd == nil {
		return false
	}
	_, ok := p.hd.scripts[string(script)]
	return ok
}

// keyFor is the private key for coins paid to script.
func (p *purse) keyFor(script []byte) (*btcec.PrivateKey, bool) {
	if string(script) == string(p.pay) {
		return p.key, true
	}
	if p.hd == nil {
		return nil, false
	}
	if i, ok := p.hd.scripts[string(script)]; ok {
		return p.hd.key(i), true
	}
	return nil, false
}

// addCoin records a coin paid to one of the purse's addresses.
func (p *purse) addCoin(op wire.OutPoint, amt int64, script []byte) bool {
	for _, u := range p.coins {
		if u.op == op {
			return false
		}
	}
	p.coins = append(p.coins, utxo{op, amt, script})
	if p.hd != nil {
		p.hd.used(script)
	}
	return true
}

// scriptOf is a coin's address script: as recorded, or the first key's
// (coins saved before scripts were recorded).
func (p *purse) scriptOf(u utxo) []byte {
	if u.script != nil {
		return u.script
	}
	return p.pay
}

// signInputs signs every input of tx that spends one of the purse's coins
// (prevs: every input's previous output).
func (p *purse) signInputs(tx *wire.MsgTx, prevs map[wire.OutPoint]*wire.TxOut) error {
	hashes := txscript.NewTxSigHashes(tx, txscript.NewMultiPrevOutFetcher(prevs))
	for i, in := range tx.TxIn {
		o := prevs[in.PreviousOutPoint]
		k, ok := p.keyFor(o.PkScript)
		if !ok {
			return fmt.Errorf("input %d isn't one of this program's coins", i)
		}
		var wit wire.TxWitness
		var err error
		if txscript.IsPayToTaproot(o.PkScript) {
			wit, err = txscript.TaprootWitnessSignature(tx, hashes, i, o.Value, o.PkScript, txscript.SigHashDefault, k)
		} else {
			wit, err = txscript.WitnessSignature(tx, hashes, i, o.Value, o.PkScript, txscript.SigHashAll, k, true)
		}
		if err != nil {
			return err
		}
		tx.TxIn[i].Witness = wit
	}
	return nil
}

// post sends a transaction that spends the purse's coins. What it changes is
// noted first (mark, if any, which answers how to take it back) and saved, so
// a program that stops right after sending still knows. If the node doesn't
// answer (errQuiet), it may be on its way: nothing is taken back, and sendAgain
// sends it until it's in a block. If the node refuses it, everything is taken
// back. saveNow says whether the file was written; save is for the way back.
func (p *purse) post(tx *wire.MsgTx, mark func() func(), saveNow func() error, save func()) error {
	coins, sent, spent := append([]utxo(nil), p.coins...), p.c.sent, map[wire.OutPoint]bool{}
	for op := range p.spent {
		spent[op] = true
	}
	undo := func() {}
	if mark != nil {
		undo = mark()
	}
	p.learn(tx)
	p.c.keepSent(tx)
	back := func() {
		undo()
		p.coins, p.c.sent, p.spent = coins, sent, spent
	}
	if err := saveNow(); err != nil {
		back()
		return err
	}
	err := p.c.send(tx)
	if err == nil || err == errQuiet {
		return err
	}
	back()
	save()
	return err
}
