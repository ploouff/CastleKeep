package main

// Shared types for every chain engine. Amounts are always in units of
// 0.00000001 of the chain's coin (satoshis for BTC, litoshis for LTC, and
// 10 gwei for ETH), so the interface formats every chain the same way.

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const unit = 100_000_000 // base units per coin

type MineButton struct {
	Label string `json:"label"`
	N     int    `json:"n,omitempty"`
	Secs  int64  `json:"secs,omitempty"`
	Title string `json:"title,omitempty"`
}

type ChainInfo struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Ticker       string       `json:"ticker"`
	ClockUnit    string       `json:"clockUnit"` // "blocks" or "seconds"
	BlockMinutes float64      `json:"blockMinutes"`
	MineButtons  []MineButton `json:"mineButtons"`
	ClaimLabel   string       `json:"claimLabel"`
	DefaultLock  string       `json:"defaultLock"`
	DefaultOrder string       `json:"defaultOrder"`
	Model        string       `json:"model"`              // one-line description of how the vault works here
	DualFund     bool         `json:"dualFund"`           // the exchange can lock buying capacity
	TestCash     bool         `json:"testCash"`           // a button to add test dollars
	Signet       bool         `json:"signet,omitempty"`   // Bitcoin's public signet: no mine buttons, no faucet
	EVM          bool         `json:"evm,omitempty"`      // runs the CastleVault contract (Ethereum, Polygon, Base, BNB Chain, Avalanche)
	Color        string       `json:"color,omitempty"`    // coin icon colour
	Badge        string       `json:"badge,omitempty"`    // coin icon text
	Public       bool         `json:"public,omitempty"`   // a public EVM test network (Sepolia, Amoy, ...): no mine buttons, no faucet
	Explorer     string       `json:"explorer,omitempty"` // that network's block explorer
	Net          string       `json:"net,omitempty"`      // dollars: the network they're on, "Base"
}

type ActionReq struct {
	Chain   string `json:"chain"`
	Action  string `json:"action"`
	Sats    int64  `json:"sats"`
	N       int    `json:"n"`
	Secs    int64  `json:"secs"`
	Price   int64  `json:"price"` // the "price" action, limit orders, and the worst price for "order" and "buy": millionths of a dollar per coin (base_price.go)
	Mode    string `json:"mode"`
	Side    string `json:"side"`
	By      string `json:"by"`
	On      bool   `json:"on"`
	To      string `json:"to"`      // swap: the chain whose coin you buy
	ID      int    `json:"id"`      // order book: the order to cancel
	PQ      bool   `json:"pq"`      // lock: a quantum-resistant vault (EVM chains, separate programs)
	Hidden  bool   `json:"hidden"`  // lock: a hidden-key vault (Bitcoin/Litecoin, separate programs; vault_btc_hidden.go)
	Trigger int64  `json:"trigger"` // place: a stop order's trigger price (exchange_book.go); 0 = none
	Trail   int64  `json:"trail"`   // place: a trailing stop, hundredths of a percent (exchange_book.go); 0 = none
	Link    int    `json:"link"`    // place: link the new order with this one (exchange_book.go); 0 = none
	Above   bool   `json:"above"`   // place: it starts when the price rises to the trigger (else falls to it)
	Until   int64  `json:"until"`   // place: good until this time, Unix seconds (exchange_book.go); 0 = until cancelled
	FillNow bool   `json:"fillNow"` // place: match what it can now and cancel the rest
	Address string `json:"address"` // send: where to (wallet_send.go)
	All     bool   `json:"all"`     // send: everything the wallet can send
	Text    string `json:"text"`    // send: what it's for (wallet_requests.go)
	Tell    bool   `json:"tell"`    // send to a username: they see who it's from
	Code    string `json:"code"`    // send: the check code of a payment link
	Pays    string `json:"pays"`    // send to a username: what the quote had in Friend.Pays (wallet_friends.go)
	Trust   bool   `json:"trust"`   // send to a username: also if it's another wallet than last time
	With    string `json:"with"`    // buy: "usd" pays from the dollar vault (vault_dollars.go); convert: the coin to give
	Least   int64  `json:"least"`   // convert: the least to get for it (wallet_buy.go)
	Fee     *int64 `json:"fee"`     // trades: the fee the page showed, hundredths of a percent (exchange_fee.go)
}

type Event struct {
	ID     int    `json:"id"`
	Height int64  `json:"height"`
	Time   string `json:"time"`
	Kind   string `json:"kind"` // info, ok, bad, warn, sign
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Txid   string `json:"txid,omitempty"`
}

type IO struct {
	Label string `json:"label"`
	Sats  int64  `json:"sats"`
	Ref   string `json:"ref"`
}

type TxInfo struct {
	before func(hash string) error // told the hash before it's sent, to save it (sendSigned)

	Txid    string `json:"txid"`
	Label   string `json:"label"`
	Path    string `json:"path"`
	Script  string `json:"script,omitempty"`
	Inputs  []IO   `json:"inputs"`
	Outputs []IO   `json:"outputs"`
	Status  string `json:"status"` // mempool, confirmed, rejected
	Height  int64  `json:"height,omitempty"`
	Error   string `json:"error,omitempty"`
	Seq     int    `json:"seq"`
}

type StateView struct {
	Index    int    `json:"index"`
	Label    string `json:"label"`
	UserSats int64  `json:"userSats"`
	ExchSats int64  `json:"exchSats"`
	Height   int64  `json:"height"`
	// Bitcoin and Litecoin only: the hash of this state's revocation secret,
	// and the secret itself once the exchange has handed it over.
	RevHash string `json:"revHash,omitempty"`
	Secret  string `json:"secret,omitempty"`
}

type VaultView struct {
	Status       string      `json:"status"`            // funding, agreeing, open, exit_pending, exit_window, ready, closing, closed
	Waiting      string      `json:"waiting,omitempty"` // agreeing: the deposit is in a block; what state #0 is waiting for
	Address      string      `json:"address"`
	Locked       int64       `json:"locked"`
	UserSats     int64       `json:"userSats"`
	ExchSats     int64       `json:"exchSats"`
	States       []StateView `json:"states"`
	ExitSent     bool        `json:"exitSent"`
	ClockStarted bool        `json:"clockStarted"`
	ClockTotal   int64       `json:"clockTotal"`
	ClockDone    int64       `json:"clockDone"`
	ClockReady   bool        `json:"clockReady"`
	BestState    int         `json:"bestState"` // Ethereum: newest state submitted in the window, -1 if none
	CloseTxid    string      `json:"closeTxid,omitempty"`
	CloseKind    string      `json:"closeKind,omitempty"`
	Scripts      []Labelled  `json:"scripts"`
	UserDeposit  int64       `json:"userDeposit"`
	ExchDeposit  int64       `json:"exchDeposit"`
	FundPending  bool        `json:"fundPending"`
	PQ           *PQView     `json:"pq,omitempty"`     // a quantum-resistant vault (vault_eth_quantum.go)
	Hidden       bool        `json:"hidden,omitempty"` // a hidden-key vault (vault_btc_hidden.go)
	// Bitcoin and Litecoin only: the state the exchange published (-1 if
	// none), the delay on its share, and who took that share.
	Revocation     bool   `json:"revocation"`
	PenaltyDelay   int64  `json:"penaltyDelay,omitempty"`
	PublishedState int    `json:"publishedState"`
	PublishedBy    string `json:"publishedBy,omitempty"` // "exchange" or "user"
	SweepKind      string `json:"sweepKind,omitempty"`
	SweepTxid      string `json:"sweepTxid,omitempty"`
}

// PQView is how many one-time keys each side of a quantum-resistant vault has used.
type PQView struct {
	Used      int `json:"used"`      // yours
	TheirUsed int `json:"theirUsed"` // the exchange's, as far as your wallet has seen
	Total     int `json:"total"`     // pages for signing (one more is kept for the exit request)
}

type Labelled struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

type Snapshot struct {
	Chain       ChainInfo    `json:"chain"`
	Available   bool         `json:"available"`
	Unavailable string       `json:"unavailable,omitempty"`
	Ready       bool         `json:"ready"`
	Progress    string       `json:"progress"`
	InitErr     string       `json:"initErr,omitempty"`
	Height      int64        `json:"height"`
	Mempool     int          `json:"mempool"`
	ChainTime   string       `json:"chainTime,omitempty"`
	Price       int64        `json:"price"`               // millionths of a dollar per coin (base_price.go)
	PriceLive   bool         `json:"priceLive,omitempty"` // the price follows the real market (separate programs, chart_prices.go)
	PriceNote   string       `json:"priceNote,omitempty"` // what the price is
	Fee         int64        `json:"fee,omitempty"`       // the fee on trades, hundredths of a percent (separate programs, exchange_fee.go)
	FeeBook     int64        `json:"feeBook,omitempty"`   // and on orders in the order book
	Mode        string       `json:"mode"`
	Watchtower  bool         `json:"watchtower"`
	HasUserWT   bool         `json:"hasUserWatchtower"`
	WalletSats  int64        `json:"walletSats"`
	WalletPend  int64        `json:"walletPending"`
	CashCents   int64        `json:"cashCents"`
	ExchSats    int64        `json:"exchWalletSats"`
	Vault       *VaultView   `json:"vault"`
	Events      []Event      `json:"events"`
	Txs         []*TxInfo    `json:"txs"`
	ReceiveAddr string       `json:"receiveAddr,omitempty"`  // where to send coins to this wallet
	Who         string       `json:"who,omitempty"`          // separate programs: the wallet's name
	Bumpable    int          `json:"bumpable,omitempty"`     // separate programs: your transactions waiting for a block that can be sped up
	FeeNote     string       `json:"feeNote,omitempty"`      // separate programs: the fee rate and where it came from (chain_btc_fees.go)
	Earlier     string       `json:"earlier,omitempty"`      // separate programs, BTC/LTC: what's still to come from an earlier vault
	MaxLock     int64        `json:"maxLock,omitempty"`      // separate programs, BTC/LTC: the most one deposit can lock after its fee
	Book        *BookResp    `json:"book,omitempty"`         // separate programs: this coin's order book
	Tower       string       `json:"tower,omitempty"`        // separate programs: the separate watchtower, in a line
	ExchDown    string       `json:"exchangeDown,omitempty"` // separate programs: why the exchange can't be reached right now
	NodeDown    string       `json:"nodeDown,omitempty"`     // separate programs: the network's node isn't answering; what's shown is older
	Exchange    string       `json:"exchange,omitempty"`     // separate programs: the exchange's address
	KeyShown    *bool        `json:"keyShown,omitempty"`     // EVM: your address has sent a transaction, so its public key is on the chain
	PQReady     bool         `json:"pqReady,omitempty"`      // EVM, separate programs: a quantum-resistant vault can be opened here
	HiddenReady bool         `json:"hiddenReady,omitempty"`  // Bitcoin/Litecoin, separate programs: a hidden-key vault can be opened here
	TaprootSats int64        `json:"taprootSats,omitempty"`  // separate wallet: coins at its first, Taproot, address (wallet_addresses.go)
	Starter     *StarterView `json:"starter,omitempty"`      // separate programs, public test networks: starter coins the server gives new wallets
	CanSend     bool         `json:"canSend,omitempty"`      // separate programs: the wallet can send coins out (wallet_send.go)
	Unfinished  string       `json:"unfinished,omitempty"`   // separate programs: the last step here waits for the exchange's answer (vault_finish.go)
	CanBuy      bool         `json:"canBuy,omitempty"`       // separate programs: buying in one step (wallet_buy.go)
	Buy         *BuyView     `json:"buy,omitempty"`          // the one that's going on, or how the last one ended
}

// StarterView: the server gives each new wallet Sats here once (exchange_starter.go).
type StarterView struct {
	Sats int64  `json:"sats"`
	Got  bool   `json:"got"`            // this wallet already had them
	Note string `json:"note,omitempty"` // why not right now (today's are all given out)
}

type Engine interface {
	Info() ChainInfo
	Start()
	Stop()
	Snapshot() Snapshot
	Do(req ActionReq) error
	UseAccount(acct *Account)
}

// ------------------------------------------------------------------ shared helpers

var errUser = errors.New("")

func userErr(f string, a ...any) error { return fmt.Errorf("%w%s", errUser, fmt.Sprintf(f, a...)) }

func fmtCoin(s int64, ticker string) string {
	neg := s < 0
	if neg {
		s = -s
	}
	if ticker == "USD" { // dollars in a vault (vault_dollars.go): $1,234.56
		return strings.Repeat("-", map[bool]int{true: 1}[neg]) + fmtCash(s/usdCent)
	}
	str := fmt.Sprintf("%d.%08d", s/unit, s%unit)
	str = strings.TrimRight(strings.TrimRight(str, "0"), ".")
	if neg {
		str = "-" + str
	}
	return str + " " + ticker
}

func fmtUSD(cents int64) string {
	d := cents / 100
	s := fmt.Sprintf("%d", d)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return "$" + string(out)
}

// eventLog is embedded by engines.
type eventLog struct {
	logMu  sync.Mutex // two tabs can do things at once
	events []Event
	last   int // the newest event's number: they keep counting when old ones are dropped
}

// eventsKeep is how many events a page shows at most.
const eventsKeep = 300

func (l *eventLog) add(height int64, kind, title, detail, txid string) {
	l.logMu.Lock()
	defer l.logMu.Unlock()
	l.last++
	l.events = append(l.events, Event{
		ID: l.last, Height: height, Time: time.Now().Format("15:04:05"),
		Kind: kind, Title: title, Detail: detail, Txid: txid,
	})
	if n := len(l.events) - eventsKeep; n > 0 {
		l.events = append([]Event(nil), l.events[n:]...)
	}
}

// shown is the events for a snapshot.
func (l *eventLog) shown() []Event {
	l.logMu.Lock()
	defer l.logMu.Unlock()
	return append([]Event(nil), l.events...)
}

// tradeBook is the trading state both engine types keep. The cash balance
// lives in the Account, which every chain shares.
type tradeBook struct {
	acct  *Account
	price int64
	mode  string
}

// UseAccount makes the engine share acct's cash balance with other chains.
func (t *tradeBook) UseAccount(acct *Account) { t.acct = acct }

func (t *tradeBook) tradePrice() int64 { return t.price }

// addTestCash is the "Add $10,000 test cash" button, on every chain.
func (t *tradeBook) addTestCash(log func(kind, title, detail, txid string)) {
	bal := t.acct.add(testCashCents)
	log("info", "Added $10,000 of test cash on the exchange",
		fmt.Sprintf("Your account's cash is now %s, shared by every coin. Like any exchange balance, the exchange holds this cash.", fmtUSD(bal)), "")
}

func describeHours(minutes float64) string {
	if minutes < 60 {
		return fmt.Sprintf("about %.0f minutes", minutes)
	}
	h := minutes / 60
	if h < 48 {
		return fmt.Sprintf("about %.0f hours", h)
	}
	return fmt.Sprintf("about %.0f days", h/24)
}
