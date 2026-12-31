package basics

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

const PerDollar = 1_000_000 // price units per dollar

// CentParts is what OrderCost counts in: that many parts of a cent (sats
// times price) make a cent.
const CentParts = Unit * PerDollar / 100

// OrderCost is what sats of a coin are worth at price, in cents (rounded down).
func OrderCost(sats, price int64) int64 { return MulDiv64(sats, price, CentParts) }

// TradeCost is what a trade moves in cents, before the fee. Parts of a cent
// are never given away: a buyer pays the next whole cent, a seller gets the
// last one. (Rounded down for both, a cent's worth of coins would be free with
// every small buy, and a robot can make a lot of those.)
func TradeCost(buy bool, sats, price int64) int64 {
	if buy {
		return MulDivUp(sats, price, CentParts)
	}
	return OrderCost(sats, price)
}

// CoinsFor is how much of a coin cents buy at price (rounded down).
func CoinsFor(cents, price int64) int64 {
	if price <= 0 {
		return 0
	}
	return MulDiv64(cents, CentParts, price)
}

// MulDiv64 is a*b/c rounded toward zero (c > 0), without overflowing on the way.
// A result too big for an int64 comes back as the largest one.
func MulDiv64(a, b, c int64) int64 {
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

// DivRest is a*b/c with what's left over (none of them negative, c > 0).
func DivRest(a, b, c int64) (q, rest int64) {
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

// MulDivUp is a*b/c rounded up (none of them negative, c > 0).
func MulDivUp(a, b, c int64) int64 {
	q, rest := DivRest(a, b, c)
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

// Dollars is a whole number of dollars as a price.
func Dollars(d int64) int64 { return d * PerDollar }

// PriceTick is the step prices move in around price: about five significant
// digits, never finer than a millionth of a dollar or coarser than a cent
// ($47,589.02, $35.109, $5.5890, $0.060910).
func PriceTick(price int64) int64 {
	t := int64(1)
	for p := price; p >= 100_000; p /= 10 {
		t *= 10
	}
	return min(t, PerDollar/100)
}

// RoundPrice rounds price to its tick (to the nearest; at least one tick).
func RoundPrice(price int64) int64 {
	t := PriceTick(price)
	p := (price + t/2) / t * t
	return max(p, t)
}

// FmtPrice writes a price in dollars with at least two decimals and as many
// more as it needs ("$47,589.02", "$35.109", "$0.06091").
func FmtPrice(price int64) string {
	neg := price < 0
	p := uabs(price)
	whole, frac := p/PerDollar, p%PerDollar
	f := strings.TrimRight(strconv.FormatUint(frac+PerDollar, 10)[1:], "0")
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

// ParsePrice reads a price in dollars written as a decimal ("47589.02",
// "0.06091"); digits past the sixth decimal are dropped. 0 if it isn't one.
func ParsePrice(s string) int64 {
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
	if err1 != nil || err2 != nil || w < 0 || f < 0 || w > math.MaxInt64/PerDollar-1 {
		return 0
	}
	return w*PerDollar + f
}

// PriceOK refuses a price outside $0.000001 to $10,000,000.
func PriceOK(price int64) error {
	if price < 1 || price > Dollars(10_000_000) {
		return UserErr("Pick a price between $0.000001 and $10,000,000.")
	}
	return nil
}
