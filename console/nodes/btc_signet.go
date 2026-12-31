package nodes

import (
	"bytes"

	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/wire"
)

func SignetConfig(btcdPath string) UTXOConfig {
	c := BTCConfig(btcdPath)
	c.Network, c.Params, c.CheckForks = "signet", chaincfg.SigNetParams, false
	c.Info.Name, c.Info.Signet = "Bitcoin signet", true
	c.Info.MineButtons = []talk.MineButton{}
	c.Info.DefaultLock, c.Info.DefaultOrder = "0.002", "0.001"
	c.Info.Model = "Bitcoin's public test network (signet): blocks come by themselves about every 10 minutes, and the coins have no value. " + c.Info.Model
	return c
}

// CoinsTo finds outputs that pay script, using the signet node's address
// index (mempool included).
func (c *ChainConn) CoinsTo(script []byte, params *chaincfg.Params) []UTXO {
	addr, err := ScriptAddr(script, params)
	if err != nil {
		return nil
	}
	txs, err := c.RPC.SearchRawTransactions(addr, 0, 1000)
	if err != nil {
		return nil // also "no transactions yet"
	}
	var out []UTXO
	for _, tx := range txs {
		for i, o := range tx.TxOut {
			if bytes.Equal(o.PkScript, script) {
				out = append(out, UTXO{wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i)}, o.Value, script})
			}
		}
	}
	return out
}

// AddNew adds coins that aren't in the list yet.
func AddNew(have []UTXO, found []UTXO) ([]UTXO, int64) {
	var added int64
	for _, f := range found {
		known := false
		for _, h := range have {
			known = known || h.Op == f.Op
		}
		if !known {
			have = append(have, f)
			added += f.Amt
		}
	}
	return have, added
}

// Address is a wallet script as a signet (or regtest) address for display.
func Address(script []byte, params *chaincfg.Params) string {
	a, err := ScriptAddr(script, params)
	if err != nil {
		return ""
	}
	return a.EncodeAddress()
}

// How many of the wallet's older addresses scan looks at each time, and when
// the user presses "Check for coins".
const ScanOld, ScanOldNow = 2, 40
