//go:build !js

package wallet

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
)

// A node on any other network than devnet is asked which one it's on, and then
// nothing else: no balance is shown and nothing is sent to it.
func TestSolanaWrongNetwork(t *testing.T) {
	const devnet, mainnet = "EtWTRABZaYq6iMfeYKouRu166VU2xqa1wcaWoxPkrZBG", "5eykt4UsFv8P8NJdTREpY1vzqKqZKvdpKuc147dw2N9d"
	var mu sync.Mutex
	first, asked := mainnet, map[string]int{}
	node := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var q struct{ Method string }
		json.NewDecoder(r.Body).Decode(&q)
		mu.Lock()
		defer mu.Unlock()
		asked[q.Method]++
		switch q.Method {
		case "getGenesisHash":
			fmt.Fprintf(rw, `{"jsonrpc":"2.0","id":1,"result":%q}`, first)
		case "getBalance":
			fmt.Fprint(rw, `{"jsonrpc":"2.0","id":1,"result":{"context":{"slot":9},"value":5000000000}}`)
		default:
			fmt.Fprint(rw, `{"jsonrpc":"2.0","id":1,"result":{"context":{"slot":9},"value":null}}`)
		}
	}))
	t.Cleanup(node.Close)
	x, err := exchange.NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(x.Handler())
	t.Cleanup(srv.Close)
	program := (nodes.SolAddr{7, 7, 7}).String()
	ep := nodes.EthEndpoint{URL: node.URL, Contract: program, ExitDelay: 60, SignLocally: true, Public: true}
	x.AttachEVM(basics.SolID, nodes.EthEndpoint{URL: node.URL, ExitDelay: 60, SignLocally: true, Public: true}, basics.Dollars(150))
	x.EVM[basics.SolID].Lookup = func() nodes.EVMContracts { return nodes.EVMContracts{} }
	wallet := func() *Wallet {
		w, err := NewWallet(srv.URL, map[string]nodes.UTXOConfig{}, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		w.AttachEVM(basics.SolID, ep)
		w.EVM[basics.SolID].Lookup = func() nodes.EVMContracts { return nodes.EVMContracts{Main: program} }
		return w
	}
	w := wallet()
	x.Tick()
	w.Tick()
	if n := x.EVM[basics.SolID].SetupNote; !strings.Contains(n, "MAIN network") {
		t.Errorf("the exchange's note: %q", n)
	}
	if n := w.EVM[basics.SolID].SetupNote; !strings.Contains(n, "MAIN network") {
		t.Errorf("the wallet's note: %q", n)
	}
	if got := w.EthBalance(basics.SolID); got != 0 {
		t.Errorf("the wallet shows a balance of %d", got)
	}
	if _, err := w.Send(SendReq{Chain: basics.SolID, Address: "4uQeVj5tqViQh7yWWGStvkEG1Zmhx6uasJtWCJziofM", Sats: basics.Unit}, true); err == nil {
		t.Error("the wallet sent coins there")
	}
	if err := w.EthOpen(basics.SolID, basics.Unit, false); err == nil {
		t.Error("the wallet locked coins there")
	}
	mu.Lock()
	for m, n := range asked {
		if m != "getGenesisHash" || n > 4 { // (the exchange and the wallet, each for SOL and for the dollars there)
			t.Errorf("%s was asked %d times", m, n)
		}
	}
	first = devnet
	mu.Unlock()
	if w = wallet(); w.EthBalance(basics.SolID) != 5*basics.Unit {
		t.Errorf("on devnet the balance is %d", w.EthBalance(basics.SolID))
	}
}
