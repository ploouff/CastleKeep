//go:build !js

package nodes

import (
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPostingFee: on Base a payment also pays for being written to Ethereum,
// so "send all" has to leave that. Nothing extra elsewhere.
func TestPostingFee(t *testing.T) {
	var data string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var q struct {
			Params []json.RawMessage `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		var tx struct{ Data string }
		json.Unmarshal(q.Params[0], &tx)
		data = tx.Data
		json.NewEncoder(rw).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": "0x618c9ab"})
	}))
	defer srv.Close()
	if fee := (&EthEngine{URL: srv.URL, Public: true, ChainID: big.NewInt(baseSepolia)}).PostingFee(); fee.Int64() != 2*0x618c9ab {
		t.Fatalf("Base's posting fee: %v", fee)
	}
	if !strings.HasPrefix(data, "0xf1c7a58b") { // getL1FeeUpperBound(uint256)
		t.Fatalf("asked %s", data)
	}
	if fee := (&EthEngine{URL: srv.URL, Public: true, ChainID: big.NewInt(11155111)}).PostingFee(); fee.Sign() != 0 {
		t.Fatalf("a posting fee on Sepolia: %v", fee)
	}
}

// TestTipFloor: a public node may suggest a tip of nearly nothing. The wallet
// offers a little more, so a busy block doesn't leave it out.
func TestTipFloor(t *testing.T) {
	suggested := "0x2"
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var q struct {
			Method string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		res := map[string]any{"eth_getBlockByNumber": map[string]string{"baseFeePerGas": "0x32dcd5a"},
			"eth_maxPriorityFeePerGas": suggested, "eth_gasPrice": "0x32dcd5c"}[q.Method]
		json.NewEncoder(rw).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": res})
	}))
	defer srv.Close()
	tip, most, err := (&EthEngine{URL: srv.URL, Public: true}).FeeCaps()
	if err != nil || tip.Cmp(minTip) != 0 || most.Cmp(new(big.Int).Add(minTip, big.NewInt(2*0x32dcd5a))) != 0 {
		t.Fatalf("tip %v, at most %v (%v)", tip, most, err)
	}
	// And one that asks for a fortune doesn't get it.
	suggested = "0xde0b6b3a7640000" // a whole coin per unit of gas
	if tip, _, err := (&EthEngine{URL: srv.URL, Public: true}).FeeCaps(); err != nil || tip.Cmp(tipMost) != 0 {
		t.Fatalf("a tip of %v (%v)", tip, err)
	}
}
