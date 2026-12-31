package main

// Dollars in a vault: using them. (chain_evm_dollars.go has the contract.)
//
// A dollar vault is like any other: a split both sides sign, settling with
// both signatures, and an exit window the user can start alone. So these are
// the usual steps with other names:
//
//   - Moving money in is buying dollars with the cash at the exchange, at $1:
//     a one-step buy (wallet_buy.go). The exchange puts its own dollars into
//     the vault, then one new split hands them over and takes the cash. A new
//     vault may start empty, or with the dollars in the user's own wallet.
//   - Moving money out is selling them for cash: one new split, at once.
//   - Buying a coin with them is a swap (vault_swap.go) from the dollar vault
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
//     over first (exchange_book.go). After a limit order to sell, the wallet
//     moves the money into the vault by itself, if asked to (moveInTick).
//
// Test networks only. Not audited.

import (
	"fmt"
	"math/big"
	"strings"
	"time"
)

// wholeCents: dollars only move in whole cents, so no fraction gets lost.
func wholeCents(chain string, sats int64) error {
	if isUSD(chain) && sats%usdCent != 0 {
		return userErr("Dollars move in whole cents.")
	}
	return nil
}

// addRange is the least and the most the exchange locks in a vault per request.
func addRange(chain string) (least, most int64) {
	if isUSD(chain) {
		return usdCent, 100_000 * unit
	}
	return buyAddLeast, buyAddMost
}

// addFee is the exchange's fee for that. Moving dollars costs none.
func addFee(chain string, sats int64) int64 {
	if isUSD(chain) {
		return 0
	}
	return capacityFee(sats)
}

// ready: the vault can take part in a trade right now.
func (o *buyVault) ready() bool {
	return o.open && o.leaving == "" && o.fault == "" && o.why == "" && !o.block && !o.unfinished && o.pending == 0
}

// payFrom says what's wrong with paying from the dollar vault, "" if nothing
// is; busy: it passes by itself.
func (o *buyVault) payFrom(t string) (why string, busy bool) {
	if t != "USD" { // a swap that gives a coin (wallet_buy.go)
		switch {
		case !o.open:
			return "You have no " + t + " in a vault. Lock some first.", false
		case o.leaving != "":
			return "Your " + t + " vault is closing.", false
		case o.fault != "":
			return "Your " + t + " vault has a problem: " + dot(o.fault) + " Request an exit.", false
		case !o.ready():
			return "Your " + t + " vault is waiting for a block.", true
		}
		return "", false
	}
	switch {
	case !o.open:
		return "You have no dollars in a vault. Move some in first.", false
	case o.leaving != "":
		return "Your dollar vault is closing.", false
	case o.fault != "":
		return "Your dollar vault has a problem: " + dot(o.fault) + " Request an exit.", false
	case !o.ready():
		return "Your dollar vault is waiting for a block.", true
	}
	return "", false
}

// dollarsAt is where dollars are, for people to read.
func dollarsAt(chain string) string {
	return "the vault on " + evmName(netOf(chain))
}

// usdGas checks that the wallet can pay the network for opening a dollar vault
// and, if needed, leaving it alone (w.mu held).
func (w *Wallet) usdGas(we *wEth) error {
	_, maxFee, err := we.c.feeCaps()
	if err != nil {
		return userErr("Couldn't ask the network for its fees. Try again in a moment.")
	}
	gas := new(big.Int).Mul(big.NewInt(buyGas), maxFee)
	gas.Add(gas, new(big.Int).Mul(we.c.postingFee(), big.NewInt(4)))
	bal, err := we.c.free(we.addr)
	if err != nil {
		return userErr("Couldn't ask the network for your balance. Try again in a moment.")
	}
	if bal.Cmp(gas) < 0 {
		net, _ := evmByID(netOf(we.id))
		return userErr("You need a little test %s in your wallet first, for %s's network fees: up to %s. It holds %s.", net.Ticker, net.Name, fmtCoin(fromWei(gas)+1, net.Ticker), fmtCoin(fromWei(bal), net.Ticker))
	}
	return nil
}

// SellToDollars sells a coin and has the money in a dollar vault (usd). With room
// there it's one swap. Otherwise the coin is sold for cash now, at the price
// now, and the cash then moves into the vault by itself.
func (w *Wallet) SellToDollars(chain, usd string, sats, worst int64) (string, error) {
	if isUSD(chain) {
		return "", userErr("Pick a coin to sell.")
	}
	var info InfoResp
	if err := w.look("/v1/info", InfoReq{chain}, &info); err != nil {
		return "", err
	}
	if err := worsePrice("sell", info.Price, worst, false); err != nil {
		return "", err
	}
	w.mu.Lock()
	if !isUSD(usd) || w.evm[usd] == nil {
		w.mu.Unlock()
		return "", userErr("There are no dollar vaults here.")
	}
	t := w.tickerOf(chain)
	o := w.buyLookVault(usd)
	w.mu.Unlock()
	if o.ready() && sats > 0 && o.exch/usdCent > orderCost(sats, info.Price+info.Price/50) { // (the price can move on the way)
		if err := w.swapFor(chain, usd, sats, 0, worst, 0, anyFee); err != nil {
			return "", err
		}
		return "Sold " + fmtCoin(sats, t) + ". The dollars are in your vault", nil
	}
	if err := w.OrderAt(chain, "sell", sats, worst); err != nil {
		return "", err
	}
	var cents int64
	w.mu.Lock()
	for f, i := w.first(), len(w.first().hist)-1; i >= 0; i-- {
		if e := f.hist[i]; e.Chain == chain && e.Kind == "sell" {
			cents = e.Cents
			break
		}
	}
	w.mu.Unlock()
	sold := fmt.Sprintf("Sold %s for %s", fmtCoin(sats, t), fmtCash(cents))
	if _, err := w.Buy(usd, cents*usdCent, 0); err != nil {
		return sold + ". The money is on the exchange, not in your vault yet: " + err.Error(), nil
	}
	return sold + ". The money is moving into your vault", nil
}

// moveInTick moves the money from sales that should end up in a dollar vault
// there. It runs after each of the wallet's ticks, without the wallet's lock.
func (w *Wallet) moveInTick() {
	for _, n := range usdNets {
		w.moveIn(n.ID)
	}
}

func (w *Wallet) moveIn(usd string) {
	w.mu.Lock()
	cents, b := w.intoVault[usd], w.buys[usd]
	if cents <= 0 || b != nil && b.End == "" || time.Now().Before(w.intoNext) {
		w.mu.Unlock()
		return
	}
	w.intoNext = time.Now().Add(buyRetry)
	o := w.buyLookVault(usd)
	why, busy := o.payFrom("USD")
	if why != "" {
		if !busy { // it was settled or left since: the money stays where it is
			delete(w.intoVault, usd)
			w.notify(usd, fmt.Sprintf("The %s from your limit orders stays on the exchange: your dollar vault isn't open.", fmtCash(cents)))
			w.save()
		}
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	var cash CashResp
	if w.look("/v1/cashbalance", CashReq{w.Account}, &cash) != nil {
		return
	}
	move := min(cents, cash.CashCents-cash.Hold) // (some of it may have been spent since)
	var how string
	var err error
	if move > 0 {
		how, err = w.BuyWith(BuyReq{Chain: usd, Sats: move * usdCent})
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil && !isUnfinished(err) {
		w.intoNext = time.Now().Add(time.Minute)
		return
	}
	if w.intoVault[usd] -= cents; w.intoVault[usd] <= 0 {
		delete(w.intoVault, usd)
	}
	if strings.HasPrefix(how, "Moved") { // done at once (otherwise buyDone says it)
		w.notify(usd, how+".")
	}
	w.save()
}

// markDollars marks the wallet's own sales whose money goes to the dollar vault,
// which the exchange doesn't know about (w.mu held).
func (w *Wallet) markDollars(mine []BookOrderView) {
	for i := range mine {
		if o := w.orders[mine[i].ID]; o != nil && o.With != "" {
			mine[i].With = o.With
		}
	}
}

// usdInfo is what the page knows about dollars.
func usdInfo(eth ChainInfo) ChainInfo {
	c, net := usdChain(usdOn(eth.ID)), evmName(eth.ID)
	on, _ := evmByID(eth.ID)
	i := eth
	i.ID, i.Name, i.Ticker, i.Color, i.Badge = c.ID, c.Name, c.Ticker, c.Color, c.Badge
	i.DefaultLock, i.DefaultOrder, i.Net = "100", "100", net
	where := "a local " + net + " test chain"
	if eth.Public {
		where = "the " + on.netName() + " test network"
	}
	what := "smart contract"
	if isSol(eth.ID) {
		what = "program"
	}
	i.Model = "Test dollars in a " + what + " on " + where + " (CastleVaultUSD). The rules are the same as for every other vault: both sides sign every split, a newer one always beats an older one, and you can get your share out without the exchange. The dollars are a made-up test token, worth nothing."
	return i
}
