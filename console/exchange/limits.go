package exchange

import (
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/talk"
)

// SetLimits changes a shared exchange's limits (Shared sets DefaultLimits).
func (x *Exchange) SetLimits(l door.Limits) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.guard = door.NewGuard(l)
}

func (x *Exchange) limits() *door.Guard {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if !x.IsShared {
		return nil
	}
	return x.guard
}

// evmRoom checks an account may have another vault on an EVM chain or Solana.
// Its deposit is on the chain already, and can always be taken back out alone.
func (x *Exchange) evmRoom(xe *XEth, acct string) error {
	g := x.guard
	if !x.IsShared || g == nil || g.Vaults <= 0 {
		return nil
	}
	n := 0
	for _, v := range xe.Vaults {
		if v.Account == acct && !v.Closed {
			n++
		}
	}
	if n < g.Vaults {
		return nil
	}
	return basics.UserErr("An account can have at most %d %s vaults with this exchange on a shared server, and you have that many. Settle one first.", g.Vaults, xe.Ticker)
}

// AddRoom counts a deposit of the exchange's in one of an account's vaults:
// the exchange pays the network for each.
func (x *Exchange) AddRoom(acct, chain string) error {
	if g := x.guard; x.IsShared && g != nil && !g.AddsLately.Allow(acct+" "+chain) {
		return basics.LimitErr(fmt.Sprintf("The exchange has added to this vault %d times today, the most it does in a day. Try again in an hour or so.", g.Adds))
	}
	return nil
}

// VaultRoom checks an account may open another Bitcoin/Litecoin vault.
// Vaults it asked keys for but never signed hold no coins: those are
// dropped first. (x.mu held.)
func (x *Exchange) VaultRoom(acct string) error {
	g := x.guard
	if !x.IsShared || g == nil || g.Vaults <= 0 {
		return nil
	}
	count := func() int {
		n := 0
		for _, v := range x.Vaults {
			if v.Account == acct && v.Closed == "" {
				n++
			}
		}
		return n
	}
	if count() < g.Vaults {
		return nil
	}
	for id, v := range x.Vaults {
		if v.Account == acct && !v.Opened && len(v.States) == 0 {
			delete(x.Vaults, id)
		}
	}
	if count() < g.Vaults {
		return nil
	}
	return basics.UserErr("An account can have at most %d vaults with this exchange on a shared server, and you have that many. Settle one first.", g.Vaults)
}

// OrderRoom checks an account may place another order. (x.mu held.)
func (x *Exchange) OrderRoom(acct string) error {
	g := x.guard
	if !x.IsShared || g == nil || g.Orders <= 0 {
		return nil
	}
	n := 0
	for _, b := range x.Books {
		for _, o := range b.Orders {
			if o.Account == acct && o.Live() {
				n++
			}
		}
	}
	if n >= g.Orders {
		return basics.UserErr("An account can have at most %d open orders on a shared server (stop orders waiting count too), and you have that many. Cancel one first.", g.Orders)
	}
	return nil
}

// CashToAdd is how much "Add test cash" adds for an account. (x.mu held.)
func (x *Exchange) CashToAdd(acct string) (int64, error) {
	g := x.guard
	if !x.IsShared || g == nil || g.CashCents <= 0 {
		return talk.TestCashCents, nil
	}
	room := g.CashCents - x.CashOf[acct]
	if room <= 0 {
		return 0, basics.UserErr("You have %s of test cash already; on a shared server \"Add test cash\" stops at %s.", basics.FmtUSD(x.CashOf[acct]), basics.FmtUSD(g.CashCents))
	}
	return min(room, talk.TestCashCents), nil
}
