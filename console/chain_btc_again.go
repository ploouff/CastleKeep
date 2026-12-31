package main

// Sending again, for Bitcoin and Litecoin. A transaction waits in the memory
// of the nodes until it's in a block. A home test chain forgets that list
// when it stops (it keeps only its blocks), and public nodes drop some. So
// each program keeps what it sent until it's in a block, also in its file,
// and sends it again when its node doesn't know it. (EVM chains: lost, in
// chain_evm_public.go.)

import (
	"time"

	"github.com/btcsuite/btcd/wire"
)

// sentMost is how many of a program's own transactions are kept at most.
const sentMost = 200

// keepSent remembers a transaction that was just sent.
func (c *chainConn) keepSent(tx *wire.MsgTx) {
	hash := tx.TxHash()
	for _, t := range c.sent {
		if t.TxHash() == hash {
			return
		}
	}
	c.sent = append(c.sent, tx)
	if n := len(c.sent) - sentMost; n > 0 {
		c.sent = append([]*wire.MsgTx(nil), c.sent[n:]...)
	}
}

// sendAgain looks at what was sent and isn't in a block yet, every
// sendAgainEvery, oldest first (a later one can spend an earlier one). It
// returns those given up on, because a block has another transaction that
// spends the same coin.
func (c *chainConn) sendAgain() (gone []*wire.MsgTx) {
	if len(c.sent) == 0 || time.Since(c.sentLook) < sendAgainEvery {
		return nil
	}
	c.sentLook = time.Now()
	if c.height() <= 0 {
		return nil // the node isn't answering
	}
	var keep []*wire.MsgTx
	for _, tx := range c.sent {
		if n, ok := c.seen(tx.TxHash()); n > 0 {
			continue
		} else if !ok {
			if c.missed(tx) {
				gone = append(gone, tx)
				continue
			}
			c.rpc.SendRawTransaction(tx)
		}
		keep = append(keep, tx)
	}
	c.sent = keep
	return gone
}

// overtaken: a coin tx spends was already spent in a block.
func (c *chainConn) overtaken(tx *wire.MsgTx) bool {
	for _, in := range tx.TxIn {
		op := in.PreviousOutPoint
		if n, _ := c.seen(op.Hash); n > 0 && c.spent(op) {
			return true
		}
	}
	return false
}

// missed: tx was sent, but something else spent its coins first, so it will
// never be in a block. (No answer from the node says nothing. The node is
// asked again at the end: a block that came in between may have had tx, and
// then it's tx itself that spent them.)
func (c *chainConn) missed(tx *wire.MsgTx) bool {
	return tx != nil && c.unknown(tx) && c.overtaken(tx) && c.unknown(tx)
}

// never: nobody can leave the vault from generation g's output any more.
// Either a block has something else that spent that output, or the splice that
// makes it can't come any more, because a block has something else that spent
// the output before it (or what makes that one, and so on). missed can't tell
// the second for a payment further down such a chain: when the first of them is
// thrown out, the node forgets them all, and doesn't know what the later ones
// were to spend.
func (c *chainConn) never(gens []*vgen, g int) bool {
	if g < 0 || g >= len(gens) {
		return false
	}
	if c.missed(gens[g].exitTx) {
		return true
	}
	for ; g > 0; g-- {
		splice, before := gens[g].vaultOut.Hash, gens[g-1].vaultOut
		if !c.unknownID(splice) {
			return false
		}
		if n, _ := c.seen(before.Hash); n > 0 && c.spent(before) && c.unknownID(splice) {
			return true
		}
	}
	return false
}

// undone: what closed a vault, from generation g's output, isn't there any more
// and hasn't been in a block: something else came first, or nobody sends it.
// What this program sent itself it sends again (sendAgain), so that only counts
// as undone when it can't come any more. The vault is as it was before, then,
// and if that payment does come back, it's noticed like the first time.
func (c *chainConn) undone(tx *wire.MsgTx, gens []*vgen, g int) bool {
	if tx == nil || !c.unknown(tx) {
		return false
	}
	if c.missed(tx) || c.never(gens, g) {
		return true
	}
	hash := tx.TxHash()
	for _, t := range c.sent {
		if t.TxHash() == hash {
			return false
		}
	}
	return c.unknown(tx)
}

// post sends a transaction of the wallet's own. What it changes is written
// down first (mark, if any, which answers how to take it back) and saved, so
// a wallet that stops right after sending still knows. If the node doesn't
// answer, sendAgain sends it until it's in a block; if the node refuses it,
// everything is taken back. (w.mu held.)
func (w *Wallet) post(wc *wChain, tx *wire.MsgTx, mark func() func()) error {
	if err := w.postOr(wc, tx, mark); err != errQuiet {
		return err
	}
	return nil
}

// postOr is post for a caller that tells the user when the node didn't answer
// (errQuiet; nothing is taken back then).
func (w *Wallet) postOr(wc *wChain, tx *wire.MsgTx, mark func() func()) error {
	coins, sent, spent := append([]utxo(nil), wc.coins...), wc.c.sent, map[wire.OutPoint]bool{}
	for op := range wc.spent {
		spent[op] = true
	}
	undo := func() {}
	if mark != nil {
		undo = mark()
	}
	wc.learn(tx)
	wc.c.keepSent(tx)
	back := func() {
		undo()
		wc.coins, wc.c.sent, wc.spent = coins, sent, spent
	}
	if err := w.saveNow(); err != nil {
		back()
		return err
	}
	err := wc.c.send(tx)
	if err == nil || err == errQuiet {
		return err
	}
	back()
	w.save()
	return err
}

// unlearn takes back what learn noted for a transaction that didn't happen:
// the coins it paid the wallet never were, and those it spent are free again.
func (wc *wChain) unlearn(tx *wire.MsgTx) {
	for _, in := range tx.TxIn {
		delete(wc.spent, in.PreviousOutPoint)
	}
	hash := tx.TxHash()
	var coins []utxo
	for _, u := range wc.coins {
		if u.op.Hash != hash {
			coins = append(coins, u)
		}
	}
	wc.coins = coins
}

// spent: the node says for certain that op isn't there to spend. (unspent
// also answers no when the node doesn't answer at all, so nothing final may
// be concluded from that.)
func (c *chainConn) spent(op wire.OutPoint) bool {
	r, err := c.rpc.GetTxOut(&op.Hash, op.Index, true)
	if err != nil || r != nil {
		return false
	}
	c.thereMu.Lock()
	c.isGone(op, true) // stillThere
	c.thereMu.Unlock()
	return true
}

// sentRecs and sentLoad: the same list in a saved file.
func (c *chainConn) sentRecs() (out []string) {
	for _, tx := range c.sent {
		out = append(out, txHex(tx))
	}
	return out
}

func (c *chainConn) sentLoad(recs []string) error {
	c.sent, c.sentLook = nil, time.Time{}
	for _, s := range recs {
		tx, err := parseTxHex(s)
		if err != nil {
			return err
		}
		c.keepSent(tx)
	}
	return nil
}
