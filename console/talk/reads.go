package talk

import (
	"encoding/json"
	"time"
)

// PageReads are what a wallet's page shows from the exchange: prices, cash
// and order books. Every open tab asks them for every chain every couple of
// seconds, so the page's reads (Wallet.look) reuse an answer for
// ReadCacheFor. The wallet's own checks (a swap's prices, say) always ask
// afresh (Wallet.call).
var PageReads = map[string]bool{"/v1/info": true, "/v1/cashbalance": true, "/v1/book": true, "/v1/eth/info": true, "/v1/starter/info": true, "/v1/first/info": true, CandlesPath: true, MarketsPath: true, AnnouncePath: true}

// Any other call (an order, a settlement, test cash...) forgets the reused
// answers, so the page shows the wallet's own changes at once. Except this
// one, which the wallet sends every couple of seconds while it has an open
// order: it hands out a fill to sign, and nothing changes until it's signed.
const FillsPath = "/v1/fills/next"

// ReadCacheFor is how long the page's reads reuse an answer.
var ReadCacheFor = 2 * time.Second

// MarketsPath is public and unsigned, like the candles: it's the same for everyone.
const MarketsPath = "/v1/markets"

// MarketCoin is one coin's last day.
type MarketCoin struct {
	Chain         string
	Price         int64 // now (millionths of a dollar)
	Open24        int64 `json:",omitempty"` // the price 24 hours ago; 0 = it had no price then
	High24, Low24 int64 `json:",omitempty"`
	Vol24         int64 // traded on this exchange in the last 24 hours, in 1e-8 coins
	// Spark: the price at the end of each hour of the last day, oldest first,
	// ending with Price (empty with fewer than two).
	Spark []int64 `json:",omitempty"`
	Live  bool    `json:",omitempty"` // the price follows the real market
}

type MarketsResp struct {
	Coins []MarketCoin
}

const CandlesPath = "/v1/candles"

// Candle is one period of a coin's price: when it starts (Unix seconds), its
// open, high, low and close (prices), and V, how much of the coin was traded
// on this exchange in it. In JSON: [T,O,H,L,C,V].
type Candle struct{ T, O, H, L, C, V int64 }

func (c Candle) MarshalJSON() ([]byte, error) {
	return json.Marshal([6]int64{c.T, c.O, c.H, c.L, c.C, c.V})
}

func (c *Candle) UnmarshalJSON(b []byte) error {
	var a [6]int64
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*c = Candle{a[0], a[1], a[2], a[3], a[4], a[5]}
	return nil
}

// CandlesReq asks for a coin's candles at one interval, from Since (Unix
// seconds; 0 = the newest candleMax). The last one may still be changing, so
// a page asks again from the start of its newest candle. Besides the kept
// intervals there are "1w" and "1mo" (UTC weeks from Monday and months, made
// from the days) and "all": every day there is, as days, weeks or months,
// whichever is finest with at most AllMost candles.
type CandlesReq struct {
	Chain, Interval string
	Since           int64
}
type CandlesResp struct {
	Chain    string
	Interval string // for "all": which one it is
	Candles  []Candle
	Price    int64    // the coin's price now
	Live     bool     `json:",omitempty"` // the price follows the real market
	Source   string   `json:",omitempty"` // where the last real price came from
	Note     string   // what the price is, for the page
	Mine     []WTrade `json:",omitempty"` // the asking wallet's own trades on this coin (added by the wallet)
}

// WTrade is one of the wallet's own trades, for its chart (saved).
type WTrade struct {
	Chain       string
	T           int64 // Unix seconds
	Side        string
	Price, Sats int64
}

const (
	AnnounceMost = 400 // characters
	ContactMost  = 160
)

const AnnouncePath = "/v1/announce"

// Announcement is the exchange's message now; ID 0: none.
type Announcement struct {
	ID   int64 // when it was posted (UnixMilli), so each one is shown once
	Text string
}

const AboutPath = "/v1/about"

// AboutResp is what an exchange calls itself. The ID is made once and kept in
// its file, so a wallet knows it again at another address.
type AboutResp struct {
	ID      string
	Name    string
	Contact string `json:",omitempty"` // who runs it, and how to reach them (exchange/announce.go)
}

// ExchangeEntry is one line of the list.
type ExchangeEntry struct {
	ID, Name string
	URL      string `json:",omitempty"` // on the computer it runs on; left out on a shared server
	Path     string // on the server's address
}

const (
	PageReadsN = 40 // reads in one request, at most

	PagesMost  = 100              // of these requests a second, for the whole exchange
	PageBig    = 16 << 10         // a bigger answer (a whole chart) isn't asked for again until the page wants it
	PageSlow   = 15 * time.Second // the longest an answer may be shown
	PageWanted = 10 * time.Second // what a page hasn't used for this long isn't asked for
	PageAlone  = 10 * time.Minute // an older exchange isn't tried again before this
)

const PagePath = "/v1/page"

const PageReadsPer = 4 // this many count as one more request (door/limits.go)

type PageReq struct {
	Account string
	Reads   []PageRead
}
type PageRead struct {
	Path string
	Body json.RawMessage
}
type PageResp struct {
	Answers []PageAnswer // in the order they were asked
	Again   int64        `json:",omitempty"` // milliseconds until it's worth asking again
}
type PageAnswer struct {
	Body json.RawMessage `json:",omitempty"`
	No   bool            `json:",omitempty"` // refused: its own address says why
}

const ReservesPath = "/v1/reserves"

const ReservesProof = "/v1/reserves/proof"
