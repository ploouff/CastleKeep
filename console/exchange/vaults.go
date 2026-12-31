package exchange

// Coins and vaults at the exchange, whatever network they're on. Trades, swaps,
// fills, the order book and the admin page only know these; what differs
// between the networks is behind anyVault's methods:
//
//   - Bitcoin and Litecoin: XChain and XVault (exchange/exchange.go)
//   - vaults in a contract, Solana's too: XEth and XEthVault (wallet/eth.go)
//
// So a rule about trading is written once (exchange/trade.go).

import (
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// XCoin is what the exchange keeps about a coin.
type XCoin struct {
	Ticker  string
	Price   int64
	Mode    string    // honest, offline, malicious
	Spare   *int64    // what it can still add to vaults, as last looked up (spareLook)
	SpareAt time.Time // when that was
}

// coin finds one (nil: the exchange doesn't have it).
func (x *Exchange) coin(chain string) *XCoin {
	if xe := x.EVM[chain]; xe != nil {
		return &xe.XCoin
	}
	if xc := x.Chains[chain]; xc != nil {
		return &xc.XCoin
	}
	return nil
}

// coinIDs are all its coins, in the usual order.
func (x *Exchange) coinIDs() []string {
	var ids []string
	for id := range x.Chains {
		ids = append(ids, id)
	}
	for id := range x.EVM {
		ids = append(ids, id)
	}
	nodes.SortChains(ids)
	return ids
}

func (x *Exchange) knownChain(id string) bool { return x.coin(id) != nil }

func (x *Exchange) modeOf(chain string) string {
	if c := x.coin(chain); c != nil {
		return c.Mode
	}
	return "offline"
}

func (x *Exchange) PriceOf(chain string) (price int64, ticker string, err error) {
	c := x.coin(chain)
	if c == nil {
		return 0, "", noCoin(chain)
	}
	return c.Price, c.Ticker, nil
}

func (x *Exchange) SetPrice(chain string, price int64) {
	c := x.coin(chain)
	if c == nil {
		return
	}
	c.Price = price
	x.candlesFor(chain).sample(price, time.Now()) // the price history (exchange/chart_prices.go)
}

func noCoin(chain string) error {
	if c, ok := nodes.EVMByID(chain); ok {
		return basics.UserErr("This exchange has no %s.", c.Name)
	}
	return basics.UserErr("Unknown chain.")
}

// VaultBase is what the exchange keeps about any vault.
type VaultBase struct {
	Account, Chain string
	Settling       bool // a settlement was signed: no more trades, or the old split could be settled later
	Exiting        bool // an exit request was seen
	PutBack        bool // the exchange's file was an older copy, and the wallet hasn't shown what it has yet (exchange/put_back.go); saved
	touched        bool // asked for since its record in the file was made (exchange/save.go)
	Events         []string
}

func (b *VaultBase) base() *VaultBase { return b }

// anyVault is a vault at the exchange.
type anyVault interface {
	base() *VaultBase
	vid() string      // its name here
	begun() bool      // both sides signed its start
	over() bool       // it has closed
	now() rules.Split // who owns what: its newest state (Index -1: none yet)
	open() bool       // it has a state and hasn't closed

	// pending is what the wallet still has to sign, and the split it leads to.
	// nil: nothing.
	pending() (*Deal, rules.Split)
	// idle: nothing at all is under way.
	idle() bool

	// there: its coins are on the chain and nobody is leaving.
	there(x *Exchange) error
	// room: it can take another offer.
	room() error
	// propose makes its next state. keep(true) puts it on offer with the deal
	// it's for, keep(false) takes it back.
	propose(x *Exchange, next rules.Split, uHash []byte, label string, d Deal) (off talk.SwapOfferLeg, keep func(bool), err error)

	// The wallet's answer to an offer: its signature, and on Bitcoin and
	// Litecoin its secret for the state before.
	//
	// answered: it's the answer to the offer that was recorded last.
	answered(index int, sig, secret []byte) bool
	// stillThere: the vault can still move on to what was offered.
	stillThere(x *Exchange) error
	// take checks it, and signs where the exchange signs last.
	take(x *Exchange, sig, secret []byte) error
	// advance: the state on offer is the newest now. It says what it was.
	advance() (label string)
	// forget: the wallet gives up on the offer.
	forget(secret []byte)
}

// Deal is what's agreed about a pending state besides the coins themselves.
type Deal struct {
	Kind  string // "order"; "splice" (Bitcoin and Litecoin); "open", "fund" (the exchange's deposit is on its way), "capacity" (the others)
	Side  string // "buy", "sell", "swap-buy", "swap-sell", "fill-buy", "fill-sell", "fill-pay"
	Sats  int64
	cost  int64     // the cash it moves, with the fee in it
	fee   int64     //
	leg   *FillLeg  // the order book fill it's for, if any: done once the trade is recorded
	after string    // it comes after this sale, which pays for it (NewSale); "" once that's signed
	sale  string    // it is that sale
	at    time.Time // when it was offered
}

// trade is the trade a vault has on offer, nil if it has none.
func trade(v anyVault) *Deal {
	if d, _ := v.pending(); d != nil && d.Kind == "order" {
		return d
	}
	return nil
}

// eachVault goes through all of the exchange's vaults, in no order.
func (x *Exchange) eachVault(f func(anyVault)) {
	for _, v := range x.Vaults {
		f(v)
	}
	for _, xe := range x.EVM {
		for _, v := range xe.Vaults {
			f(v)
		}
	}
}

// vaultsOn goes through those of one coin.
func (x *Exchange) vaultsOn(chain string, f func(anyVault)) {
	if xe := x.EVM[chain]; xe != nil {
		for _, v := range xe.Vaults {
			f(v)
		}
		return
	}
	for _, v := range x.Vaults {
		if v.Chain == chain {
			f(v)
		}
	}
}

// find looks a vault up by its name, nil if there's none like it.
func (x *Exchange) find(chain, id string) anyVault {
	if xe := x.EVM[chain]; xe != nil {
		if v := xe.Vaults[id]; v != nil {
			return v
		}
		return nil
	}
	if v := x.Vaults[id]; v != nil && v.Chain == chain {
		return v
	}
	return nil
}

// vaultAt is find for a request about that vault: its record gets written
// again, and it says why if it can't be worked with.
func (x *Exchange) vaultAt(chain, id string) (anyVault, error) {
	if x.coin(chain) == nil {
		return nil, noCoin(chain)
	}
	if x.EVM[chain] != nil {
		_, v, err := x.ethVault(chain, id)
		if err != nil {
			return nil, err
		}
		return v, nil
	}
	v, _, err := x.vault(id)
	if err != nil {
		return nil, err
	}
	if v.Chain != chain {
		return nil, basics.UserErr("Unknown vault.")
	}
	return v, nil
}

// ownVault is vaultAt for a vault that has to be this account's.
func (x *Exchange) ownVault(chain, id, account string) (anyVault, error) {
	v, err := x.vaultAt(chain, id)
	if err == nil && v.base().Account != account {
		return nil, basics.UserErr("That vault belongs to another account.")
	}
	return v, err
}
