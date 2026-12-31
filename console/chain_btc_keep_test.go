//go:build !js

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"castlekeep-console/door"
	"castlekeep-console/nodes"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// fakeNode answers like a node: its height, and an output's value; it notes
// what it was asked, one line per request.
type fakeNode struct {
	mu     sync.Mutex
	height int
	asked  []string
	single bool // takes no batches
}

func (n *fakeNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	answer := func(c nodes.BTCAsk) string {
		res := fmt.Sprint(n.height)
		if c.Method == "gettxout" {
			res = "null"
		}
		return fmt.Sprintf(`{"result":%s,"error":null,"id":%d}`, res, c.ID)
	}
	var one nodes.BTCAsk
	var all []nodes.BTCAsk
	if json.Unmarshal(body, &one) == nil {
		n.asked = append(n.asked, one.Method)
		io.WriteString(w, answer(one))
		return
	}
	json.Unmarshal(body, &all)
	var names, out []string
	for _, c := range all {
		names, out = append(names, c.Method), append(out, answer(c))
	}
	n.asked = append(n.asked, strings.Join(names, "+"))
	if n.single {
		http.Error(w, "Send one JSON-RPC call (not a batch).", http.StatusBadRequest)
		return
	}
	io.WriteString(w, "["+strings.Join(out, ",")+"]")
}

func (n *fakeNode) took() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	s := strings.Join(n.asked, " ")
	n.asked = nil
	return s
}

func (n *fakeNode) grow() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.height++
}

func TestNodeKept(t *testing.T) {
	defer func(d, e time.Duration) { nodes.BTCKeepFor, nodes.BTCTryAgain = d, e }(nodes.BTCKeepFor, nodes.BTCTryAgain)
	nodes.BTCTryAgain = time.Millisecond
	n := &fakeNode{height: 7}
	srv := httptest.NewServer(n)
	c := nodes.NewBTCRPC(strings.TrimPrefix(srv.URL, "http://"), true)
	c.Kept = &nodes.BTCKept{}
	height := func() int64 {
		t.Helper()
		h, err := c.GetBlockCount()
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	out := func(i uint32) {
		t.Helper()
		if r, err := c.GetTxOut(&chainhash.Hash{}, i, true); err != nil || r != nil { // (null: not there)
			t.Fatal(r, err)
		}
	}
	height()
	out(0)
	out(1)
	if s := n.took(); s != "getblockcount gettxout gettxout" {
		t.Fatalf("the first time: %s", s)
	}
	n.grow()
	height()
	out(1)
	if s := n.took(); s != "" {
		t.Fatalf("asked again at once: %s", s)
	}
	c.Forget()
	if out(1); height() != 8 {
		t.Fatal("an old height")
	}
	if s := n.took(); strings.Count(s, "gettxout") != 2 || strings.Count(s, "getblockcount") != 1 || strings.Contains(s, " ") {
		t.Fatalf("all of it again takes one request: %q", s)
	}
	// Something sent: everything is asked again. (The fake's answer to it isn't one.)
	n.grow()
	c.RawRequest("sendrawtransaction", nil)
	n.took()
	if height() != 9 {
		t.Fatal("an old height after sending")
	}
	n.took()
	// What's coming along, once.
	c.Forget()
	c.Expect("searchrawtransactions", "a", 0, 0, 1000)
	height()
	if s := n.took(); !strings.Contains(s, "searchrawtransactions") {
		t.Fatalf("what was expected didn't come along: %s", s)
	}
	c.Forget()
	height()
	height()
	c.Kept.Mu.Lock()
	for _, w := range c.Kept.Want {
		w.Used = time.Now()
	}
	c.Kept.Mu.Unlock()
	// Too old.
	nodes.BTCKeepFor = 20 * time.Millisecond
	n.grow()
	time.Sleep(30 * time.Millisecond)
	if height() != 10 {
		t.Fatal("kept for too long")
	}
	// An older gateway takes one at a time.
	n.took()
	n.mu.Lock()
	n.single = true
	n.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	height()
	if s := n.took(); !strings.HasSuffix(s, " getblockcount") {
		t.Fatalf("an older gateway: %s", s)
	}
	height()
	if s := n.took(); s != "getblockcount" {
		t.Fatalf("an older gateway, after that: %s", s)
	}
	// Nobody there: a page's questions fail together, not one after another.
	srv.Close()
	nodes.BTCKeepFor = 8 * time.Second
	c.Kept = &nodes.BTCKept{}
	nodes.BTCTryAgain = 50 * time.Millisecond
	first := time.Now()
	for i := uint32(0); i < 20; i++ {
		if _, err := c.GetTxOut(&chainhash.Hash{}, i, true); err == nil {
			t.Fatal("an answer from nobody")
		}
	}
	if d := time.Since(first); d > time.Second {
		t.Fatalf("asked again and again: %v", d)
	}
}

// The gateway checks every question of a request, passes them on together, and
// asks the node only once for what everyone wants to know.
func TestGatewayBatches(t *testing.T) {
	n := &fakeNode{height: 7}
	node := httptest.NewServer(n)
	defer node.Close()
	g := door.NewGuard(door.DefaultLimits())
	gw := httptest.NewServer(nodes.RPCGateway(func() string { return strings.TrimPrefix(node.URL, "http://") }, g))
	defer gw.Close()
	hdr := map[string]string{"X-Forwarded-For": "203.0.113.7"}
	ask := func(methods ...string) (int, string) {
		var all []nodes.BTCAsk
		for i, m := range methods {
			all = append(all, nodes.BTCAsk{JSONRPC: "1.0", Method: m, Params: nil, ID: uint64(10 + i)})
		}
		b, _ := json.Marshal(all)
		return rawPost(t, gw.URL, b, hdr)
	}
	code, out := ask("getblockcount", "gettxout", "getrawtransaction", "getblockcount")
	var got []nodes.BTCAnswer
	if err := json.Unmarshal([]byte(out), &got); code != http.StatusOK || err != nil || len(got) != 4 {
		t.Fatal(code, out)
	}
	for i, want := range []string{"7", "null", "7", "7"} {
		if res := string(got[i].Result); res != want && !(want == "null" && res == "") || string(got[i].ID) != fmt.Sprint(10+i) {
			t.Errorf("answer %d: %s (id %s), want %s", i, got[i].Result, got[i].ID, want)
		}
	}
	if s := n.took(); s != "gettxout+getrawtransaction getblockcount" {
		t.Fatalf("the node was asked: %s", s)
	}
	n.grow()
	if ask("getblockcount"); n.took() != "" {
		t.Fatal("the height was asked for again at once")
	}
	if code, _ := rawPost(t, gw.URL, []byte(`{"method":"sendrawtransaction","params":["00"],"id":1}`), hdr); code != http.StatusOK {
		t.Fatal(code)
	}
	if _, out := ask("getblockcount"); !strings.Contains(out, "8") {
		t.Fatalf("not asked again after a transaction was sent: %s", out)
	}
	for _, m := range []string{"stop", "generate", "sendrawtransaction", "getinfo", "getblock"} {
		if code, out := ask("getblockcount", m); code != http.StatusForbidden {
			t.Errorf("%s in a batch: %d %s", m, code, out)
		}
	}
	if code, _ := rawPost(t, gw.URL, []byte(`[]`), hdr); code != http.StatusBadRequest {
		t.Errorf("an empty batch: %d", code)
	}
	if code, _ := ask(strings.Fields(strings.Repeat("gettxout ", nodes.BTCManyMost+1))...); code != http.StatusBadRequest {
		t.Errorf("too many at once: %d", code)
	}
	// A request full of questions counts as several.
	full := strings.Fields(strings.Repeat("gettxout ", nodes.BTCManyMost))
	refused := 0
	for i := 0; i < 60; i++ {
		if code, _ := ask(full...); code == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused == 0 {
		t.Error("3,000 questions at once from one address were all passed on")
	}
}
