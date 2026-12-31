package wallet

// Bitcoin's public signet for the separate programs:
//
//	go run . chains -network signet
//
// Signet is a public test network: real blocks about every 10 minutes, made
// by the network, and coins with no value that you get from a public signet
// faucet. Nothing can be mined here and there is no built-in faucet, so the
// node runs with an address index, and the exchange and the wallets look up
// coins sent to their addresses themselves. Bitcoin only (Litecoin has no
// signet). Test networks only. Not audited.

import (
	"time"

	"castlekeep-console/nodes"
)

// Scan picks up coins sent to the wallet, on signet and on private chains whose
// node has an address index (w.mu held).
func (w *Wallet) Scan(wc *wChain, now bool) int64 {
	every := 15 * time.Second
	if wc.C.RPC.Kept == nil {
		every = 3 * time.Second // (its node is on this computer)
	}
	if wc.Cfg.Network != "signet" && !wc.Cfg.AddrIndex || !now && time.Since(wc.LastScan) < every {
		return 0
	}
	wc.LastScan = time.Now()
	wc.Scans++
	// The address shown for receiving (and the first key's) every time; the
	// receive addresses shown before now and then, in case coins are sent to
	// one again. Change and vault payouts the wallet learns as it sends or
	// sees them; all the same, a few of its other addresses are looked at each
	// time, round and round, so coins it lost track of (an older version could
	// forget some when it was closed at the wrong moment) turn up again.
	scripts := [][]byte{wc.Pay, wc.HD.Receive()}
	if now || wc.Scans%8 == 1 {
		for _, i := range wc.HD.Shown {
			scripts = append(scripts, wc.HD.Script(i))
		}
	}
	old := nodes.ScanOld
	if now {
		old = nodes.ScanOldNow
	}
	for n := old; n > 0; n-- {
		// (Also some it hasn't handed out yet, as far as its file knows.)
		if wc.OldAt >= wc.HD.Next+nodes.HDLookahead {
			wc.OldAt = 0
		}
		scripts = append(scripts, wc.HD.Script(wc.OldAt))
		wc.OldAt++
	}
	for _, s := range scripts { // (all in one request, see nodes/btc_keep.go)
		if a, err := nodes.ScriptAddr(s, &wc.Cfg.Params); err == nil {
			wc.C.RPC.Expect("searchrawtransactions", a.EncodeAddress(), 0, 0, 1000)
		}
	}
	var added int64
	done := map[string]bool{}
	for _, s := range scripts {
		if done[string(s)] {
			continue
		}
		done[string(s)] = true
		for _, u := range wc.C.CoinsTo(s, &wc.Cfg.Params) {
			if indexCoin(wc.Coins, u.Op) >= 0 {
				continue
			}
			if wc.Spent[u.Op] || wc.C.Spent(u.Op) {
				wc.HD.Used(s) // long gone, but the address isn't new any more
				continue
			}
			if wc.AddCoin(u.Op, u.Amt, s) {
				added += u.Amt
			}
		}
	}
	return added
}

// CheckCoins looks for coins sent to the wallet's signet address now.
func (w *Wallet) CheckCoins(chain string) (int64, error) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	wc, err := w.chain(chain)
	if err != nil {
		return 0, err
	}
	wc.C.RPC.Forget()
	return w.Scan(wc, true), nil
}

// Address is where to send coins to the wallet (shown on the page).
func (w *Wallet) Address(chain string) string {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if wc, ok := w.Chains[chain]; ok {
		return nodes.Address(wc.HD.Receive(), &wc.Cfg.Params)
	}
	return ""
}
