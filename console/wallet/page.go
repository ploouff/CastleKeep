package wallet

import (
	"encoding/json"
	"errors"
	"time"

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
)

// AskPage asks the exchange for several reads at once.
func (w *Wallet) AskPage(reads []talk.PageRead) (r talk.PageResp, err error) {
	return r, w.Call(talk.PagePath, talk.PageReq{Account: w.Account, Reads: reads}, &r)
}

// wanted is a read the page has used lately.
type wanted struct {
	talk.PageRead
	used time.Time
}

// all answers a read together with everything else the page has used lately
// and that's getting old. ok is false if it has to be asked on its own.
func (c *readCache) all(key, path string, body []byte, resp any, ask func([]talk.PageRead) (talk.PageResp, error)) (ok bool, err error) {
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
	keys, reads := []string{key}, []talk.PageRead{{Path: path, Body: body}}
	for k, q := range c.want {
		a, have := c.answers[k]
		if now.Sub(q.used) > talk.PageWanted+c.lasts() {
			delete(c.want, k)
		} else if k != key && len(reads) < talk.PageReadsN && (!have || now.Sub(a.at) >= c.lasts()/2 && len(a.body) <= talk.PageBig) {
			keys, reads = append(keys, k), append(reads, q.PageRead)
		}
	}
	c.mu.Unlock()
	r, err := ask(reads)
	if err != nil && !basics.Unreachable(err) || err == nil && len(r.Answers) != len(reads) {
		// An older exchange, or one that takes offence at one of them.
		c.mu.Lock()
		defer c.mu.Unlock()
		var limit basics.SaidErr
		if errors.As(err, &limit) && limit.Code == http.StatusTooManyRequests {
			return true, err
		}
		if c.alone = now.Add(talk.PageWanted); err == nil || basics.NotThere(err) {
			c.alone = now.Add(talk.PageAlone)
		}
		return false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stay = time.Duration(min(max(r.Again, 0), talk.PageSlow.Milliseconds())) * time.Millisecond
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
func (c *readCache) lasts() time.Duration { return max(talk.ReadCacheFor, c.stay) }

// firstReads are what every page asks for when it opens, so that they come
// along with the first one that's asked.
func (w *Wallet) firstReads() {
	w.Reads.mu.Lock()
	open := w.Reads.want != nil
	w.Reads.mu.Unlock()
	if open {
		return
	}
	add := func(path string, req any) {
		if b, err := json.Marshal(req); err == nil {
			w.Reads.wants(path+" "+string(b), path, b)
		}
	}
	add("/v1/cashbalance", talk.CashReq{Account: w.Account})
	for id := range w.Chains {
		add("/v1/info", talk.InfoReq{Chain: id})
	}
	for id := range w.EVM {
		add("/v1/info", talk.InfoReq{Chain: id})
		add("/v1/eth/info", talk.EthChainReq{Chain: id})
	}
}

// slow is how long to leave between other questions that can wait, while many
// wallets are open: 0 when there's no need to.
func (c *readCache) slow() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stay <= talk.ReadCacheFor {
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
	c.want[key] = wanted{talk.PageRead{Path: path, Body: body}, time.Now()}
}
