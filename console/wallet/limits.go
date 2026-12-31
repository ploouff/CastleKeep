package wallet

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

type readCache struct {
	mu      sync.Mutex
	answers map[string]readAnswer
	gen     int // goes up with every call that may change what the page shows

	// Several reads in one request (exchange/page.go).
	turn  sync.Mutex        // held while asking (before mu)
	want  map[string]wanted // what the page has used lately
	stay  time.Duration     // how long the exchange says an answer may be shown
	alone time.Time         // until then each read is asked on its own
	more  func()            // what else forgets its answers (the Bitcoin node's)
}

type readAnswer struct {
	body []byte
	err  error // nobody answered: the next ones needn't wait for that too
	at   time.Time
}

// Sent is told about every call the wallet makes.
func (c *readCache) Sent(path string) {
	if talk.PageReads[path] || path == talk.PagePath || path == talk.FillsPath || path == talk.ReservesPath || path == talk.ReservesProof {
		return
	}
	c.forget()
}

// forget forgets every answer.
func (c *readCache) forget() {
	if c.more != nil {
		c.more()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.answers = nil
}

// again forgets that a read got no answer, so the next one asks afresh instead
// of repeating that.
func (c *readCache) again(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, a := range c.answers {
		if a.err != nil && strings.HasPrefix(k, path+" ") {
			delete(c.answers, k)
		}
	}
}

// look answers one of the page's reads from a recent answer, or runs send.
func (c *readCache) look(path string, req, resp any, send func() error, many func([]talk.PageRead) (talk.PageResp, error)) error {
	rb, err := json.Marshal(req)
	if !talk.PageReads[path] || talk.ReadCacheFor <= 0 || resp == nil || err != nil {
		return send()
	}
	key := path + " " + string(rb)
	c.wants(key, path, rb)
	c.mu.Lock()
	gen := c.gen
	c.mu.Unlock()
	if a, ok := c.recent(key); ok {
		if a.err != nil {
			return a.err
		}
		if json.Unmarshal(a.body, resp) == nil {
			return nil
		}
	}
	if many != nil {
		if ok, err := c.all(key, path, rb, resp, many); ok {
			return err
		}
	}
	var body []byte
	no := send()
	if no == nil {
		body, err = json.Marshal(resp)
	}
	if err != nil || no != nil && !basics.Unreachable(no) {
		return no
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == gen { // nothing was changed while it was asked
		if c.answers == nil || len(c.answers) > 1000 {
			c.answers = map[string]readAnswer{}
		}
		c.answers[key] = readAnswer{body, no, time.Now()}
	}
	return no
}
