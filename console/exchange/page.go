package exchange

// A page's reads in one request.
//
// An open page shows every coin's price, the cash, the order book of the coin
// in front and so on, and asks for them afresh every couple of seconds. Asked
// one by one that was about ten signed requests a second for every page that's
// open, which a small server can do for a hundred people, not for a thousand.
// So a wallet that needs one of them again asks for everything its page has
// used lately at once (/v1/page): one request, one signature to check. The
// answers are the same as those of each read's own address, which older
// wallets still use.
//
// The answer also says how long it may be shown (Again). With many wallets
// open the exchange says longer, so that it never gets more than about
// PagesMost of these requests a second: a crowd sees prices that are some
// seconds older, instead of nothing at all. A wallet's own trade always shows
// at once: it forgets every answer then.
//
// Test networks only. Not audited.

import (
	"encoding/json"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/talk"
)

// pageKind is one read that can come in such a request.
type pageKind struct {
	may  func(x *Exchange, acct string, body []byte) error // whether this account may ask that
	read func(x *Exchange, body []byte) (any, error)
}

func pageRead[Req, Resp any](fn func(x *Exchange, r Req) (Resp, error)) pageKind {
	return pageKind{
		may: func(x *Exchange, acct string, body []byte) error {
			var r Req
			if err := json.Unmarshal(body, &r); err != nil {
				return basics.UserErr("Bad request: %v", err)
			}
			return x.Authorize(acct, r)
		},
		read: func(x *Exchange, body []byte) (any, error) {
			var r Req
			if err := json.Unmarshal(body, &r); err != nil {
				return nil, err
			}
			return fn(x, r)
		},
	}
}

// anyoneReads is pageRead for what's the same for everyone.
func anyoneReads[Req, Resp any](fn func(x *Exchange, r Req) (Resp, error)) pageKind {
	k := pageRead(fn)
	k.may = func(*Exchange, string, []byte) error { return nil }
	return k
}

// pageKinds are the reads it takes. They change nothing that has to be saved
// before the answer goes out.
var pageKinds map[string]pageKind

func init() { // (authorize looks at them too)
	pageKinds = map[string]pageKind{
		"/v1/info":         pageRead((*Exchange).Info),
		"/v1/cashbalance":  pageRead((*Exchange).cashBalance),
		"/v1/book":         pageRead((*Exchange).BookView),
		"/v1/eth/info":     pageRead((*Exchange).EthInfo),
		"/v1/starter/info": pageRead((*Exchange).StarterInfo),
		"/v1/first/info":   pageRead((*Exchange).FirstInfo),
		talk.CandlesPath:   anyoneReads((*Exchange).CandlesView),
		talk.MarketsPath:   anyoneReads((*Exchange).markets),
		talk.AnnouncePath:  anyoneReads((*Exchange).announced),
	}
}

// mayRead checks every read of a request the way its own address would
// (authorize; no lock held).
func (x *Exchange) mayRead(acct string, r talk.PageReq) error {
	if len(r.Reads) > talk.PageReadsN {
		return basics.UserErr("That's too much at once.")
	}
	x.Mu.Lock()
	g := x.guard
	x.Mu.Unlock()
	if g != nil && !g.Acct.AllowN(acct, float64(len(r.Reads))/talk.PageReadsPer) {
		return door.Odd(door.OddMany, acct, basics.LimitErr(basics.TooManyWallet))
	}
	for _, a := range r.Reads {
		k, ok := pageKinds[a.Path]
		if !ok {
			return basics.UserErr("That isn't something a page reads.")
		}
		if err := k.may(x, acct, a.Body); err != nil {
			return err
		}
	}
	return nil
}

func (x *Exchange) page(r talk.PageReq) (talk.PageResp, error) {
	if len(r.Reads) > talk.PageReadsN {
		return talk.PageResp{}, basics.UserErr("That's too much at once.")
	}
	out := talk.PageResp{Answers: make([]talk.PageAnswer, len(r.Reads)), Again: x.pace.again(r.Account, time.Now()).Milliseconds()}
	for i, a := range r.Reads {
		k, ok := pageKinds[a.Path]
		if !ok {
			out.Answers[i].No = true
			continue
		}
		v, err := k.read(x, a.Body)
		if err == nil {
			out.Answers[i].Body, err = json.Marshal(v)
		}
		out.Answers[i].No = err != nil
	}
	return out, nil
}

// pace counts the wallets whose page is open.
type pace struct {
	mu   sync.Mutex
	open map[string]time.Time // account -> when it last asked
	next time.Time            // when the ones that are gone are dropped
}

// again is how long an answer given now may be shown.
func (p *pace) again(acct string, now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open == nil {
		p.open = map[string]time.Time{}
	}
	p.open[acct] = now
	if now.After(p.next) {
		p.next = now.Add(5 * time.Second)
		for a, t := range p.open {
			if now.Sub(t) > 2*talk.PageSlow {
				delete(p.open, a)
			}
		}
	}
	return min(talk.PageSlow, max(talk.ReadCacheFor, time.Duration(len(p.open))*time.Second/talk.PagesMost))
}

// noSave are the addresses that change nothing that has to be in the file
// before the answer goes out. (The next round saves what little a read
// notices: an order that expired, say.)
func noSave(path string) bool {
	return talk.PageReads[path] || path == talk.PagePath || path == talk.FillsPath || path == talk.ReservesPath || path == talk.ReservesProof || path == talk.AboutPath
}
