package demo

import (
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

// demoOrder is an order in the one-program console: both sides' part at the
// price now. t is the coin's engine, whose lock the caller holds.
func demoOrder(t trader, b *talk.TradeBook, side string, sats int64) error {
	if err := t.canTrade(side, sats); err != nil {
		return err
	}
	cost, coins := basics.OrderCost(sats, b.Price), basics.FmtCoin(sats, t.Info().Ticker)
	var cash int64
	label := fmt.Sprintf("Sold %s at %s", coins, basics.FmtPrice(b.Price))
	if side == "buy" {
		var err error
		if cash, err = b.Acct.Spend(cost); err != nil {
			return err
		}
		label = fmt.Sprintf("Bought %s at %s", coins, basics.FmtPrice(b.Price))
	} else {
		cash = b.Acct.Add(cost)
	}
	t.recordTrade(side, sats, label)
	t.Log("ok", label, fmt.Sprintf("Filled instantly on the order book. Cash balance: %s.", basics.FmtUSD(cash)), "")
	return nil
}
