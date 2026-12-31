package talk

import (
	"castlekeep-console/basics"
)

type PlaceReq struct {
	Account, Chain, VaultID, Side string
	Price                         int64 // millionths of a dollar per coin (basics/price.go)
	Sats                          int64
	PriceUnit                     int64  // PerDollar; 0 from a wallet made when prices were whole dollars, which is refused
	Trigger                       int64  `json:",omitempty"` // a stop order: waits until the coin's price reaches this (same unit); 0 = an ordinary order
	Above                         bool   `json:",omitempty"` // with Trigger: when the price rises to it; else when it falls to it
	Trail                         int64  `json:",omitempty"` // a trailing stop: the trigger follows the price at this distance, in hundredths of a percent; Trigger and Price are where it starts
	Link                          int    `json:",omitempty"` // link with this order of yours: once one starts or fills, the other is cancelled
	Until                         int64  `json:",omitempty"` // good until this time (Unix seconds): then what's left is cancelled; 0 = until cancelled
	FillNow                       bool   `json:",omitempty"` // match what it can now and cancel the rest straight away
	Ref                           string `json:",omitempty"` // the wallet's own name for it: the same request again places nothing new (wallet/finish.go)
	Pay                           string `json:",omitempty"` // a buy: pay from this dollar vault, not with cash
	Fee                           int64  `json:",omitempty"` // the rate the wallet agreed to (exchange/fee.go)
	Proto                         int    `json:",omitempty"` // CentProto (wallet/finish.go)
}
type PlaceResp struct {
	OrderID int
	Matched int64 // how much matched straight away
}
type CancelReq struct {
	Account string
	OrderID int
	Unknown bool `json:",omitempty"` // the wallet does not know the order, so it signs none of its fills (takeBack)
}
type BookReq struct{ Chain, Account string }
type BookLevel struct {
	Price, Sats int64
	House       int64 `json:",omitempty"` // how much of Sats is the exchange's own quote (exchange/maker.go)
}
type BookTrade struct {
	Price, Sats int64
	Time        string
}
type BookOrderView struct {
	ID                int
	Side, Status      string // status: open, waiting (a stop order whose trigger hasn't been reached), filled, cancelled
	Price, Sats, Left int64
	Note              string `json:",omitempty"` // why the exchange cancelled it, or when a stop order started
	Trigger           int64  `json:",omitempty"` // a stop order's trigger price (a trailing stop's, now)
	Above             bool   `json:",omitempty"` // it starts when the price rises to Trigger (else falls to it)
	Trail             int64  `json:",omitempty"` // a trailing stop: how far the trigger follows the price, hundredths of a percent
	Link              int    `json:",omitempty"` // the order it's linked with
	Until             int64  `json:",omitempty"` // good until this time (Unix seconds)
	Ref               string `json:",omitempty"` // the wallet's own name for it (PlaceReq.Ref)
	With              string `json:",omitempty"` // "usd": paid from the dollar vault (the wallet adds it to a sale whose money goes there)
}
type BookResp struct {
	Bids, Asks []BookLevel
	Trades     []BookTrade
	Mine       []BookOrderView
	Price      int64
	Maker      string      `json:",omitempty"` // what the exchange's own quotes are, if it has any here
	Triggers   bool        `json:",omitempty"` // the exchange takes stop orders (an older one doesn't)
	Trailing   bool        `json:",omitempty"` // the exchange takes trailing stops and linked orders
	Expiry     bool        `json:",omitempty"` // the exchange takes orders that expire (Until, FillNow)
	Dollars    bool        `json:",omitempty"` // the exchange takes buys paid from a dollar vault
	Hold       *OrdersHold `json:",omitempty"` // what your orders set aside
}
type FillReq struct {
	Account, Chain string
	UHash          []byte // Bitcoin/Litecoin: hash of the wallet's secret for the new state
	Proto          int    `json:",omitempty"` // CentProto (wallet/finish.go)
}
type FillOffer struct {
	OrderID int
	Side    string
	Price   int64
	Sats    int64
	Leg     *SwapOfferLeg // nil when nothing is waiting
	Pay     *SwapOfferLeg `json:",omitempty"` // paid from the dollar vault: that side, to be signed first
	Priced  bool          `json:",omitempty"` // Cost and Fee are what it comes to, in cents (wOrder.agrees)
	Cost    int64         `json:",omitempty"`
	Fee     int64         `json:",omitempty"`
	PutBack bool          `json:",omitempty"` // the wallet should show the exchange what it has (exchange/put_back.go)
}

// Orders that expire: how far ahead "good until" may be.
const (
	UntilLeast = 60              // a minute
	UntilMost  = 366 * 24 * 3600 // a year
)

// TriggerText says when a stop order starts, for messages and notes.
func TriggerText(trigger int64, above bool) string {
	if above {
		return "rises to " + basics.FmtPrice(trigger)
	}
	return "falls to " + basics.FmtPrice(trigger)
}

// OrdersHold is what an account's orders set aside: coins of its vault on one
// chain (Sell: its own, Buy: the exchange's) and cash, in cents.
type OrdersHold struct{ Sell, Buy, Cash int64 }

const WaitsFirst = "The other side's wallet signs first, because the price is away from the coin's price; yours follows by itself"
