package demo

import (
	"fmt"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

func (e *UTXOEngine) signet() bool { return e.Cfg.Network == "signet" }

// waitSynced waits until the node has caught up with the signet.
func (e *UTXOEngine) waitSynced() error {
	for i := 0; ; i++ {
		info, err := e.RPC.GetBlockChainInfo()
		if err == nil && info.Headers > 0 && info.Blocks >= info.Headers {
			if h, err := chainhash.NewHashFromStr(info.BestBlockHash); err == nil {
				if hdr, err := e.RPC.GetBlockHeader(h); err == nil && time.Since(hdr.Timestamp) < 3*time.Hour {
					e.Mu.Lock()
					e.Log("info", "Signet ready", fmt.Sprintf("Caught up with Bitcoin's signet at block %d.", info.Blocks), "")
					e.progress, e.ready = "Ready", true
					e.Mu.Unlock()
					return nil
				}
			}
		}
		e.Mu.Lock()
		if err != nil {
			e.progress = "Waiting for the signet node…"
		} else if info.Headers == 0 {
			e.progress = "Looking for signet peers…"
		} else {
			day := ""
			if h, err := chainhash.NewHashFromStr(info.BestBlockHash); err == nil {
				if hdr, err := e.RPC.GetBlockHeader(h); err == nil {
					day = ", up to " + hdr.Timestamp.Format("2 Jan 2006")
				}
			}
			e.progress = fmt.Sprintf("Downloading Bitcoin's signet: block %d%s. Only the first start takes long (it can be hours).", info.Blocks, day)
		}
		e.Mu.Unlock()
		time.Sleep(5 * time.Second)
	}
}
