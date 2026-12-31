package talk

import (
	"time"

	"castlekeep-console/basics"

	"github.com/btcsuite/btcd/wire"
)

type FaucetReq struct {
	Chain  string
	Script []byte
	Addr   string // Ethereum address
	Sats   int64
}
type FaucetResp struct {
	Op  wire.OutPoint
	Amt int64
}
type MineReq struct {
	Chain string
	N     int
	Secs  int64 // Ethereum: skip the clock ahead instead
}

type InfoReq struct{ Chain string }
type InfoResp struct {
	Price int64
	Mode  string
	Live  bool   `json:",omitempty"` // the price follows the real market (exchange/chart_prices.go)
	Note  string `json:",omitempty"` // what the price is
	Spare *int64 `json:",omitempty"` // how much of the coin it can still lock in vaults (nil: it doesn't say)
	// The fee on trades at this price, and on orders in the order book, in
	// hundredths of a percent (exchange/fee.go).
	Fee, FeeBook int64 `json:",omitempty"`
}

const (
	FirstLeast  = 1000       // the least sent at once (0.00001)
	FirstMost   = 10_000_000 // and the most (0.1), if they aren't worth more than FirstWorth
	FirstWorth  = 1_000_00   // cents. They're sold without a trading fee, for opening a vault, not for trading
	FirstPerDay = 5          // how often a wallet can have them on one network in a day
	FirstKeep   = 7 * 24 * time.Hour
)

// FirstCoin is the coin that opening a vault of chain takes: for dollars it's
// their network's own.
func FirstCoin(chain string) string { return basics.NetOf(chain) }

// Messages. Chain is the vault's: the coins sent are FirstCoin(Chain)'s.
type FirstInfoReq struct{ Chain string }
type FirstInfoResp struct {
	On    bool
	Price int64 // of the coin that's sent
	Fee   int64 // what sending costs on its network, in the coin; it's part of the price
	Most  int64 // the most sent at once
}
type FirstReq struct {
	Account, Chain, Ref string
	Sats                int64
	MaxCents            int64  // the most the wallet pays for them, with the fee
	Script              []byte `json:",omitempty"` // Bitcoin, Litecoin: where to pay
	Addr                string `json:",omitempty"` // the others
}
type FirstResp struct {
	Sats, Cents, Price int64
	Tx                 string
	Op                 wire.OutPoint
}

// Messages.
type StarterInfoReq struct{ Account, Chain string }
type StarterInfoResp struct {
	Sats int64  // what a new wallet gets here; 0: none on offer
	Got  bool   // this wallet already had its starter coins here
	Note string // why it can't have them right now, if not
}
type StarterReq struct {
	Account, Chain string
	Script         []byte `json:",omitempty"` // Bitcoin: where to pay
	Addr           string `json:",omitempty"` // EVM: where to pay
}
type StarterResp struct {
	Sats int64
	Tx   string        // the payment's txid (Bitcoin) or hash (EVM)
	Op   wire.OutPoint // Bitcoin: the coin paid to the wallet
}
