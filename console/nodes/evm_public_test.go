//go:build !js

package nodes

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestExitWindowFlag(t *testing.T) {
	for in, want := range map[string]int64{"1h": 3600, "24h": 86400, "30m": 1800, "1m": 60} {
		if got, err := ParseExitWindow(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, bad := range []string{"30s", "25h", "soon", ""} {
		if _, err := ParseExitWindow(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if DurText(3600) != "1 hour" || DurText(86400) != "24 hours" || DurText(1800) != "30 minutes" {
		t.Error("durText")
	}
}

func TestRPCCache(t *testing.T) {
	var c rpcCache
	n := 0
	fetch := func() (json.RawMessage, error) { n++; return json.RawMessage(fmt.Sprint(n)), nil }
	a, _ := c.get("eth_blockNumber", []any{}, fetch)
	b, _ := c.get("eth_blockNumber", []any{}, fetch)
	if string(a) != "1" || string(b) != "1" {
		t.Fatalf("a read wasn't kept: %s %s", a, b)
	}
	c.get("eth_sendRawTransaction", []any{"0x"}, fetch)
	c.get("eth_sendRawTransaction", []any{"0x"}, fetch)
	if n != 3 {
		t.Fatalf("a transaction was cached (%d fetches)", n)
	}
	c.forget()
	if x, _ := c.get("eth_blockNumber", []any{}, fetch); string(x) != "4" {
		t.Fatalf("forget didn't drop the reads: %s", x)
	}
	c.SetFinal(true, "0xabc", 1)
	if r, ok := c.final("0xabc"); !ok || r != 1 {
		t.Fatal("a finished receipt wasn't kept")
	}
}
