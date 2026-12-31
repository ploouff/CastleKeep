package main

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
// pagesMost of these requests a second: a crowd sees prices that are some
// seconds older, instead of nothing at all. A wallet's own trade always shows
// at once: it forgets every answer then.
//
// Test networks only. Not audited.

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	http "castlekeep-console/nethttp"
)

const (
	pagePath     = "/v1/page"
	pageReadsN   = 40               // reads in one request, at most
	pageReadsPer = 4                // this many count as one more request (app_limits.go)
	pagesMost    = 100              // of these requests a second, for the whole exchange
	pageBig      = 16 << 10         // a bigger answer (a whole chart) isn't asked for again until the page wants it
	pageSlow     = 15 * time.Second // the longest an answer may be shown
	pageWanted   = 10 * time.Second // what a page hasn't used for this long isn't asked for
	pageAlone    = 10 * time.Minute // an older exchange isn't tried again before this
)

type PageReq struct {
	Account string
	Reads   []PageRead
}
type PageRead struct {
	Path string
	Body json.RawMessage
}
type PageResp struct {
	Answers []PageAnswer // in the order they were asked
	Again   int64        `json:",omitempty"` // milliseconds until it's worth asking again
}
type PageAnswer struct {
	Body json.RawMessage `json:",omitempty"`
	No   bool            `json:",omitempty"` // refused: its own address says why
}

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
				return userErr("Bad request: %v", err)
			}
			return x.authorize(acct, r)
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
		"/v1/info":         pageRead((*Exchange).info),
		"/v1/cashbalance":  pageRead((*Exchange).cashBalance),
		"/v1/book":         pageRead((*Exchange).bookView),
		"/v1/eth/info":     pageRead((*Exchange).ethInfo),
		"/v1/starter/info": pageRead((*Exchange).starterInfo),
		"/v1/first/info":   pageRead((*Exchange).firstInfo),
		candlesPath:        anyoneReads((*Exchange).candlesView),
		marketsPath:        anyoneReads((*Exchange).markets),
		announcePath:       anyoneReads((*Exchange).announced),
	}
}

// mayRead checks every read of a request the way its own address would
// (authorize; no lock held).
func (x *Exchange) mayRead(acct string, r PageReq) error {
	if len(r.Reads) > pageReadsN {
		return userErr("That's too much at once.")
	}
	x.mu.Lock()
	g := x.guard
	x.mu.Unlock()
	if g != nil && !g.acct.allowN(acct, float64(len(r.Reads))/pageReadsPer) {
		return odd(oddMany, acct, limitErr(tooManyWallet))
	}
	for _, a := range r.Reads {
		k, ok := pageKinds[a.Path]
		if !ok {
			return userErr("That isn't something a page reads.")
		}
		if err := k.may(x, acct, a.Body); err != nil {
			return err
		}
	}
	return nil
}

func (x *Exchange) page(r PageReq) (PageResp, error) {
	if len(r.Reads) > pageReadsN {
		return PageResp{}, userErr("That's too much at once.")
	}
	out := PageResp{Answers: make([]PageAnswer, len(r.Reads)), Again: x.pace.again(r.Account, time.Now()).Milliseconds()}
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
			if now.Sub(t) > 2*pageSlow {
				delete(p.open, a)
			}
		}
	}
	return min(pageSlow, max(readCacheFor, time.Duration(len(p.open))*time.Second/pagesMost))
}

// noSave are the addresses that change nothing that has to be in the file
// before the answer goes out. (The next round saves what little a read
// notices: an order that expired, say.)
func noSave(path string) bool {
	return pageReads[path] || path == pagePath || path == fillsPath || path == reservesPath || path == reservesProof || path == aboutPath
}

// ------------------------------------------------------------------ the wallet

// askPage asks the exchange for several reads at once.
func (w *Wallet) askPage(reads []PageRead) (r PageResp, err error) {
	return r, w.call(pagePath, PageReq{w.Account, reads}, &r)
}

// wanted is a read the page has used lately.
type wanted struct {
	PageRead
	used time.Time
}

// all answers a read together with everything else the page has used lately
// and that's getting old. ok is false if it has to be asked on its own.
func (c *readCache) all(key, path string, body []byte, resp any, ask func([]PageRead) (PageResp, error)) (ok bool, err error) {
	c.turn.Lock() // one at a time: the others want what this one brings
	defer c.turn.Unlock()
	if a, fresh := c.recent(key); fresh {
		return a.err == nil && json.Unmarshal(a.body, resp) == nil || a.err != nil, a.err
	}
	c.mu.Lock()
	if time.Now().Before(c.alone) {
		c.mu.Unlock()
		return false, nil
	}
	gen, now := c.gen, time.Now()
	keys, reads := []string{key}, []PageRead{{path, body}}
	for k, q := range c.want {
		a, have := c.answers[k]
		if now.Sub(q.used) > pageWanted+c.lasts() {
			delete(c.want, k)
		} else if k != key && len(reads) < pageReadsN && (!have || now.Sub(a.at) >= c.lasts()/2 && len(a.body) <= pageBig) {
			keys, reads = append(keys, k), append(reads, q.PageRead)
		}
	}
	c.mu.Unlock()
	r, err := ask(reads)
	if err != nil && !unreachable(err) || err == nil && len(r.Answers) != len(reads) {
		// An older exchange, or one that takes offence at one of them.
		c.mu.Lock()
		defer c.mu.Unlock()
		var limit saidErr
		if errors.As(err, &limit) && limit.code == http.StatusTooManyRequests {
			return true, err
		}
		if c.alone = now.Add(pageWanted); err == nil || notThere(err) {
			c.alone = now.Add(pageAlone)
		}
		return false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stay = time.Duration(min(max(r.Again, 0), pageSlow.Milliseconds())) * time.Millisecond
	if c.answers == nil || len(c.answers) > 1000 {
		c.answers = map[string]readAnswer{}
	}
	for i, k := range keys {
		if c.gen == gen && (err != nil || !r.Answers[i].No) { // nothing was changed while it was asked
			a := readAnswer{err: err, at: time.Now()}
			if err == nil {
				a.body = r.Answers[i].Body
			}
			c.answers[k] = a
		}
	}
	if err != nil {
		return true, err
	}
	return !r.Answers[0].No && json.Unmarshal(r.Answers[0].Body, resp) == nil, nil
}

// recent is an answer that can still be shown.
func (c *readCache) recent(key string) (readAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.answers[key]
	return a, ok && time.Since(a.at) < c.lasts()
}

// lasts is how long an answer is shown (c.mu held).
func (c *readCache) lasts() time.Duration { return max(readCacheFor, c.stay) }

// firstReads are what every page asks for when it opens, so that they come
// along with the first one that's asked.
func (w *Wallet) firstReads() {
	w.reads.mu.Lock()
	open := w.reads.want != nil
	w.reads.mu.Unlock()
	if open {
		return
	}
	add := func(path string, req any) {
		if b, err := json.Marshal(req); err == nil {
			w.reads.wants(path+" "+string(b), path, b)
		}
	}
	add("/v1/cashbalance", CashReq{w.Account})
	for id := range w.chains {
		add("/v1/info", InfoReq{id})
	}
	for id := range w.evm {
		add("/v1/info", InfoReq{id})
		add("/v1/eth/info", EthChainReq{id})
	}
}

// slow is how long to leave between other questions that can wait, while many
// wallets are open: 0 when there's no need to.
func (c *readCache) slow() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stay <= readCacheFor {
		return 0
	}
	return c.stay
}

// wants notes that the page uses a read.
func (c *readCache) wants(key, path string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.want == nil {
		c.want = map[string]wanted{}
	}
	c.want[key] = wanted{PageRead{path, body}, time.Now()}
}
