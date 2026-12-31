package wallet

// Dollars in a vault: using them. (nodes/evm_dollars.go has the contract.)
//
// A dollar vault is like any other: a split both sides sign, settling with
// both signatures, and an exit window the user can start alone. So these are
// the usual steps with other names:
//
//   - Moving money in is buying dollars with the cash at the exchange, at $1:
//     a one-step buy (wallet/buy.go). The exchange puts its own dollars into
//     the vault, then one new split hands them over and takes the cash. A new
//     vault may start empty, or with the dollars in the user's own wallet.
//   - Moving money out is selling them for cash: one new split, at once.
//   - Buying a coin with them is a swap (exchange/swap.go) from the dollar vault
//     to the coin's vault, for an exact amount of the coin. Selling a coin
//     into the vault is a swap the other way.
//   - Dollars on one network move to another's vault the same way: a swap at $1
//     for $1, without a fee.
//   - Settling or leaving the vault pays the dollars to the user's own address.
//
// Dollars have no order book, price chart or market maker, and moving them
// costs no fee. Amounts are whole cents.
//
//   - A limit order to buy a coin can be paid from the vault: the dollars it
//     needs are set aside there, and each fill is a swap in which they're signed
//     over first (exchange/book.go). After a limit order to sell, the wallet
//     moves the money into the vault by itself, if asked to (moveInTick).
//
// Test networks only. Not audited.

import (
	"fmt"
	"math/big"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// ready: the vault can take part in a trade right now.
func (o *buyVault) ready() bool {
	return o.Open && o.leaving == "" && o.fault == "" && o.why == "" && !o.block && !o.unfinished && o.pending == 0
}

// payFrom says what's wrong with paying from the dollar vault, "" if nothing
// is; busy: it passes by itself.
func (o *buyVault) payFrom(t string) (why string, busy bool) {
	if t != "USD" { // a swap that gives a coin (wallet/buy.go)
		switch {
		case !o.Open:
			return "You have no " + t + " in a vault. Lock some first.", false
		case o.leaving != "":
			return "Your " + t + " vault is closing.", false
		case o.fault != "":
			return "Your " + t + " vault has a problem: " + basics.Dot(o.fault) + " Request an exit.", false
		case !o.ready():
			return "Your " + t + " vault is waiting for a block.", true
		}
		return "", false
	}
	switch {
	case !o.Open:
		return "You have no dollars in a vault. Move some in first.", false
	case o.leaving != "":
		return "Your dollar vault is closing.", false
	case o.fault != "":
		return "Your dollar vault has a problem: " + basics.Dot(o.fault) + " Request an exit.", false
	case !o.ready():
		return "Your dollar vault is waiting for a block.", true
	}
	return "", false
}

// usdGas checks that the wallet can pay the network for opening a dollar vault
// and, if needed, leaving it alone (w.mu held).
func (w *Wallet) usdGas(we *WEth) error {
	_, maxFee, err := we.C.FeeCaps()
	if err != nil {
		return basics.UserErr("Couldn't ask the network for its fees. Try again in a moment.")
	}
	gas := new(big.Int).Mul(big.NewInt(BuyGas), maxFee)
	gas.Add(gas, new(big.Int).Mul(we.C.PostingFee(), big.NewInt(4)))
	bal, err := we.C.Free(we.Addr)
	if err != nil {
		return basics.UserErr("Couldn't ask the network for your balance. Try again in a moment.")
	}
	if bal.Cmp(gas) < 0 {
		net, _ := nodes.EVMByID(basics.NetOf(we.id))
		return basics.UserErr("You need a little test %s in your wallet first, for %s's network fees: up to %s. It holds %s.", net.Ticker, net.Name, basics.FmtCoin(nodes.FromWei(gas)+1, net.Ticker), basics.FmtCoin(nodes.FromWei(bal), net.Ticker))
	}
	return nil
}

// SellToDollars sells a coin and has the money in a dollar vault (usd). With room
// there it's one swap. Otherwise the coin is sold for cash now, at the price
// now, and the cash then moves into the vault by itself.
func (w *Wallet) SellToDollars(chain, usd string, sats, worst int64) (string, error) {
	if basics.IsUSD(chain) {
		return "", basics.UserErr("Pick a coin to sell.")
	}
	var info talk.InfoResp
	if err := w.Look("/v1/info", talk.InfoReq{Chain: chain}, &info); err != nil {
		return "", err
	}
	if err := rules.WorsePrice("sell", info.Price, worst, false); err != nil {
		return "", err
	}
	w.Mu.Lock()
	if !basics.IsUSD(usd) || w.EVM[usd] == nil {
		w.Mu.Unlock()
		return "", basics.UserErr("There are no dollar vaults here.")
	}
	t := w.tickerOf(chain)
	o := w.BuyLookVault(usd)
	w.Mu.Unlock()
	if o.ready() && sats > 0 && o.exch/basics.USDCent > basics.OrderCost(sats, info.Price+info.Price/50) { // (the price can move on the way)
		if err := w.swapFor(chain, usd, sats, 0, worst, 0, anyFee); err != nil {
			return "", err
		}
		return "Sold " + basics.FmtCoin(sats, t) + ". The dollars are in your vault", nil
	}
	if err := w.OrderAt(chain, "sell", sats, worst); err != nil {
		return "", err
	}
	var cents int64
	w.Mu.Lock()
	for f, i := w.First(), len(w.First().Hist)-1; i >= 0; i-- {
		if e := f.Hist[i]; e.Chain == chain && e.Kind == "sell" {
			cents = e.Cents
			break
		}
	}
	w.Mu.Unlock()
	sold := fmt.Sprintf("Sold %s for %s", basics.FmtCoin(sats, t), basics.FmtCash(cents))
	if _, err := w.Buy(usd, cents*basics.USDCent, 0); err != nil {
		return sold + ". The money is on the exchange, not in your vault yet: " + err.Error(), nil
	}
	return sold + ". The money is moving into your vault", nil
}

// moveInTick moves the money from sales that should end up in a dollar vault
// there. It runs after each of the wallet's ticks, without the wallet's lock.
func (w *Wallet) moveInTick() {
	for _, n := range basics.USDNets {
		w.moveIn(n.ID)
	}
}

func (w *Wallet) moveIn(usd string) {
	w.Mu.Lock()
	cents, b := w.IntoVault[usd], w.Buys[usd]
	if cents <= 0 || b != nil && b.End == "" || time.Now().Before(w.IntoNext) {
		w.Mu.Unlock()
		return
	}
	w.IntoNext = time.Now().Add(BuyRetry)
	o := w.BuyLookVault(usd)
	why, busy := o.payFrom("USD")
	if why != "" {
		if !busy { // it was settled or left since: the money stays where it is
			delete(w.IntoVault, usd)
			w.notify(usd, fmt.Sprintf("The %s from your limit orders stays on the exchange: your dollar vault isn't open.", basics.FmtCash(cents)))
			w.Keep()
		}
		w.Mu.Unlock()
		return
	}
	w.Mu.Unlock()
	var cash talk.CashResp
	if w.Look("/v1/cashbalance", talk.CashReq{Account: w.Account}, &cash) != nil {
		return
	}
	move := min(cents, cash.CashCents-cash.Hold) // (some of it may have been spent since)
	var how string
	var err error
	if move > 0 {
		how, err = w.BuyWith(BuyReq{Chain: usd, Sats: move * basics.USDCent})
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if err != nil && !IsUnfinished(err) {
		w.IntoNext = time.Now().Add(time.Minute)
		return
	}
	if w.IntoVault[usd] -= cents; w.IntoVault[usd] <= 0 {
		delete(w.IntoVault, usd)
	}
	if strings.HasPrefix(how, "Moved") { // done at once (otherwise buyDone says it)
		w.notify(usd, how+".")
	}
	w.Keep()
}

// markDollars marks the wallet's own sales whose money goes to the dollar vault,
// which the exchange doesn't know about (w.mu held).
func (w *Wallet) markDollars(mine []talk.BookOrderView) {
	for i := range mine {
		if o := w.Placed[mine[i].ID]; o != nil && o.With != "" {
			mine[i].With = o.With
		}
	}
}

// USDInfo is what the page knows about dollars.
func USDInfo(eth talk.ChainInfo) talk.ChainInfo {
	c, net := nodes.USDChain(nodes.USDOn(eth.ID)), nodes.EVMName(eth.ID)
	on, _ := nodes.EVMByID(eth.ID)
	i := eth
	i.ID, i.Name, i.Ticker, i.Color, i.Badge = c.ID, c.Name, c.Ticker, c.Color, c.Badge
	i.DefaultLock, i.DefaultOrder, i.Net = "100", "100", net
	where := "a local " + net + " test chain"
	if eth.Public {
		where = "the " + on.NetName() + " test network"
	}
	what := "smart contract"
	if nodes.IsSol(eth.ID) {
		what = "program"
	}
	i.Model = "Test dollars in a " + what + " on " + where + " (CastleVaultUSD). The rules are the same as for every other vault: both sides sign every split, a newer one always beats an older one, and you can get your share out without the exchange. The dollars are a made-up test token, worth nothing."
	return i
}
