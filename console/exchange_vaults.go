package main

// Coins and vaults at the exchange, whatever network they're on. Trades, swaps,
// fills, the order book and the admin page only know these; what differs
// between the networks is behind anyVault's methods:
//
//   - Bitcoin and Litecoin: xChain and xVault (exchange.go)
//   - vaults in a contract, Solana's too: xEth and xEthVault (vault_eth.go)
//
// So a rule about trading is written once (exchange_trade.go).

import (
	"time"
)

// xCoin is what the exchange keeps about a coin.
type xCoin struct {
	ticker  string
	price   int64
	mode    string    // honest, offline, malicious
	spare   *int64    // what it can still add to vaults, as last looked up (spareLook)
	spareAt time.Time // when that was
}

// coin finds one (nil: the exchange doesn't have it).
func (x *Exchange) coin(chain string) *xCoin {
	if xe := x.evm[chain]; xe != nil {
		return &xe.xCoin
	}
	if xc := x.chains[chain]; xc != nil {
		return &xc.xCoin
	}
	return nil
}

// coinIDs are all its coins, in the usual order.
func (x *Exchange) coinIDs() []string {
	var ids []string
	for id := range x.chains {
		ids = append(ids, id)
	}
	for id := range x.evm {
		ids = append(ids, id)
	}
	sortChains(ids)
	return ids
}

func (x *Exchange) knownChain(id string) bool { return x.coin(id) != nil }

func (x *Exchange) modeOf(chain string) string {
	if c := x.coin(chain); c != nil {
		return c.mode
	}
	return "offline"
}

func (x *Exchange) priceOf(chain string) (price int64, ticker string, err error) {
	c := x.coin(chain)
	if c == nil {
		return 0, "", noCoin(chain)
	}
	return c.price, c.ticker, nil
}

func (x *Exchange) setPrice(chain string, price int64) {
	c := x.coin(chain)
	if c == nil {
		return
	}
	c.price = price
	x.candlesFor(chain).sample(price, time.Now()) // the price history (chart_prices.go)
}

func noCoin(chain string) error {
	if c, ok := evmByID(chain); ok {
		return userErr("This exchange has no %s.", c.Name)
	}
	return userErr("Unknown chain.")
}

// vaultBase is what the exchange keeps about any vault.
type vaultBase struct {
	account, chain string
	settling       bool // a settlement was signed: no more trades, or the old split could be settled later
	exiting        bool // an exit request was seen
	putBack        bool // the exchange's file was an older copy, and the wallet hasn't shown what it has yet (app_put_back.go); saved
	touched        bool // asked for since its record in the file was made (app_save.go)
	events         []string
}

func (b *vaultBase) base() *vaultBase { return b }

// anyVault is a vault at the exchange.
type anyVault interface {
	base() *vaultBase
	vid() string // its name here
	begun() bool // both sides signed its start
	over() bool  // it has closed
	now() split  // who owns what: its newest state (Index -1: none yet)
	open() bool  // it has a state and hasn't closed

	// pending is what the wallet still has to sign, and the split it leads to.
	// nil: nothing.
	pending() (*deal, split)
	// idle: nothing at all is under way.
	idle() bool

	// there: its coins are on the chain and nobody is leaving.
	there(x *Exchange) error
	// room: it can take another offer.
	room() error
	// propose makes its next state. keep(true) puts it on offer with the deal
	// it's for, keep(false) takes it back.
	propose(x *Exchange, next split, uHash []byte, label string, d deal) (off SwapOfferLeg, keep func(bool), err error)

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

// deal is what's agreed about a pending state besides the coins themselves.
type deal struct {
	kind  string // "order"; "splice" (Bitcoin and Litecoin); "open", "fund" (the exchange's deposit is on its way), "capacity" (the others)
	side  string // "buy", "sell", "swap-buy", "swap-sell", "fill-buy", "fill-sell", "fill-pay"
	sats  int64
	cost  int64     // the cash it moves, with the fee in it
	fee   int64     //
	leg   *fillLeg  // the order book fill it's for, if any: done once the trade is recorded
	after string    // it comes after this sale, which pays for it (newSale); "" once that's signed
	sale  string    // it is that sale
	at    time.Time // when it was offered
}

// trade is the trade a vault has on offer, nil if it has none.
func trade(v anyVault) *deal {
	if d, _ := v.pending(); d != nil && d.kind == "order" {
		return d
	}
	return nil
}

// eachVault goes through all of the exchange's vaults, in no order.
func (x *Exchange) eachVault(f func(anyVault)) {
	for _, v := range x.vaults {
		f(v)
	}
	for _, xe := range x.evm {
		for _, v := range xe.vaults {
			f(v)
		}
	}
}

// vaultsOn goes through those of one coin.
func (x *Exchange) vaultsOn(chain string, f func(anyVault)) {
	if xe := x.evm[chain]; xe != nil {
		for _, v := range xe.vaults {
			f(v)
		}
		return
	}
	for _, v := range x.vaults {
		if v.chain == chain {
			f(v)
		}
	}
}

// find looks a vault up by its name, nil if there's none like it.
func (x *Exchange) find(chain, id string) anyVault {
	if xe := x.evm[chain]; xe != nil {
		if v := xe.vaults[id]; v != nil {
			return v
		}
		return nil
	}
	if v := x.vaults[id]; v != nil && v.chain == chain {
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
	if x.evm[chain] != nil {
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
	if v.chain != chain {
		return nil, userErr("Unknown vault.")
	}
	return v, nil
}

// ownVault is vaultAt for a vault that has to be this account's.
func (x *Exchange) ownVault(chain, id, account string) (anyVault, error) {
	v, err := x.vaultAt(chain, id)
	if err == nil && v.base().account != account {
		return nil, userErr("That vault belongs to another account.")
	}
	return v, err
}
