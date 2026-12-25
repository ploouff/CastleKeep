package main

// Prices. Every price is a whole number of millionths of a dollar per coin,
// so a coin worth a few cents has an exact price too:
//
//	47_589_020_000 = $47,589.02 (a bitcoin)
//	        60_910 = $0.06091   (a POL)
//
// Cash stays in cents. Amounts of a coin stay in units of 0.00000001 (unit).

import (
	"math"
	"math/bits"
	"strconv"
	"strings"
)

const perDollar = 1_000_000 // price units per dollar

// centParts is what orderCost counts in: that many parts of a cent (sats
// times price) make a cent.
const centParts = unit * perDollar / 100

// orderCost is what sats of a coin are worth at price, in cents (rounded down).
func orderCost(sats, price int64) int64 { return mulDiv64(sats, price, centParts) }

// tradeCost is what a trade moves in cents, before the fee. Parts of a cent
// are never given away: a buyer pays the next whole cent, a seller gets the
// last one. (Rounded down for both, a cent's worth of coins would be free with
// every small buy, and a robot can make a lot of those.)
func tradeCost(buy bool, sats, price int64) int64 {
	if buy {
		return mulDivUp(sats, price, centParts)
	}
	return orderCost(sats, price)
}

// coinsFor is how much of a coin cents buy at price (rounded down).
func coinsFor(cents, price int64) int64 {
	if price <= 0 {
		return 0
	}
	return mulDiv64(cents, centParts, price)
}

// mulDiv64 is a*b/c rounded toward zero (c > 0), without overflowing on the way.
// A result too big for an int64 comes back as the largest one.
func mulDiv64(a, b, c int64) int64 {
	neg := (a < 0) != (b < 0)
	hi, lo := bits.Mul64(uabs(a), uabs(b))
	q := uint64(math.MaxInt64)
	if hi < uint64(c) {
		q, _ = bits.Div64(hi, lo, uint64(c))
		q = min(q, math.MaxInt64)
	}
	if neg {
		return -int64(q)
	}
	return int64(q)
}

// divRest is a*b/c with what's left over (none of them negative, c > 0).
func divRest(a, b, c int64) (q, rest int64) {
	hi, lo := bits.Mul64(uint64(max(0, a)), uint64(max(0, b)))
	if hi >= uint64(c) {
		return math.MaxInt64, 0
	}
	n, r := bits.Div64(hi, lo, uint64(c))
	if n > math.MaxInt64 {
		return math.MaxInt64, 0
	}
	return int64(n), int64(r)
}

// mulDivUp is a*b/c rounded up (none of them negative, c > 0).
func mulDivUp(a, b, c int64) int64 {
	q, rest := divRest(a, b, c)
	if rest > 0 {
		q++
	}
	return q
}

func uabs(n int64) uint64 {
	if n < 0 {
		return uint64(-n)
	}
	return uint64(n)
}

// dollars is a whole number of dollars as a price.
func dollars(d int64) int64 { return d * perDollar }

// priceTick is the step prices move in around price: about five significant
// digits, never finer than a millionth of a dollar or coarser than a cent
// ($47,589.02, $35.109, $5.5890, $0.060910).
func priceTick(price int64) int64 {
	t := int64(1)
	for p := price; p >= 100_000; p /= 10 {
		t *= 10
	}
	return min(t, perDollar/100)
}

// roundPrice rounds price to its tick (to the nearest; at least one tick).
func roundPrice(price int64) int64 {
	t := priceTick(price)
	p := (price + t/2) / t * t
	return max(p, t)
}

// fmtPrice writes a price in dollars with at least two decimals and as many
// more as it needs ("$47,589.02", "$35.109", "$0.06091").
func fmtPrice(price int64) string {
	neg := price < 0
	p := uabs(price)
	whole, frac := p/perDollar, p%perDollar
	f := strings.TrimRight(strconv.FormatUint(frac+perDollar, 10)[1:], "0")
	for len(f) < 2 {
		f += "0"
	}
	s := strconv.FormatUint(whole, 10)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	if neg {
		return "-$" + string(out) + "." + f
	}
	return "$" + string(out) + "." + f
}

// parsePrice reads a price in dollars written as a decimal ("47589.02",
// "0.06091"); digits past the sixth decimal are dropped. 0 if it isn't one.
func parsePrice(s string) int64 {
	s = strings.TrimSpace(s)
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	if len(frac) > 6 {
		frac = frac[:6]
	}
	frac += strings.Repeat("0", 6-len(frac))
	w, err1 := strconv.ParseInt(whole, 10, 64)
	f, err2 := strconv.ParseInt(frac, 10, 64)
	if err1 != nil || err2 != nil || w < 0 || f < 0 || w > math.MaxInt64/perDollar-1 {
		return 0
	}
	return w*perDollar + f
}

// priceOK refuses a price outside $0.000001 to $10,000,000.
func priceOK(price int64) error {
	if price < 1 || price > dollars(10_000_000) {
		return userErr("Pick a price between $0.000001 and $10,000,000.")
	}
	return nil
}
