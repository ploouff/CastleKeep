package rules

import (
	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

const FeeMost = 200 // the most either can be (2%); a wallet refuses more

// FeeOf is the fee on a trade worth cost cents.
func FeeOf(cost, rate int64) int64 {
	if cost <= 0 || rate <= 0 {
		return 0
	}
	return basics.MulDivUp(cost, rate, 10_000)
}

// WithFee is what the trade moves in cash: what a buyer pays, or a seller gets.
func WithFee(buy bool, cost, rate int64) int64 {
	if buy {
		return cost + FeeOf(cost, rate)
	}
	return cost - FeeOf(cost, rate)
}

// BeforeFee is the most a trade can be worth so that it and its fee cost no
// more than cents.
func BeforeFee(cents, rate int64) int64 {
	if cents <= 0 || rate <= 0 {
		return max(0, cents)
	}
	c := basics.MulDiv64(cents, 10_000, 10_000+rate)
	for c > 0 && WithFee(true, c, rate) > cents { // (the fee is rounded up)
		c--
	}
	return c
}

// SwapSums works a swap out, the same way on both sides: what the sale brings
// in cash, how much of the other coin that gets, what that takes in cash, and
// the fee, which is in one of the two. It comes out of a coin's sale; dollars
// from the vault pay it on top of what they buy (with got: exactly that much).
func SwapSums(from string, sats, got, priceFrom, priceTo, rate int64) (brings, gets, takes, fee int64) {
	if brings = basics.OrderCost(sats, priceFrom); !basics.IsUSD(from) {
		fee = FeeOf(brings, rate)
		brings -= fee
		gets = basics.CoinsFor(brings, priceTo)
		return brings, gets, basics.TradeCost(true, gets, priceTo), fee
	}
	if gets = got; gets == 0 {
		gets = basics.CoinsFor(BeforeFee(brings, rate), priceTo)
	}
	takes = basics.TradeCost(true, gets, priceTo)
	fee = FeeOf(takes, rate)
	return brings, gets, takes + fee, fee
}

// FeeCoin is the coin of a swap that the fee is on.
func FeeCoin(from, to string) string {
	if basics.IsUSD(from) {
		return to
	}
	return from
}

// WholeCents: dollars only move in whole cents, so no fraction gets lost.
func WholeCents(chain string, sats int64) error {
	if basics.IsUSD(chain) && sats%basics.USDCent != 0 {
		return basics.UserErr("Dollars move in whole cents.")
	}
	return nil
}

// AddRange is the least and the most the exchange locks in a vault per request.
func AddRange(chain string) (least, most int64) {
	if basics.IsUSD(chain) {
		return basics.USDCent, 100_000 * basics.Unit
	}
	return BuyAddLeast, buyAddMost
}

// AddFee is the exchange's fee for that. Moving dollars costs none.
func AddFee(chain string, sats int64) int64 {
	if basics.IsUSD(chain) {
		return 0
	}
	return CapacityFee(sats)
}

// DollarsAt is where dollars are, for people to read.
func DollarsAt(chain string) string {
	return "the vault on " + nodes.EVMName(basics.NetOf(chain))
}

const buyAddMost = 5 * basics.Unit // the most the exchange adds per request

const BuyAddLeast = 100_000 // and the least (0.001)

const (
	SendDust = 546 // the smallest payment (or change) worth an output, in sats

	// EVM: gas kept back while a vault is open, so the wallet can still leave
	// it alone (request the exit, submit a state, pay out). The
	// quantum-resistant contract's signatures need more.
	SendKeepGas   = 200_000
	SendKeepGasPQ = 600_000
)
