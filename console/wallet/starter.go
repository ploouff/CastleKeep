package wallet

import (
	"encoding/hex"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcutil"
)

// Starter asks the exchange for this wallet's starter coins on chain.
func (w *Wallet) Starter(chain string) (int64, error) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	req := talk.StarterReq{Account: w.Account, Chain: chain}
	var wc *wChain
	if we := w.EVM[chain]; we != nil {
		req.Addr = we.Addr
	} else {
		var err error
		if wc, err = w.chain(chain); err != nil {
			return 0, err
		}
		req.Script = wc.HD.Receive()
	}
	var resp talk.StarterResp
	if err := w.Call("/v1/starter", req, &resp); err != nil {
		return 0, err
	}
	if wc != nil {
		// Only count a coin the node shows paying this wallet.
		r, err := wc.C.RPC.GetTxOut(&resp.Op.Hash, resp.Op.Index, true)
		if err != nil || r == nil {
			return 0, basics.UserErr("The exchange says it sent the starter coins, but the node doesn't show them yet. Press \"Check for coins\" in a moment.")
		}
		script, _ := hex.DecodeString(r.ScriptPubKey.Hex)
		if string(script) != string(req.Script) {
			return 0, basics.UserErr("The exchange's payment doesn't go to this wallet's address.")
		}
		amt, _ := btcutil.NewAmount(r.Value)
		resp.Sats = int64(amt)
		wc.AddCoin(resp.Op, resp.Sats, script)
	}
	return resp.Sats, nil
}

// StarterView is what the page shows about starter coins (nil: none here).
func (w *Wallet) StarterView(chain string, public bool) *talk.StarterView {
	if !public && !nodes.StarterLocal {
		return nil
	}
	var r talk.StarterInfoResp
	if w.Look("/v1/starter/info", talk.StarterInfoReq{Account: w.Account, Chain: chain}, &r) != nil || r.Sats <= 0 {
		return nil
	}
	return &talk.StarterView{Sats: r.Sats, Got: r.Got, Note: r.Note}
}
