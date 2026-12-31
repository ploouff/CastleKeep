package nodes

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

// Purse is a program's own coins on one chain, with their keys. A wallet that
// uses several exchanges (wallet/exchanges.go) has one, shared by all of them.
type Purse struct {
	ID        string
	Cfg       UTXOConfig
	C         *ChainConn
	Key       *btcec.PrivateKey // the first key: a Taproot address (the exchange's only one; wallets made before nodes/addresses.go received here)
	Pay       []byte
	HD        *hdWallet // a wallet's new addresses, one per use (nodes/addresses.go); nil: the exchange
	Coins     []UTXO
	Spent     map[wire.OutPoint]bool   // coins spent by transactions that may still be waiting for a block
	LastScan  time.Time                // signet: last look for coins sent here
	Scans     int                      // signet: looks so far (wallet/btc_signet.go)
	OldAt     uint32                   // signet: the older address to look at next (scan)
	FirstSeen map[chainhash.Hash]int64 // when each waiting transaction was first seen (nodes/btc_fees.go)
}

// Live: the coin is unspent, and not spent by one of this program's own
// transactions still waiting for a block (the node's gettxout only sees
// spends once they're in a block).
func (p *Purse) Live(u UTXO) bool {
	if p.Spent[u.Op] {
		return false
	}
	return p.C.stillThere(u.Op)
}

// PruneSpent forgets marked coins the node itself now shows as spent.
func (p *Purse) PruneSpent() {
	for op := range p.Spent {
		if p.C.Spent(op) {
			delete(p.Spent, op)
		}
	}
}

// MarkSpent remembers the coins tx spends (see live).
func (p *Purse) MarkSpent(tx *wire.MsgTx) {
	if p.Spent == nil {
		p.Spent = map[wire.OutPoint]bool{}
	}
	for _, in := range tx.TxIn {
		p.Spent[in.PreviousOutPoint] = true
	}
}

// Learn adds any output of tx that pays this purse, and marks the
// coins tx spends as spent (tx was sent, or seen on the chain).
func (p *Purse) Learn(tx *wire.MsgTx) {
	for i, o := range tx.TxOut {
		if p.Ours(o.PkScript) {
			p.AddCoin(wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i)}, o.Value, o.PkScript)
		}
	}
	for _, in := range tx.TxIn {
		for _, u := range p.Coins {
			if u.Op == in.PreviousOutPoint {
				if p.Spent == nil {
					p.Spent = map[wire.OutPoint]bool{}
				}
				p.Spent[u.Op] = true
			}
		}
	}
}

// Unlearn takes back what learn noted for a transaction that didn't happen:
// the coins it paid here never were, and those it spent are free again.
func (p *Purse) Unlearn(tx *wire.MsgTx) {
	for _, in := range tx.TxIn {
		delete(p.Spent, in.PreviousOutPoint)
	}
	hash := tx.TxHash()
	var coins []UTXO
	for _, u := range p.Coins {
		if u.Op.Hash != hash {
			coins = append(coins, u)
		}
	}
	p.Coins = coins
}

// Ours reports whether coins paid to script belong here.
func (p *Purse) Ours(script []byte) bool {
	if string(script) == string(p.Pay) {
		return true
	}
	if p.HD == nil {
		return false
	}
	_, ok := p.HD.scripts[string(script)]
	return ok
}

// keyFor is the private key for coins paid to script.
func (p *Purse) keyFor(script []byte) (*btcec.PrivateKey, bool) {
	if string(script) == string(p.Pay) {
		return p.Key, true
	}
	if p.HD == nil {
		return nil, false
	}
	if i, ok := p.HD.scripts[string(script)]; ok {
		return p.HD.key(i), true
	}
	return nil, false
}

// AddCoin records a coin paid to one of the purse's addresses.
func (p *Purse) AddCoin(op wire.OutPoint, amt int64, script []byte) bool {
	for _, u := range p.Coins {
		if u.Op == op {
			return false
		}
	}
	p.Coins = append(p.Coins, UTXO{op, amt, script})
	if p.HD != nil {
		p.HD.Used(script)
	}
	return true
}

// ScriptOf is a coin's address script: as recorded, or the first key's
// (coins saved before scripts were recorded).
func (p *Purse) ScriptOf(u UTXO) []byte {
	if u.Script != nil {
		return u.Script
	}
	return p.Pay
}

// SignInputs signs every input of tx that spends one of the purse's coins
// (prevs: every input's previous output).
func (p *Purse) SignInputs(tx *wire.MsgTx, prevs map[wire.OutPoint]*wire.TxOut) error {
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

// Post sends a transaction that spends the purse's coins. What it changes is
// noted first (mark, if any, which answers how to take it back) and saved, so
// a program that stops right after sending still knows. If the node doesn't
// answer (ErrQuiet), it may be on its way: nothing is taken back, and sendAgain
// sends it until it's in a block. If the node refuses it, everything is taken
// back. saveNow says whether the file was written; save is for the way back.
func (p *Purse) Post(tx *wire.MsgTx, mark func() func(), saveNow func() error, save func()) error {
	coins, sent, spent := append([]UTXO(nil), p.Coins...), p.C.Sent, map[wire.OutPoint]bool{}
	for op := range p.Spent {
		spent[op] = true
	}
	undo := func() {}
	if mark != nil {
		undo = mark()
	}
	p.Learn(tx)
	p.C.KeepSent(tx)
	back := func() {
		undo()
		p.Coins, p.C.Sent, p.Spent = coins, sent, spent
	}
	if err := saveNow(); err != nil {
		back()
		return err
	}
	err := p.C.Send(tx)
	if err == nil || err == ErrQuiet {
		return err
	}
	back()
	save()
	return err
}
