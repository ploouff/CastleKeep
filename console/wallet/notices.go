package wallet

// Messages for the page about things that happen while you aren't looking
// (separate programs + browser wallet): an order of yours filled (in part or
// in full), a stop order started, or the exchange cancelled an order. The
// page shows each one once, as a message and, if the browser allows it, a
// system notification. Kept in memory only, the last noticesKeep.
//
// Fills the wallet signs while placing an order aren't repeated here: the
// page already says what matched.
//
// Test networks only. Not audited.

import (
	"fmt"
	"strconv"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
)

const noticesKeep = 50

type wNotice struct {
	ID    int
	T     int64 // Unix seconds
	Chain string
	Text  string
}

// NoticesView is the page's /api/notices: Run changes each time the wallet
// starts, so the page knows the numbers start again.
type NoticesView struct {
	Run     string
	Notices []wNotice
}

// notify adds a message for the page (w.mu held).
func (w *Wallet) notify(chain, text string) {
	if w.many.Load() {
		text = w.About().Name + ": " + text
		w = w.First()
	}
	if w.noticeRun == "" {
		w.noticeRun = basics.NewToken()[:12]
	}
	w.noticeSeq++
	w.NoticeList = append(w.NoticeList, wNotice{w.noticeSeq, time.Now().Unix(), chain, text})
	if n := len(w.NoticeList) - noticesKeep; n > 0 {
		w.NoticeList = append([]wNotice(nil), w.NoticeList[n:]...)
	}
}

// Notices are the messages after since.
func (w *Wallet) Notices(since int) NoticesView {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if w.noticeRun == "" {
		w.noticeRun = basics.NewToken()[:12]
	}
	out := NoticesView{Run: w.noticeRun, Notices: []wNotice{}}
	for _, n := range w.NoticeList {
		if n.ID > since {
			out.Notices = append(out.Notices, n)
		}
	}
	return out
}

// NewestNotice is the newest message's number, without what it says: a wallet
// locked with its PIN still tells the extension that there is one.
func (w *Wallet) NewestNotice() (run string, id int) {
	v := w.Notices(0)
	if n := len(v.Notices); n > 0 {
		id = v.Notices[n-1].ID
	}
	return v.Run, id
}

func NoticesAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		since, _ := strconv.Atoi(r.URL.Query().Get("since"))
		door.WriteJSON(rw, w.Notices(since))
	}
}

// tickerOf is a coin's ticker in this wallet (w.mu held).
func (w *Wallet) tickerOf(chain string) string {
	if wc := w.Chains[chain]; wc != nil {
		return wc.Cfg.Info.Ticker
	}
	if we := w.EVM[chain]; we != nil {
		return we.ticker
	}
	return ""
}

// orderName is how a message names an order: "Order #3", "Stop-loss #4".
func orderName(o *wOrder) string {
	name := "Order"
	switch {
	case o.Trail > 0:
		name = "Trailing stop"
	case o.Trigger != 0:
		name = map[string]string{"sellfalse": "Stop-loss", "selltrue": "Take-profit", "buyfalse": "Buy-the-dip order", "buytrue": "Buy stop"}[o.Side+strconv.FormatBool(o.Above)]
	}
	return fmt.Sprintf("%s #%d", name, o.ID)
}

// noteFill tells the page about a fill the wallet just signed (w.mu held).
func (w *Wallet) noteFill(o *wOrder, f talk.FillOffer) {
	if w.placing {
		return
	}
	t := w.tickerOf(o.Chain)
	verb := map[string]string{"buy": "bought", "sell": "sold"}[o.Side]
	if o.Rest > 0 { // the rest was cancelled
		w.notify(o.Chain, fmt.Sprintf("%s: %s %s at %s before it was cancelled.", orderName(o), verb, basics.FmtCoin(f.Sats, t), basics.FmtPrice(f.Price)))
		return
	}
	if o.Left <= 0 {
		w.notify(o.Chain, fmt.Sprintf("%s filled: %s %s at %s.", orderName(o), verb, basics.FmtCoin(f.Sats, t), basics.FmtPrice(f.Price)))
		return
	}
	w.notify(o.Chain, fmt.Sprintf("%s: %s %s at %s; %s still to go.", orderName(o), verb, basics.FmtCoin(f.Sats, t), basics.FmtPrice(f.Price), basics.FmtCoin(o.Left, t)))
}

// unlisted are the wallet's orders on a coin that should still be in the
// exchange's answer b, and aren't.
func (w *Wallet) unlisted(chain string, b talk.BookResp) (out []*wOrder) {
	listed := map[int]bool{}
	for _, m := range b.Mine {
		listed[m.ID] = true
	}
	for _, o := range w.Placed {
		if o.Chain == chain && o.Left > 0 && o.Seen != "cancelled" && !listed[o.ID] {
			out = append(out, o)
		}
	}
	return
}

// orderNews reads the exchange's view of this wallet's orders that are still
// open or waiting, and tells the page when a stop order started or the
// exchange cancelled one (after a linked order filled, say). (w.mu held.)
func (w *Wallet) orderNews() {
	chains := map[string]bool{}
	for _, o := range w.Placed {
		if o.Until != 0 && o.Until < time.Now().Unix() {
			o.over(0, time.Now()) // (whatever the exchange says)
		}
		if o.Left > 0 && o.Seen != "cancelled" { // (filled: matched, but not signed yet)
			chains[o.Chain] = true
		}
	}
	for chain := range chains {
		var b talk.BookResp
		if err := w.Look("/v1/book", talk.BookReq{Chain: chain, Account: w.Account}, &b); err != nil {
			continue
		}
		if len(w.unlisted(chain, b)) > 0 { // (that answer can be a little old)
			b = talk.BookResp{}
			if err := w.Call("/v1/book", talk.BookReq{Chain: chain, Account: w.Account}, &b); err != nil {
				continue
			}
		}
		for _, o := range w.unlisted(chain, b) {
			o.Seen = "cancelled" // it ended long ago (tidyBooks), or the exchange lost it
			o.over(o.Left, time.Now())
			w.notify(chain, fmt.Sprintf("%s isn't at the exchange any more.", orderName(o)))
		}
		for _, m := range b.Mine {
			o := w.Placed[m.ID]
			if o == nil || o.Seen == m.Status {
				continue
			}
			was := o.Seen
			if o.Seen = m.Status; m.Status == "cancelled" {
				o.over(m.Left, time.Now())
			}
			switch {
			case was == "waiting" && (m.Status == "open" || m.Status == "filled"):
				w.notify(chain, fmt.Sprintf("%s: %s", orderName(o), m.Note))
			case was == "filled" && m.Status == "open": // the other side didn't sign (exchange/book_pairs.go)
				w.notify(chain, fmt.Sprintf("%s: %s", orderName(o), m.Note))
			case m.Status == "cancelled" && was != "":
				text := fmt.Sprintf("%s was cancelled by the exchange.", orderName(o))
				if m.Note != "" {
					text = fmt.Sprintf("%s: %s", orderName(o), m.Note)
				}
				w.notify(chain, text)
			}
		}
	}
}
