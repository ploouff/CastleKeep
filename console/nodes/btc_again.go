package nodes

// Sending again, for Bitcoin and Litecoin. A transaction waits in the memory
// of the nodes until it's in a block. A home test chain forgets that list
// when it stops (it keeps only its blocks), and public nodes drop some. So
// each program keeps what it sent until it's in a block, also in its file,
// and sends it again when its node doesn't know it. (EVM chains: lost, in
// nodes/evm_public.go.)

import (
	"time"

	"github.com/btcsuite/btcd/wire"
)

// sentMost is how many of a program's own transactions are kept at most.
const sentMost = 200

// KeepSent remembers a transaction that was just sent.
func (c *ChainConn) KeepSent(tx *wire.MsgTx) {
	hash := tx.TxHash()
	for _, t := range c.Sent {
		if t.TxHash() == hash {
			return
		}
	}
	c.Sent = append(c.Sent, tx)
	if n := len(c.Sent) - sentMost; n > 0 {
		c.Sent = append([]*wire.MsgTx(nil), c.Sent[n:]...)
	}
}

// SendAgain looks at what was sent and isn't in a block yet, every
// SendAgainEvery, oldest first (a later one can spend an earlier one). It
// returns those given up on, because a block has another transaction that
// spends the same coin.
func (c *ChainConn) SendAgain() (gone []*wire.MsgTx) {
	if len(c.Sent) == 0 || time.Since(c.SentLook) < SendAgainEvery {
		return nil
	}
	c.SentLook = time.Now()
	if c.Height() <= 0 {
		return nil // the node isn't answering
	}
	var keep []*wire.MsgTx
	for _, tx := range c.Sent {
		if n, ok := c.Seen(tx.TxHash()); n > 0 {
			continue
		} else if !ok {
			if c.Missed(tx) {
				gone = append(gone, tx)
				continue
			}
			c.RPC.SendRawTransaction(tx)
		}
		keep = append(keep, tx)
	}
	c.Sent = keep
	return gone
}

// Overtaken: a coin tx spends was already spent in a block.
func (c *ChainConn) Overtaken(tx *wire.MsgTx) bool {
	for _, in := range tx.TxIn {
		op := in.PreviousOutPoint
		if n, _ := c.Seen(op.Hash); n > 0 && c.Spent(op) {
			return true
		}
	}
	return false
}

// Missed: tx was sent, but something else spent its coins first, so it will
// never be in a block. (No answer from the node says nothing. The node is
// asked again at the end: a block that came in between may have had tx, and
// then it's tx itself that spent them.)
func (c *ChainConn) Missed(tx *wire.MsgTx) bool {
	return tx != nil && c.Unknown(tx) && c.Overtaken(tx) && c.Unknown(tx)
}

// Spent: the node says for certain that op isn't there to spend. (unspent
// also answers no when the node doesn't answer at all, so nothing final may
// be concluded from that.)
func (c *ChainConn) Spent(op wire.OutPoint) bool {
	r, err := c.RPC.GetTxOut(&op.Hash, op.Index, true)
	if err != nil || r != nil {
		return false
	}
	c.thereMu.Lock()
	c.isGone(op, true) // stillThere
	c.thereMu.Unlock()
	return true
}

// SentRecs and sentLoad: the same list in a saved file.
func (c *ChainConn) SentRecs() (out []string) {
	for _, tx := range c.Sent {
		out = append(out, TxHex(tx))
	}
	return out
}

func (c *ChainConn) SentLoad(recs []string) error {
	c.Sent, c.SentLook = nil, time.Time{}
	for _, s := range recs {
		tx, err := ParseTxHex(s)
		if err != nil {
			return err
		}
		c.KeepSent(tx)
	}
	return nil
}
