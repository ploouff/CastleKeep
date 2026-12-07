package main

// The wallet's own addresses on Bitcoin and Litecoin (separate programs and
// the browser wallet). Each coin has a key chain (BIP32) giving a new SegWit
// v0 address (P2WPKH) for every use: receiving, change, and each vault's
// payouts. Such an address shows only a hash of its key until coins are
// spent from it, unlike a Taproot address.
//
// The wallet's first key (wc.key, a Taproot address, wc.pay) stays: wallets
// made before this received coins there, and those coins are spent like any
// other. New coins don't go there any more.
//
// Test networks only. Not audited.

import (
	"crypto/rand"
	"fmt"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/btcutil/hdkeychain"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// hdLookahead: addresses past the last one handed out that still count as
// the wallet's (a backup restored from before they were handed out).
const hdLookahead = 20

// hdWallet is a wallet's key chain on one coin.
type hdWallet struct {
	seed    []byte
	branch  *hdkeychain.ExtendedKey // root/0: the addresses
	next    uint32                  // the first address number not handed out yet
	recv    int                     // the address shown for receiving, or -1
	shown   []uint32                // every address shown for receiving (signet looks these up now and then)
	scripts map[string]uint32       // address script -> number, for numbers below next+hdLookahead
	byNum   map[uint32][]byte
}

func newHDWallet(seed []byte, next uint32, recv int, shown []uint32) (*hdWallet, error) {
	if seed == nil {
		seed = make([]byte, 32)
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
	}
	root, err := hdkeychain.NewMaster(seed, chainParams)
	if err != nil {
		return nil, err
	}
	b, err := root.Derive(0)
	if err != nil {
		return nil, err
	}
	h := &hdWallet{seed: seed, branch: b, next: next, recv: recv, shown: shown, scripts: map[string]uint32{}, byNum: map[uint32][]byte{}}
	h.extend()
	return h, nil
}

// extend makes sure every number below next+hdLookahead is known.
func (h *hdWallet) extend() {
	for i := uint32(0); i < h.next+hdLookahead; i++ {
		h.script(i)
	}
}

func (h *hdWallet) child(i uint32) *hdkeychain.ExtendedKey {
	k, err := h.branch.Derive(i)
	if err != nil {
		panic(err) // an invalid child: about 1 in 2^127
	}
	return k
}

func (h *hdWallet) script(i uint32) []byte {
	if s, ok := h.byNum[i]; ok {
		return s
	}
	pk, err := h.child(i).ECPubKey()
	if err != nil {
		panic(err)
	}
	s := p2wpkh(pk.SerializeCompressed())
	h.byNum[i], h.scripts[string(s)] = s, i
	return s
}

func (h *hdWallet) key(i uint32) *btcec.PrivateKey {
	k, err := h.child(i).ECPrivKey()
	if err != nil {
		panic(err)
	}
	return k
}

// fresh hands out a new address.
func (h *hdWallet) fresh() []byte {
	s := h.script(h.next)
	h.next++
	h.extend()
	return s
}

// receive is the address to show for receiving: new until coins arrive.
func (h *hdWallet) receive() []byte {
	if h.recv < 0 {
		h.recv = int(h.next)
		h.shown = append(h.shown, h.next)
		h.fresh()
	}
	return h.script(uint32(h.recv))
}

// used notes that coins arrived at script: past addresses move next on, and
// the receive address is replaced by a new one.
func (h *hdWallet) used(script []byte) {
	i, ok := h.scripts[string(script)]
	if !ok {
		return
	}
	if i >= h.next {
		h.next = i + 1
		h.extend()
	}
	if h.recv == int(i) {
		h.recv = -1
	}
}

// ------------------------------------------------------------------ the wallet's coins

// ours reports whether coins paid to script belong to the wallet.
func (wc *wChain) ours(script []byte) bool {
	if string(script) == string(wc.pay) {
		return true
	}
	_, ok := wc.hd.scripts[string(script)]
	return ok
}

// keyFor is the private key for coins paid to script.
func (wc *wChain) keyFor(script []byte) (*btcec.PrivateKey, bool) {
	if string(script) == string(wc.pay) {
		return wc.key, true
	}
	if i, ok := wc.hd.scripts[string(script)]; ok {
		return wc.hd.key(i), true
	}
	return nil, false
}

// addCoin records a coin paid to one of the wallet's addresses.
func (wc *wChain) addCoin(op wire.OutPoint, amt int64, script []byte) bool {
	for _, u := range wc.coins {
		if u.op == op {
			return false
		}
	}
	wc.coins = append(wc.coins, utxo{op, amt, script})
	wc.hd.used(script)
	return true
}

// scriptOf is a coin's address script: as recorded, or the first key's
// (coins saved before scripts were recorded).
func (wc *wChain) scriptOf(u utxo) []byte {
	if u.script != nil {
		return u.script
	}
	return wc.pay
}

// signInputs signs every input of tx that spends one of the wallet's coins
// (prevs: every input's previous output).
func (wc *wChain) signInputs(tx *wire.MsgTx, prevs map[wire.OutPoint]*wire.TxOut) error {
	hashes := txscript.NewTxSigHashes(tx, txscript.NewMultiPrevOutFetcher(prevs))
	for i, in := range tx.TxIn {
		p := prevs[in.PreviousOutPoint]
		k, ok := wc.keyFor(p.PkScript)
		if !ok {
			return fmt.Errorf("input %d isn't one of the wallet's coins", i)
		}
		var wit wire.TxWitness
		var err error
		if txscript.IsPayToTaproot(p.PkScript) {
			wit, err = txscript.TaprootWitnessSignature(tx, hashes, i, p.Value, p.PkScript, txscript.SigHashDefault, k)
		} else {
			wit, err = txscript.WitnessSignature(tx, hashes, i, p.Value, p.PkScript, txscript.SigHashAll, k, true)
		}
		if err != nil {
			return err
		}
		tx.TxIn[i].Witness = wit
	}
	return nil
}

// scriptAddr is an address script as text (any SegWit or Taproot address).
func scriptAddr(script []byte, params *chaincfg.Params) (btcutil.Address, error) {
	_, addrs, _, err := txscript.ExtractPkScriptAddrs(script, params)
	if err != nil || len(addrs) != 1 {
		return nil, fmt.Errorf("not an address")
	}
	return addrs[0], nil
}
