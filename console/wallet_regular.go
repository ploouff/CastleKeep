package main

// Buying regularly (separate programs + browser wallet): so many dollars of a
// coin every day, week, two weeks or month, out of the cash on the exchange.
// When one is due, the wallet starts a one-step buy (wallet_buy.go), with the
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
	http "castlekeep-console/nethttp"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	regularMany  = 20          // in one wallet
	regularLeast = 100         // cents, for each buy
	regularTop   = 100_000_000 // $1,000,000
)

// regularRetry is the first pause when one can't be bought yet; it doubles, up
// to 16 times that.
var regularRetry = time.Minute

type wRegular struct {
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

	why   string    // what the one that's due waits for
	told  bool      // the user knows
	next  time.Time // when to try again
	fails int
}

const youPaused = "you paused it"

// regularAt is when the nth one after the first is due.
func regularAt(from int64, every string, n int) time.Time {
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

func (p *wRegular) due() time.Time { return regularAt(p.From, p.Every, p.N) }

func regularEvery(every string) string {
	return map[string]string{"day": "every day", "week": "every week", "2weeks": "every two weeks", "month": "every month"}[every]
}

// regularTick buys what's due. Like buyTick it runs without the wallet's lock.
func (w *Wallet) regularTick(now time.Time) {
	w.mu.Lock()
	list := append([]*wRegular(nil), w.regular...)
	w.mu.Unlock()
	for _, p := range list {
		w.regularBuy(p, now)
	}
}

func (w *Wallet) regularBuy(p *wRegular, now time.Time) {
	w.mu.Lock()
	if p.Off != "" || now.Before(p.due()) || now.Before(p.next) || !w.regularHas(p) || w.evm[p.Chain] == nil && w.chains[p.Chain] == nil {
		w.mu.Unlock()
		return
	}
	for !now.Before(regularAt(p.From, p.Every, p.N+1)) {
		p.N++ // several were missed: only the last one counts
		p.told, p.fails = false, 0
	}
	o := w.buyLookVault(p.Chain)
	t, busy := w.tickerOf(p.Chain), w.buys[p.Chain] != nil && w.buys[p.Chain].End == ""
	w.mu.Unlock()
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
	case !o.open && !p.New:
		w.regularOff(p, "you have no open "+t+" vault any more")
		return
	}
	var info InfoResp
	if err := w.look("/v1/info", InfoReq{p.Chain}, &info); err != nil {
		w.regularWait(p, now, err.Error(), true)
		return
	}
	rate, err := feeRateOf(info, false)
	switch {
	case err != nil:
		w.regularOff(p, "the exchange asks for a higher fee than your wallet pays")
		return
	case rate > p.Rate:
		w.regularOff(p, fmt.Sprintf("the exchange's fee is %s now, and it was %s when you agreed", fmtRate(rate), fmtRate(p.Rate)))
		return
	case info.Price <= 0:
		w.regularWait(p, now, "There's no price for this coin yet.", true)
		return
	case p.Most > 0 && info.Price > p.Most:
		w.regularWait(p, now, fmt.Sprintf("The price is %s, above your limit of %s.", fmtPrice(info.Price), fmtPrice(p.Most)), true)
		return
	}
	most := roundPrice(info.Price + info.Price/100)
	if p.Most > 0 {
		most = min(most, p.Most)
	}
	sats := coinsFor(beforeFee(p.Cents, rate), info.Price)
	w.mu.Lock()
	if p.Off != "" || !w.regularHas(p) { // (the user, just now)
		w.mu.Unlock()
		return
	}
	n, was := p.N, p.New
	p.N, p.New, p.why = n+1, false, ""
	err = w.saveNow()
	w.mu.Unlock()
	said := ""
	if err == nil {
		said, err = w.BuyWith(BuyReq{Chain: p.Chain, Sats: sats, Most: most, regular: p.ID, agreed: p.Rate})
	}
	w.mu.Lock()
	if err != nil && !isUnfinished(err) {
		p.N, p.New = n, was // nothing happened
		w.mu.Unlock()
		w.regularWait(p, now, err.Error(), true)
		return
	}
	defer w.mu.Unlock()
	p.told, p.fails, p.next = false, 0, time.Time{}
	if b := w.buys[p.Chain]; err == nil && b == nil {
		w.notify(p.Chain, "Regular buy: "+said+".") // (all in one step; else buyEnd says so)
	}
	w.save()
}

// regularHas: it's still on the list (w.mu held).
func (w *Wallet) regularHas(p *wRegular) bool {
	for _, q := range w.regular {
		if q == p {
			return true
		}
	}
	return false
}

func (w *Wallet) regularWait(p *wRegular, now time.Time, why string, tell bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p.why = dot(strings.TrimPrefix(why, "The exchange said: "))
	p.next = now.Add(regularRetry << min(p.fails, 4))
	p.fails++
	if tell && !p.told {
		p.told = true
		w.notify(p.Chain, fmt.Sprintf("Your regular buy of %s (%s) waits. %s", w.tickerOf(p.Chain), fmtCash(p.Cents), p.why))
	}
}

func (w *Wallet) regularOff(p *wRegular, why string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p.Off, p.why = why, ""
	w.notify(p.Chain, fmt.Sprintf("Your regular buy of %s is paused: %s.", w.tickerOf(p.Chain), why))
	w.save()
}

// regularEnded writes down how a buy ended (from buyEnd and buyDone; w.mu held).
func (w *Wallet) regularEnded(b *wBuy, how string, sats, cents int64) {
	for _, p := range w.regular {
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
	w.mu.Lock()
	defer w.mu.Unlock()
	next := int64(0)
	for _, e := range w.allHeld() {
		for _, p := range e.regular {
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
	for _, p := range w.regular {
		if p.Off == "" && p.why == "" && !time.Now().Before(p.due()) {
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

type regularReq struct {
	Op    string // add, pause, resume, remove
	ID    int
	Chain string
	Cents int64
	Every string
	Most  int64
	Fee   *int64 // the exchange's fee that the page showed
}

func (r regularReq) shown() int64 {
	if r.Fee == nil {
		return 0
	}
	return max(0, *r.Fee)
}

func (w *Wallet) Regulars() RegularsView {
	out := RegularsView{List: []RegularView{}, Next: w.NextRegular()}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, p := range w.regular {
		out.List = append(out.List, RegularView{p.ID, p.Chain, w.tickerOf(p.Chain), p.Cents, p.Every, p.Most, p.due().Unix(), p.Off, p.why,
			p.Buys, p.Spent, p.Got, p.Last, p.LastAt, p.LastOK})
	}
	return out
}

// AddRegular starts a new one: the first buy is due at once.
func (w *Wallet) AddRegular(r regularReq) error {
	switch {
	case isUSD(r.Chain):
		return userErr("Pick a coin to buy.")
	case regularEvery(r.Every) == "":
		return userErr("Pick how often to buy.")
	case r.Cents < regularLeast || r.Cents > regularTop:
		return userErr("Type how many dollars to buy for each time: %s to %s.", fmtCash(regularLeast), fmtCash(regularTop))
	case r.Most != 0 && priceOK(r.Most) != nil:
		return userErr("That isn't a price. Leave the limit empty to buy at any price.")
	}
	rate, err := w.feeNow(r.Chain, false, r.shown())
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.evm[r.Chain] == nil && w.chains[r.Chain] == nil {
		return userErr("This wallet has no %s.", chainName(r.Chain))
	}
	if len(w.regular) >= regularMany {
		return userErr("That's %d regular buys already: remove one first.", regularMany)
	}
	id := 1
	for _, p := range w.regular {
		id = max(id, p.ID+1)
	}
	w.regular = append(w.regular, &wRegular{ID: id, Chain: r.Chain, Cents: r.Cents, Every: r.Every, Most: r.Most, Rate: rate, From: time.Now().Unix(), New: true})
	return w.saveNow()
}

func (w *Wallet) regularDo(r regularReq) error {
	if r.Op == "add" {
		return w.AddRegular(r)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, p := range w.regular {
		if p.ID != r.ID {
			continue
		}
		switch r.Op {
		case "remove":
			w.regular = append(append([]*wRegular(nil), w.regular[:i]...), w.regular[i+1:]...)
		case "pause":
			p.Off, p.why = youPaused, ""
		case "resume": // from the next one on
			if p.Off == "" {
				return nil
			}
			w.mu.Unlock()
			rate, err := w.feeNow(p.Chain, false, r.shown())
			w.mu.Lock()
			if err != nil {
				return err
			}
			for p.due().Before(time.Now()) {
				p.N++
			}
			p.Off, p.Rate, p.New, p.told, p.fails, p.next = "", rate, true, false, 0, time.Time{}
		default:
			return userErr("Unknown action.")
		}
		return w.saveNow()
	}
	return userErr("That regular buy isn't there any more.")
}

// regularAPI is the page's /api/regular: GET lists them, POST changes them.
func regularAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		said := ""
		if r.Method == http.MethodPost {
			var req regularReq
			if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10)).Decode(&req); err != nil {
				said = "Bad request."
			} else if err := w.regularDo(req); err != nil {
				if said = err.Error(); !errors.Is(err, errUser) {
					said = "Something went wrong: " + said
				}
			}
		}
		out := w.Regulars()
		out.Error = said
		writeJSON(rw, out)
	}
}
