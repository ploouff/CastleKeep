package main

// A wallet's questions to a public network's Bitcoin node.
//
// A friend's wallet reaches the node through the server's gateway
// (app_shared.go). Its page asked the same things over and over: is each coin
// still there, how high is the chain, what's waiting. That was nine questions
// a second for every open page, on a network with a block every ten minutes.
// So on a public network a wallet keeps an answer for btcKeepFor, and asks
// again for everything its page has used lately in one request (a JSON-RPC
// batch). Sending a transaction, or anything the wallet does at the exchange,
// forgets every answer, so its own doings show at once.
//
// The gateway takes such a batch apart and checks each question like one that
// comes alone. What's the same for everyone (the height, what's waiting, the
// fee) it asks the node only once every couple of seconds, however many
// wallets want to know.
//
// Test networks only. Not audited.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcjson"

	http "castlekeep-console/nethttp"
)

const (
	btcManyMost = 50               // questions in one request
	btcSameFor  = 2 * time.Second  // the gateway: answers that are the same for everyone
	btcAlone    = 10 * time.Minute // a gateway that takes no batches isn't tried again before this
)

// btcKeepFor is how long a wallet keeps a public node's answer.
var btcKeepFor = 8 * time.Second

// btcKeeps are the questions whose answers are kept, and whether they're the
// same for everyone.
var btcKeeps = map[string]bool{"getblockcount": true, "getrawmempool": true, "estimatefee": true,
	"gettxout": false, "getrawtransaction": false, "searchrawtransactions": false}

type btcAsk struct {
	JSONRPC string            `json:"jsonrpc"`
	Method  string            `json:"method"`
	Params  []json.RawMessage `json:"params"`
	ID      uint64            `json:"id"`
}

type btcSaid struct {
	res json.RawMessage
	err error
	at  time.Time
}

type btcWanted struct {
	method string
	params []json.RawMessage
	used   time.Time
	once   bool // wanted once (expect), not again and again
}

// btcKept is what a wallet keeps (nil: every question is asked).
type btcKept struct {
	mu    sync.Mutex
	turn  sync.Mutex // held while asking (before mu)
	said  map[string]btcSaid
	want  map[string]btcWanted
	gen   int // goes up when everything is forgotten
	alone time.Time
	down  btcSaid // nobody answered a moment ago: whatever is asked next needn't wait for that too
}

func btcKey(method string, params []json.RawMessage) string {
	b, _ := json.Marshal(params)
	return method + " " + string(b)
}

// forget: the next question is asked afresh.
func (c *btcRPC) forget() {
	if c.kept == nil {
		return
	}
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	c.kept.gen++
	c.kept.said, c.kept.down = nil, btcSaid{}
}

// expect says that this will be asked in a moment, so it can come along with
// the first question that is.
func (c *btcRPC) expect(method string, params ...any) {
	if c.kept == nil {
		return
	}
	raw := make([]json.RawMessage, len(params))
	for i, p := range params {
		b, err := json.Marshal(p)
		if err != nil {
			return
		}
		raw[i] = b
	}
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	c.kept.wants(btcWanted{method, raw, time.Now(), true})
}

// wants notes a question (mu held).
func (k *btcKept) wants(q btcWanted) {
	if k.want == nil {
		k.want = map[string]btcWanted{}
	}
	k.want[btcKey(q.method, q.params)] = q
}

func (k *btcKept) recent(key string) (btcSaid, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	a, ok := k.said[key]
	return a, ok && time.Since(a.at) < btcKeepFor
}

// ask answers a question from what's kept, or asks it together with the
// others that are getting old. ok is false if it has to be asked alone.
func (k *btcKept) ask(c *btcRPC, method string, params []json.RawMessage) (res json.RawMessage, err error, ok bool) {
	key := btcKey(method, params)
	k.mu.Lock()
	old, had := k.want[key]
	k.wants(btcWanted{method, params, time.Now(), had && old.once})
	k.mu.Unlock()
	if a, fresh := k.recent(key); fresh {
		return a.res, a.err, true
	}
	k.turn.Lock() // one at a time: the others want what this one brings
	defer k.turn.Unlock()
	if a, fresh := k.recent(key); fresh {
		return a.res, a.err, true
	}
	k.mu.Lock()
	now, gen := time.Now(), k.gen
	if k.down.err != nil && now.Sub(k.down.at) < btcSameFor {
		k.mu.Unlock()
		return nil, k.down.err, true
	}
	if now.Before(k.alone) {
		k.mu.Unlock()
		return nil, nil, false
	}
	keys, asks := []string{key}, []btcAsk{{"1.0", method, params, 0}}
	for q, w := range k.want {
		a, have := k.said[q]
		if now.Sub(w.used) > btcKeepFor+4*time.Second || w.once && have {
			delete(k.want, q)
		} else if q != key && len(asks) < btcManyMost && (!have || now.Sub(a.at) >= btcKeepFor/2) {
			keys, asks = append(keys, q), append(asks, btcAsk{"1.0", w.method, w.params, uint64(len(asks))})
		}
	}
	k.mu.Unlock()
	said, err := c.many(asks)
	if err != nil && !errors.As(err, new(noAnswer)) {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.alone = now.Add(btcAlone) // an older gateway
		return nil, nil, false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down = (btcSaid{}); err != nil {
		k.down = btcSaid{err: err, at: time.Now()}
		return nil, err, true
	}
	if k.gen == gen { // nothing was sent meanwhile
		if k.said == nil {
			k.said = map[string]btcSaid{}
		}
		for q, a := range k.said {
			if now.Sub(a.at) > btcKeepFor {
				delete(k.said, q)
			}
		}
		for i, q := range keys {
			if !errors.As(said[i].err, new(noAnswer)) {
				k.said[q] = said[i]
			}
		}
	}
	return said[0].res, said[0].err, true
}

// many asks several questions in one request.
func (c *btcRPC) many(asks []btcAsk) ([]btcSaid, error) {
	body, err := json.Marshal(asks)
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		out, err := c.manyOnce(body, len(asks))
		if !errors.As(err, new(noAnswer)) || try == btcTries {
			return out, err
		}
		time.Sleep(btcTryAgain * time.Duration(try))
	}
}

func (c *btcRPC) manyOnce(body []byte, n int) ([]btcSaid, error) {
	r, err := http.NewRequest(http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", btcAuth)
	resp, err := btcClient.Do(r)
	if err != nil {
		return nil, noAnswer{err}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, noAnswer{err}
	}
	var all []btcAnswer
	if err := json.Unmarshal(b, &all); err != nil || len(all) != n {
		if resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests {
			return nil, noAnswer{errors.New("the node's gateway said: " + resp.Status)} // it's there, but busy
		}
		return nil, errors.New("no batches here")
	}
	out := make([]btcSaid, n)
	for i, a := range all {
		out[i] = btcSaid{a.Result, nil, time.Now()}
		if a.Error != nil {
			out[i].err = a.Error
		} else if a.Result == nil {
			out[i].err = noAnswer{errors.New("the node didn't answer")}
		}
	}
	return out, nil
}

type btcAnswer struct {
	Result json.RawMessage   `json:"result"`
	Error  *btcjson.RPCError `json:"error"`
	ID     json.RawMessage   `json:"id,omitempty"`
}

// ------------------------------------------------------------------ the gateway

// nodeSame are the node's answers that are the same for everyone.
type nodeSame struct {
	mu   sync.Mutex
	said map[string]*nodeAnswer
}

type nodeAnswer struct {
	mu sync.Mutex // held while asking, so that the node is asked once
	a  btcAnswer
	at time.Time
}

// ask gives an answer from the last btcSameFor, or asks the node.
func (s *nodeSame) ask(key string, node func() btcAnswer) btcAnswer {
	s.mu.Lock()
	if s.said == nil || len(s.said) > 100 { // (the questions are the callers' own words)
		s.said = map[string]*nodeAnswer{}
	}
	n := s.said[key]
	if n == nil {
		n = &nodeAnswer{}
		s.said[key] = n
	}
	s.mu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.at.IsZero() || time.Since(n.at) >= btcSameFor {
		n.a = node()
		n.at = time.Now()
		if n.a.Error == nil && n.a.Result == nil {
			n.at = time.Time{} // no answer: the next one asks again
		}
	}
	return n.a
}

func (s *nodeSame) forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.said = nil
}

// nodeMany asks the node several questions in one request; each one's ID is its
// place in out. false: it didn't work, so they have to be asked one by one.
func nodeMany(asks []btcAsk, out []btcAnswer, send func(body []byte) (*http.Response, error)) bool {
	for i := range asks {
		if asks[i].Params == nil {
			asks[i].Params = []json.RawMessage{}
		}
	}
	b, err := json.Marshal(asks)
	if err != nil {
		return false
	}
	resp, err := send(b)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var all []btcAnswer
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&all) != nil || len(all) != len(asks) {
		return false
	}
	for i, a := range all {
		if string(a.ID) != fmt.Sprint(asks[i].ID) {
			return false
		}
		out[asks[i].ID] = a
	}
	return true
}

// batch answers several questions at once: only ones that read, each checked
// like a single one.
func (s *nodeSame) batch(w http.ResponseWriter, body []byte, may func(n int) bool, send func(body []byte) (*http.Response, error)) {
	var calls []btcAsk
	if json.Unmarshal(body, &calls) != nil || len(calls) == 0 || len(calls) > btcManyMost {
		http.Error(w, "Send one JSON-RPC call, or a few that only read.", http.StatusBadRequest)
		return
	}
	for _, c := range calls {
		if _, ok := btcKeeps[strings.ToLower(c.Method)]; !ok {
			http.Error(w, "The gateway doesn't pass on "+c.Method+" together with others.", http.StatusForbidden)
			return
		}
	}
	if !may(len(calls)) {
		writeErr(w, http.StatusTooManyRequests, tooMany)
		return
	}
	// What isn't the same for everyone goes to the node in one request too: it
	// closes the connection after each.
	out := make([]btcAnswer, len(calls))
	var own []btcAsk
	for i, c := range calls {
		if c.Method = strings.ToLower(c.Method); !btcKeeps[c.Method] {
			c.ID = uint64(i)
			own = append(own, c)
		}
	}
	together := false
	if len(own) > 1 {
		together = nodeMany(own, out, send)
	}
	for i, c := range calls {
		c.Method = strings.ToLower(c.Method)
		if c.Params == nil {
			c.Params = []json.RawMessage{}
		}
		node := func() (a btcAnswer) {
			b, err := json.Marshal(c)
			if err != nil {
				return a
			}
			resp, err := send(b)
			if err != nil {
				return a
			}
			defer resp.Body.Close()
			if json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&a) != nil {
				return btcAnswer{}
			}
			return a
		}
		if btcKeeps[c.Method] {
			out[i] = s.ask(btcKey(c.Method, c.Params), node)
		} else if !together {
			out[i] = node()
		}
		out[i].ID, _ = json.Marshal(c.ID)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
