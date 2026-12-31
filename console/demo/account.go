package demo

// One test account across every chain. The coins stay on their own chains
// (a wallet and a vault per chain), but the account has a single cash balance
// on the exchange, so dollars from selling one coin can buy another. Like any
// exchange balance, this cash is held by the exchange (it is not in a vault).

import (
	"fmt"
	"sort"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

// ------------------------------------------------------------------ swaps

// trader is what a swap needs from each chain's engine. Both engines provide
// it; the methods expect the engine's lock to be held.
type trader interface {
	talk.Engine
	lockTrade()
	unlockTrade()
	tradeReady() error
	TradePrice() int64
	canTrade(side string, sats int64) error
	recordTrade(side string, sats int64, label string)
	Log(kind, title, detail, txid string)
}

// Swap sells sats of one coin and buys another with the proceeds, as one
// order at the current prices. It is two vault states on two chains, not one
// transaction: the exchange signs the buying side first, and only then does
// the user sign the selling side, so the user never gives up the coin they
// sell without already holding the coin they buy.
func Swap(a *talk.Account, from, to talk.Engine, sats int64) error {
	if from == nil || to == nil {
		return basics.UserErr("Unknown chain.")
	}
	if from.Info().ID == to.Info().ID {
		return basics.UserErr("Pick two different coins to swap.")
	}
	sell, ok1 := from.(trader)
	buy, ok2 := to.(trader)
	if !ok1 || !ok2 {
		return basics.UserErr("That chain can't swap.")
	}
	// Lock both engines in a fixed order so two swaps can't wait on each other.
	pair := []trader{sell, buy}
	sort.Slice(pair, func(i, j int) bool { return pair[i].Info().ID < pair[j].Info().ID })
	for _, t := range pair {
		t.lockTrade()
		defer t.unlockTrade()
	}
	for _, t := range pair {
		if err := t.tradeReady(); err != nil {
			return err
		}
	}
	ft, tt := from.Info().Ticker, to.Info().Ticker
	if sats <= 0 {
		return basics.UserErr("Enter an amount above zero.")
	}
	if err := sell.canTrade("sell", sats); err != nil {
		return err
	}
	proceeds := basics.OrderCost(sats, sell.TradePrice()) // cents
	buyPrice := buy.TradePrice()
	got := basics.CoinsFor(proceeds, buyPrice)
	if got <= 0 {
		return basics.UserErr("That's too little %s to buy any %s.", ft, tt)
	}
	if err := buy.canTrade("buy", got); err != nil {
		return basics.UserErr("Can't buy %s with that: %s", basics.FmtCoin(got, tt), err.Error())
	}
	leftover := proceeds - basics.OrderCost(got, buyPrice) // rounding, a cent or less

	sellLabel := fmt.Sprintf("Swapped %s for %s (sold at %s)", basics.FmtCoin(sats, ft), basics.FmtCoin(got, tt), basics.FmtPrice(sell.TradePrice()))
	buyLabel := fmt.Sprintf("Swapped %s for %s (bought at %s)", basics.FmtCoin(sats, ft), basics.FmtCoin(got, tt), basics.FmtPrice(buyPrice))

	// Buying side first: the exchange commits to the coin you get.
	buy.recordTrade("buy", got, buyLabel)
	buy.Log("ok", buyLabel, fmt.Sprintf("Part of a swap with your %s vault. The exchange signed this side first, so you held it before you signed the %s sale.", ft, ft), "")
	// Then the selling side, which you sign.
	sell.recordTrade("sell", sats, sellLabel)
	cash := a.Cash()
	if leftover > 0 {
		cash = a.Add(leftover)
	}
	sell.Log("ok", sellLabel, fmt.Sprintf("Part of a swap with your %s vault. No cash changed hands; cash balance: %s.", tt, basics.FmtUSD(cash)), "")
	return nil
}
