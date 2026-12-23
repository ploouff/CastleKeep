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
		n, ok := c.seen(tx.TxHash())
		if n > 0 {
			continue
		}
		if !ok {
			if c.overtaken(tx) {
				gone = append(gone, tx)
				continue
			}
			c.rpc.SendRawTransaction(tx, true)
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

// spent: the node says for certain that op isn't there to spend. (unspent
// also answers no when the node doesn't answer at all, so nothing final may
// be concluded from that.)
func (c *chainConn) spent(op wire.OutPoint) bool {
	r, err := c.rpc.GetTxOut(&op.Hash, op.Index, true)
	return err == nil && r == nil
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
