package exchange

// First coins (separate programs + browser wallet): opening a vault takes a
// little of the coin itself, for the deposit and the network's fees, and a new
// wallet has none. When it buys, the exchange sends it that little bit first
// and takes the price out of its cash, so nobody needs a faucet. It's a
// purchase, not a gift like starter coins (exchange/starter.go): the coins cost
// what they're worth plus the network fee of sending them, and nothing on top.
//
// The wallet names the most it pays and a Ref of its own. The same Ref always
// gets the same answer, so asking again after a lost answer costs nothing. The
// exchange writes a payment down before it sends it (exchange/pay.go).
// Test networks only. Not audited.

import (
	"math/big"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/wire"
)

// FirstTop is the most sent at once at this price.
func FirstTop(price int64) int64 {
	return max(talk.FirstLeast, min(talk.FirstMost, basics.CoinsFor(talk.FirstWorth, price)))
}

// firstPay is one payment (saved).
type firstPay struct {
	Chain, Account, Ref, Day string
	T, Sats, Cents, Price    int64
	Tx                       string
	Op                       wire.OutPoint // Bitcoin, Litecoin: the coin paid to the wallet
}

// FirstFee is about what sending coins costs the exchange (x.mu held).
func (x *Exchange) FirstFee(coin string) (int64, error) {
	if xe := x.EVM[coin]; xe != nil {
		if xe.C.Sol != nil {
			return nodes.SolUnits(basics.SolSignFee), nil
		}
		tip, most, err := xe.C.FeeCaps() // most = twice the base fee + tip
		if err != nil {
			return 0, err
		}
		wei := new(big.Int).Add(most, tip)
		wei.Mul(wei, big.NewInt(21_000/2))
		return nodes.FromWei(wei.Add(wei, xe.C.PostingFee())) + 1, nil
	}
	return x.Chains[coin].C.FeeFor(int64(nodes.ChildOverheadB + 2*nodes.ChildOutputVB + 58)), nil
}

func (x *Exchange) FirstInfo(r talk.FirstInfoReq) (talk.FirstInfoResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	coin := talk.FirstCoin(r.Chain)
	if !x.knownChain(r.Chain) || !x.knownChain(coin) || x.modeOf(r.Chain) == "offline" {
		return talk.FirstInfoResp{}, nil
	}
	price, ticker, err := x.PriceOf(coin)
	if err != nil || price <= 0 || x.priceFresh(coin, ticker) != nil {
		return talk.FirstInfoResp{}, nil
	}
	fee, err := x.FirstFee(coin)
	if err != nil {
		return talk.FirstInfoResp{}, nil
	}
	return talk.FirstInfoResp{On: true, Price: price, Fee: fee, Most: FirstTop(price)}, nil
}

// FirstVault: the account has a vault of chain that isn't closed (x.mu held).
func (x *Exchange) firstVault(acct, chain string) (has bool) {
	x.vaultsOn(chain, func(v anyVault) {
		if v.base().Account != acct || v.over() {
			return
		}
		if v, ok := v.(*XVault); ok && (len(v.Gens) == 0 || !x.Chains[chain].C.IsSeenID(v.Gen().VaultOut)) {
			return // without a deposit it's only an offer
		}
		has = true
	})
	return
}

// First sends a wallet its first coins and takes their price from its cash.
func (x *Exchange) First(r talk.FirstReq) (talk.FirstResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	coin := talk.FirstCoin(r.Chain)
	if !x.knownChain(r.Chain) || !x.knownChain(coin) {
		return talk.FirstResp{}, basics.UserErr("Unknown chain.")
	}
	if len(r.Ref) < 16 || len(r.Ref) > 64 {
		return talk.FirstResp{}, basics.UserErr("That request has no number of its own.")
	}
	n, day := 0, basics.Today()
	for _, f := range x.Firsts {
		if f.Account != r.Account || f.Chain != r.Chain {
			continue
		}
		if f.Ref == r.Ref { // the answer got lost
			return talk.FirstResp{Sats: f.Sats, Cents: f.Cents, Price: f.Price, Tx: f.Tx, Op: f.Op}, nil
		}
		if f.Day == day {
			n++
		}
	}
	price, ticker, err := x.PriceOf(coin)
	switch {
	case err != nil:
		return talk.FirstResp{}, err
	case x.modeOf(r.Chain) == "offline" || x.modeOf(coin) == "offline":
		return talk.FirstResp{}, basics.UserErr("The exchange is offline and isn't accepting orders.")
	case price <= 0:
		return talk.FirstResp{}, basics.UserErr("There's no price for this coin yet.")
	case r.Sats < talk.FirstLeast || r.Sats > FirstTop(price):
		return talk.FirstResp{}, basics.UserErr("The exchange sends between %s and %s as first coins.", basics.FmtCoin(talk.FirstLeast, ticker), basics.FmtCoin(FirstTop(price), ticker))
	case x.priceFresh(coin, ticker) != nil:
		return talk.FirstResp{}, x.priceFresh(coin, ticker)
	case x.firstVault(r.Account, r.Chain):
		return talk.FirstResp{}, basics.UserErr("First coins are for opening a vault, and you have one.")
	case n >= talk.FirstPerDay:
		return talk.FirstResp{}, basics.UserErr("You've had first coins %d times today. Try again tomorrow, or send some %s to your wallet.", n, ticker)
	}
	fee, err := x.FirstFee(coin)
	if err != nil {
		return talk.FirstResp{}, basics.UserErr("Couldn't ask the network for its fees. Try again in a moment.")
	}
	cents := basics.TradeCost(true, r.Sats+fee, price)
	if cents > r.MaxCents {
		return talk.FirstResp{}, basics.UserErr("Your first %s costs %s now, more than the %s it was. Try again.", ticker, basics.FmtCash(cents), basics.FmtCash(r.MaxCents))
	}
	if free := x.CashOf[r.Account] - x.cashReserved(r.Account) - x.CashHeld(r.Account, "", false); cents > free {
		return talk.FirstResp{}, basics.UserErr("Your first %s costs %s, and you have %s of cash free.", ticker, basics.FmtCash(cents), basics.FmtCash(max(0, free)))
	}
	p, err := x.payOut(coin, r.Script, r.Addr, r.Sats, "first coins", func(p talk.StarterResp) func() {
		x.cashMove(r.Account, -cents)
		now, firsts := time.Now(), x.Firsts
		var keep []firstPay
		for _, f := range firsts {
			if now.Unix()-f.T < int64(talk.FirstKeep/time.Second) {
				keep = append(keep, f)
			}
		}
		x.Firsts = append(keep, firstPay{Chain: r.Chain, Account: r.Account, Ref: r.Ref, Day: day, T: now.Unix(),
			Sats: r.Sats, Cents: cents, Price: price, Tx: p.Tx, Op: p.Op})
		return func() {
			x.cashMove(r.Account, cents)
			x.Firsts = firsts
		}
	})
	if err != nil {
		return talk.FirstResp{}, err
	}
	return talk.FirstResp{Sats: r.Sats, Cents: cents, Price: price, Tx: p.Tx, Op: p.Op}, nil
}
