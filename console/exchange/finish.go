package exchange

import (
	"errors"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/wire"
)

// CashHeld is the cash an account's unfinished buys need, except on the vault
// skip; without fills, the order book's own count (cashReserved) has those.
func (x *Exchange) CashHeld(account, skip string, fills bool) (cents int64) {
	x.eachVault(func(v anyVault) {
		d, b := trade(v), v.base()
		if d != nil && d.after == "" && b.Account == account && talk.PaysSide(d.Side) && (fills || d.leg == nil) && talk.VaultKey(b.Chain, v.vid()) != skip {
			cents += d.cost
		}
	})
	return
}

// canPay checks, before an offer to buy is made on a vault, that the account
// has the cash for it beside what its other unfinished buys need. A fill's
// cash was set aside with its order; any other trade leaves alone what the
// account's orders have set aside.
func (x *Exchange) canPay(account, vault string, cost int64, fill bool) error {
	held, orders := x.CashHeld(account, vault, true), int64(0)
	if !fill {
		orders = x.cashReserved(account)
		held = x.CashHeld(account, vault, false)
	}
	switch free := x.CashOf[account] - held - orders; {
	case cost <= free:
		return nil
	case orders > 0:
		return basics.UserErr("That costs %s and you have %s of cash free: your orders in the order book set %s aside. Cancel one, add cash or buy less.", basics.FmtUSD(cost), basics.FmtUSD(max(0, free)), basics.FmtUSD(orders))
	case held > 0:
		return basics.UserErr("That costs %s and you have %s of cash free (%s is set aside for a trade that isn't finished yet).", basics.FmtUSD(cost), basics.FmtUSD(max(0, free)), basics.FmtUSD(held))
	}
	return basics.UserErr("That costs %s and you have %s in cash.", basics.FmtUSD(cost), basics.FmtUSD(x.CashOf[account]))
}

// offer is the pending state as the wallet is asked to sign it.
func (p *xEthPend) offer(vault string) talk.EthStateOffer {
	return talk.EthStateOffer{VaultID: vault, Nonce: p.st.Index, Label: p.st.Label, UserSats: p.st.UserSats, ExchSats: p.st.ExchSats, Price: 0, Ask: ""}
}

// droppedMost is how many offers a wallet can give up on in one vault output.
const droppedMost = 1000

// room: no offer is waiting on the vault. The exchange signs the user's copy
// of a state when it offers it, so there's only ever one out.
func (v *XVault) room() error {
	if v.settleOnly() {
		return basics.UserErr(putBackOnly)
	}
	if v.Pend != nil && v.Pend.Kind == "order" {
		return basics.UserErr("An earlier offer on this vault was neither finished nor dropped. Your wallet does that by itself; if this doesn't go away, update the wallet, or settle this vault and open a new one.")
	}
	if len(v.Dropped) >= droppedMost {
		return basics.UserErr("Too many offers on this vault were never finished. Settle it and open a new one.")
	}
	return nil
}

// forget drops the offer once the wallet's secret for it is here: with that its
// copy of the offered state is worthless.
func (v *XVault) forget(secret []byte) {
	if v.Pend.St.End(rules.TheUser, secret) {
		v.Dropped, v.Pend = append(v.Dropped, v.Pend.St), nil
	}
}

// watchOffers looks, during an exit, for a state the wallet published without
// ever finishing it, once a block has it (one that only waits can still be
// replaced by the state before it, which would leave the user the coins and
// the cash). The pending one then counts as if it had been finished, cash and
// all. A dropped one is an old state: the exchange has its secret, so watch
// sweeps the user's share of it.
func (x *Exchange) watchOffers(v *XVault, gen int, c *nodes.ChainConn) {
	if p := v.Pend; p != nil && p.Kind == "order" && p.St.Gen == gen && c.Confs(p.St.Utx) > 0 {
		x.moveOn(v)
	}
	for i, s := range v.Dropped {
		if s.Gen == gen && c.Confs(s.Utx) > 0 {
			v.States = append(v.States, s)
			v.Dropped = append(v.Dropped[:i:i], v.Dropped[i+1:]...)
			return
		}
	}
}

// promisedCoins are the exchange's coins in other vaults' splices offered in
// the last minute, so two wallets asking at once don't get the same ones.
func (x *Exchange) promisedCoins(but *XVault) map[wire.OutPoint]bool {
	out := map[wire.OutPoint]bool{}
	for _, v := range x.Vaults {
		if p := v.Pend; v != but && p != nil && p.Kind == "splice" && time.Since(p.at) < time.Minute {
			for _, in := range p.Splice.TxIn[1:] {
				out[in.PreviousOutPoint] = true
			}
		}
	}
	return out
}

// Pending offers in the exchange's file.
type xPendRec struct {
	Side       string
	Sats, Cost int64
	State      talk.StateRec
	Leg        int    `json:",omitempty"` // which of the coin's order book fills it's for, from 1
	After      string `json:",omitempty"`
	Fee        int64  `json:",omitempty"`
	Sale       string `json:",omitempty"`
}

type xEthPendRec struct {
	Kind, Side string
	Cost       int64
	State      *talk.EthStateRec `json:",omitempty"`
	Leg        int               `json:",omitempty"`
	After      string            `json:",omitempty"`
	Fee        int64             `json:",omitempty"`
	Sale       string            `json:",omitempty"`
}

func (x *Exchange) legNo(chain string, leg *FillLeg) int {
	if b := x.Books[chain]; b != nil && leg != nil {
		for i, l := range b.Legs {
			if l == leg {
				return i + 1
			}
		}
	}
	return 0
}

func legAt(legs []*FillLeg, n int) *FillLeg {
	if n < 1 || n > len(legs) {
		return nil
	}
	return legs[n-1]
}

func (x *Exchange) pendRecord(v *XVault) *xPendRec {
	p := v.Pend
	if p == nil || p.Kind != "order" { // a splice isn't saved: its nonces never are (rules/vault_btc_musig.go)
		return nil
	}
	return &xPendRec{p.Side, p.Sats, p.cost, rules.StateRecOf(p.St), x.legNo(v.Chain, p.leg), p.after, p.fee, p.sale}
}

func droppedRecs(ss []*rules.Pstate) (out []talk.StateRec) {
	for _, s := range ss {
		out = append(out, rules.StateRecOf(s))
	}
	return
}

func (v *XVault) loadOffers(p *xPendRec, dropped []talk.StateRec) error {
	load := func(sr talk.StateRec) (*rules.Pstate, error) {
		if sr.Gen < 0 || sr.Gen >= len(v.Gens) {
			return nil, errors.New("a saved offer points at a missing generation")
		}
		return v.Def.LoadState(v.Gens[sr.Gen], sr)
	}
	if p != nil {
		st, err := load(p.State)
		if err != nil {
			return err
		}
		v.Pend = &XPending{Deal: Deal{Kind: "order", Side: p.Side, Sats: p.Sats, cost: p.Cost, fee: p.Fee, after: p.After, sale: p.Sale}, St: st}
	}
	for _, sr := range dropped {
		st, err := load(sr)
		if err != nil {
			return err
		}
		v.Dropped = append(v.Dropped, st)
	}
	return nil
}

func (x *Exchange) ethPendRecord(v *XEthVault) *xEthPendRec {
	p := v.Pend
	if p == nil {
		return nil
	}
	r := &xEthPendRec{Kind: p.Kind, Side: p.Side, Cost: p.cost, Leg: x.legNo(v.Chain, p.leg), After: p.after, Fee: p.fee, Sale: p.sale}
	if p.st != nil {
		st := rules.EthStateRecOf(p.st)
		r.State = &st
	}
	return r
}

func (r *xEthPendRec) load() *xEthPend {
	if r == nil {
		return nil
	}
	p := &xEthPend{Deal: Deal{Kind: r.Kind, Side: r.Side, cost: r.Cost, fee: r.Fee, after: r.After, sale: r.Sale}}
	if r.State != nil {
		p.st = rules.EthStateLoad(*r.State)
	}
	return p
}
