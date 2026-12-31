package wallet

// Buying regularly (separate programs + browser wallet): so many dollars of a
// coin every day, week, two weeks or month, out of the cash on the exchange.
// When one is due, the wallet starts a one-step buy (wallet/buy.go), with the
// same checks as if somebody had pressed the button.
//
//   - It's the wallet that does it, so the wallet has to be running. One that's
//     due while it's closed is bought once it's opened; if several were, only
//     the last of them.
//   - Which one is next is written down before anything is asked for, so a
//     program that stops half way buys one less, never one twice.
//   - What can pass makes it wait until the next one is due: too little cash,
//     the exchange is away, the price is above the user's limit.
//   - What the user didn't agree to stops it until they say so: a higher fee, a
//     problem with the vault, or no vault any more. (Somebody who left a vault
//     doesn't want their wallet to open a new one at the same exchange.)
//
// Test networks only. Not audited.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

const (
	regularMany  = 20          // in one wallet
	regularLeast = 100         // cents, for each buy
	regularTop   = 100_000_000 // $1,000,000
)

// RegularRetry is the first pause when one can't be bought yet; it doubles, up
// to 16 times that.
var RegularRetry = time.Minute

type WRegular struct {
	ID    int
	Chain string
	Cents int64  // for each buy, with the exchange's fee
	Every string // "day", "week", "2weeks", "month"
	Most  int64  `json:",omitempty"` // only while the price is at most this
	Rate  int64  `json:",omitempty"` // the exchange's fee the user agreed to
	From  int64  // Unix seconds: when the first one was due
	N     int    // how many were due before the next one
	New   bool   `json:",omitempty"` // it may open a vault
	Off   string `json:",omitempty"` // it's paused, and why
	// What came of it.
	Buys   int    `json:",omitempty"`
	Spent  int64  `json:",omitempty"` // cents, with the fees on the trades
	Got    int64  `json:",omitempty"`
	Last   string `json:",omitempty"` // how the last one ended
	LastAt int64  `json:",omitempty"`
	LastOK bool   `json:",omitempty"`

	Why   string    `json:"-"` // what the one that's due waits for
	told  bool      // the user knows
	next  time.Time // when to try again
	fails int
}

const YouPaused = "you paused it"

// RegularAt is when the nth one after the first is due.
func RegularAt(from int64, every string, n int) time.Time {
	t := time.Unix(from, 0).UTC()
	switch every {
	case "day":
		return t.AddDate(0, 0, n)
	case "week":
		return t.AddDate(0, 0, 7*n)
	case "2weeks":
		return t.AddDate(0, 0, 14*n)
	}
	// The same day of the month, or its last.
	m := time.Date(t.Year(), t.Month()+time.Month(n), 1, t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	return m.AddDate(0, 0, min(t.Day(), m.AddDate(0, 1, -1).Day())-1)
}

func (p *WRegular) due() time.Time { return RegularAt(p.From, p.Every, p.N) }

func regularEvery(every string) string {
	return map[string]string{"day": "every day", "week": "every week", "2weeks": "every two weeks", "month": "every month"}[every]
}

// RegularTick buys what's due. Like buyTick it runs without the wallet's lock.
func (w *Wallet) RegularTick(now time.Time) {
	w.Mu.Lock()
	list := append([]*WRegular(nil), w.Regular...)
	w.Mu.Unlock()
	for _, p := range list {
		w.regularBuy(p, now)
	}
}

func (w *Wallet) regularBuy(p *WRegular, now time.Time) {
	w.Mu.Lock()
	if p.Off != "" || now.Before(p.due()) || now.Before(p.next) || !w.regularHas(p) || w.EVM[p.Chain] == nil && w.Chains[p.Chain] == nil {
		w.Mu.Unlock()
		return
	}
	for !now.Before(RegularAt(p.From, p.Every, p.N+1)) {
		p.N++ // several were missed: only the last one counts
		p.told, p.fails = false, 0
	}
	o := w.BuyLookVault(p.Chain)
	t, busy := w.tickerOf(p.Chain), w.Buys[p.Chain] != nil && w.Buys[p.Chain].End == ""
	w.Mu.Unlock()
	switch {
	case busy:
		w.regularWait(p, now, "Another buy of "+t+" is still going.", false)
		return
	case o.fault != "":
		w.regularOff(p, "there's a problem with your "+t+" vault")
		return
	case o.leaving != "":
		w.regularOff(p, "your "+t+" vault is being closed")
		return
	case !o.Open && !p.New:
		w.regularOff(p, "you have no open "+t+" vault any more")
		return
	}
	var info talk.InfoResp
	if err := w.Look("/v1/info", talk.InfoReq{Chain: p.Chain}, &info); err != nil {
		w.regularWait(p, now, err.Error(), true)
		return
	}
	rate, err := feeRateOf(info, false)
	switch {
	case err != nil:
		w.regularOff(p, "the exchange asks for a higher fee than your wallet pays")
		return
	case rate > p.Rate:
		w.regularOff(p, fmt.Sprintf("the exchange's fee is %s now, and it was %s when you agreed", basics.FmtRate(rate), basics.FmtRate(p.Rate)))
		return
	case info.Price <= 0:
		w.regularWait(p, now, "There's no price for this coin yet.", true)
		return
	case p.Most > 0 && info.Price > p.Most:
		w.regularWait(p, now, fmt.Sprintf("The price is %s, above your limit of %s.", basics.FmtPrice(info.Price), basics.FmtPrice(p.Most)), true)
		return
	}
	most := basics.RoundPrice(info.Price + info.Price/100)
	if p.Most > 0 {
		most = min(most, p.Most)
	}
	sats := basics.CoinsFor(rules.BeforeFee(p.Cents, rate), info.Price)
	w.Mu.Lock()
	if p.Off != "" || !w.regularHas(p) { // (the user, just now)
		w.Mu.Unlock()
		return
	}
	n, was := p.N, p.New
	p.N, p.New, p.Why = n+1, false, ""
	err = w.SaveNow()
	w.Mu.Unlock()
	said := ""
	if err == nil {
		said, err = w.BuyWith(BuyReq{Chain: p.Chain, Sats: sats, Most: most, regular: p.ID, agreed: p.Rate})
	}
	w.Mu.Lock()
	if err != nil && !IsUnfinished(err) {
		p.N, p.New = n, was // nothing happened
		w.Mu.Unlock()
		w.regularWait(p, now, err.Error(), true)
		return
	}
	defer w.Mu.Unlock()
	p.told, p.fails, p.next = false, 0, time.Time{}
	if b := w.Buys[p.Chain]; err == nil && b == nil {
		w.notify(p.Chain, "Regular buy: "+said+".") // (all in one step; else buyEnd says so)
	}
	w.Keep()
}

// regularHas: it's still on the list (w.mu held).
func (w *Wallet) regularHas(p *WRegular) bool {
	for _, q := range w.Regular {
		if q == p {
			return true
		}
	}
	return false
}

func (w *Wallet) regularWait(p *WRegular, now time.Time, why string, tell bool) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	p.Why = basics.Dot(strings.TrimPrefix(why, "The exchange said: "))
	p.next = now.Add(RegularRetry << min(p.fails, 4))
	p.fails++
	if tell && !p.told {
		p.told = true
		w.notify(p.Chain, fmt.Sprintf("Your regular buy of %s (%s) waits. %s", w.tickerOf(p.Chain), basics.FmtCash(p.Cents), p.Why))
	}
}

func (w *Wallet) regularOff(p *WRegular, why string) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	p.Off, p.Why = why, ""
	w.notify(p.Chain, fmt.Sprintf("Your regular buy of %s is paused: %s.", w.tickerOf(p.Chain), why))
	w.Keep()
}

// regularEnded writes down how a buy ended (from buyEnd and buyDone; w.mu held).
func (w *Wallet) regularEnded(b *WBuy, how string, sats, cents int64) {
	for _, p := range w.Regular {
		if b == nil || b.Regular == 0 || p.ID != b.Regular {
			continue
		}
		if sats > 0 {
			p.Buys, p.Got, p.Spent = p.Buys+1, p.Got+sats, p.Spent+cents
		}
		p.Last, p.LastAt, p.LastOK = how, time.Now().Unix(), sats > 0
	}
}

// NextRegular is when the wallet has to be running for a regular buy (Unix
// seconds; 0: there are none). The browser extension starts it then.
func (w *Wallet) NextRegular() int64 {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	next := int64(0)
	for _, e := range w.allHeld() {
		for _, p := range e.Regular {
			if p.Off != "" {
				continue
			}
			at := p.due().Unix()
			if !p.next.IsZero() {
				at = max(at, p.next.Unix())
			}
			if next == 0 || at < next {
				next = at
			}
		}
	}
	return next
}

// regularNow: one is due, and nothing is known to be in its way (w.mu held).
func (w *Wallet) regularNow() bool {
	for _, p := range w.Regular {
		if p.Off == "" && p.Why == "" && !time.Now().Before(p.due()) {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------ the page

type RegularView struct {
	ID            int
	Chain, Ticker string
	Cents         int64
	Every         string
	Most          int64
	Next          int64 // Unix seconds
	Off, Why      string
	Buys          int
	Spent, Got    int64
	Last          string
	LastAt        int64
	LastOK        bool
}

type RegularsView struct {
	List  []RegularView
	Next  int64  // NextRegular, at every exchange
	Error string `json:",omitempty"`
}

type RegularReq struct {
	Op    string // add, pause, resume, remove
	ID    int
	Chain string
	Cents int64
	Every string
	Most  int64
	Fee   *int64 // the exchange's fee that the page showed
}

func (r RegularReq) shown() int64 {
	if r.Fee == nil {
		return 0
	}
	return max(0, *r.Fee)
}

func (w *Wallet) Regulars() RegularsView {
	out := RegularsView{List: []RegularView{}, Next: w.NextRegular()}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for _, p := range w.Regular {
		out.List = append(out.List, RegularView{p.ID, p.Chain, w.tickerOf(p.Chain), p.Cents, p.Every, p.Most, p.due().Unix(), p.Off, p.Why,
			p.Buys, p.Spent, p.Got, p.Last, p.LastAt, p.LastOK})
	}
	return out
}

// AddRegular starts a new one: the first buy is due at once.
func (w *Wallet) AddRegular(r RegularReq) error {
	switch {
	case basics.IsUSD(r.Chain):
		return basics.UserErr("Pick a coin to buy.")
	case regularEvery(r.Every) == "":
		return basics.UserErr("Pick how often to buy.")
	case r.Cents < regularLeast || r.Cents > regularTop:
		return basics.UserErr("Type how many dollars to buy for each time: %s to %s.", basics.FmtCash(regularLeast), basics.FmtCash(regularTop))
	case r.Most != 0 && basics.PriceOK(r.Most) != nil:
		return basics.UserErr("That isn't a price. Leave the limit empty to buy at any price.")
	}
	rate, err := w.feeNow(r.Chain, false, r.shown())
	if err != nil {
		return err
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if w.EVM[r.Chain] == nil && w.Chains[r.Chain] == nil {
		return basics.UserErr("This wallet has no %s.", nodes.ChainName(r.Chain))
	}
	if len(w.Regular) >= regularMany {
		return basics.UserErr("That's %d regular buys already: remove one first.", regularMany)
	}
	id := 1
	for _, p := range w.Regular {
		id = max(id, p.ID+1)
	}
	w.Regular = append(w.Regular, &WRegular{ID: id, Chain: r.Chain, Cents: r.Cents, Every: r.Every, Most: r.Most, Rate: rate, From: time.Now().Unix(), New: true})
	return w.SaveNow()
}

func (w *Wallet) RegularDo(r RegularReq) error {
	if r.Op == "add" {
		return w.AddRegular(r)
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for i, p := range w.Regular {
		if p.ID != r.ID {
			continue
		}
		switch r.Op {
		case "remove":
			w.Regular = append(append([]*WRegular(nil), w.Regular[:i]...), w.Regular[i+1:]...)
		case "pause":
			p.Off, p.Why = YouPaused, ""
		case "resume": // from the next one on
			if p.Off == "" {
				return nil
			}
			w.Mu.Unlock()
			rate, err := w.feeNow(p.Chain, false, r.shown())
			w.Mu.Lock()
			if err != nil {
				return err
			}
			for p.due().Before(time.Now()) {
				p.N++
			}
			p.Off, p.Rate, p.New, p.told, p.fails, p.next = "", rate, true, false, 0, time.Time{}
		default:
			return basics.UserErr("Unknown action.")
		}
		return w.SaveNow()
	}
	return basics.UserErr("That regular buy isn't there any more.")
}

// RegularAPI is the page's /api/regular: GET lists them, POST changes them.
func RegularAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		said := ""
		if r.Method == http.MethodPost {
			var req RegularReq
			if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10)).Decode(&req); err != nil {
				said = "Bad request."
			} else if err := w.RegularDo(req); err != nil {
				if said = err.Error(); !errors.Is(err, basics.ErrUser) {
					said = "Something went wrong: " + said
				}
			}
		}
		out := w.Regulars()
		out.Error = said
		door.WriteJSON(rw, out)
	}
}
