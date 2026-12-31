package exchange

import (
	"fmt"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// scan picks up coins sent to the exchange's wallet on signet (x.mu held).
func (x *Exchange) scan(xc *XChain) {
	if xc.Cfg.Network != "signet" || time.Since(xc.LastScan) < 15*time.Second {
		return
	}
	xc.LastScan = time.Now()
	var added int64
	if xc.Coins, added = nodes.AddNew(xc.Coins, xc.C.CoinsTo(xc.Pay, &xc.Cfg.Params)); added > 0 {
		fmt.Printf("The exchange's wallet received %s on signet.\n", basics.FmtCoin(added, "sBTC"))
	}
}
