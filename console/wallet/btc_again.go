package wallet

import (
	"castlekeep-console/nodes"

	"github.com/btcsuite/btcd/wire"
)

// post sends a transaction of the wallet's own (purse.post). A node that didn't
// answer is no error here: it's sent again until it's in a block. (w.mu held.)
func (w *Wallet) post(wc *wChain, tx *wire.MsgTx, mark func() func()) error {
	if err := wc.Post(tx, mark, w.SaveNow, w.Keep); err != nodes.ErrQuiet {
		return err
	}
	return nil
}
