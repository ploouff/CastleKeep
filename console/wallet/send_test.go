//go:build !js

package wallet

import (
	"bytes"
	"strings"
	"testing"

	"castlekeep-console/nodes"

	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/btcsuite/btcd/chaincfg"
)

// TestSendAddresses checks which addresses the wallet sends to (no node needed).
func TestSendAddresses(t *testing.T) {
	reg, sig := &chaincfg.RegressionNetParams, &chaincfg.SigNetParams
	ltc := nodes.LtcConfig("").Params
	prog20, prog32 := bytes.Repeat([]byte{7}, 20), bytes.Repeat([]byte{9}, 32)
	scripts := map[string][]byte{
		"SegWit address":        append([]byte{0x00, 20}, prog20...),
		"SegWit script address": append([]byte{0x00, 32}, prog32...),
		"Taproot address":       append([]byte{0x51, 32}, prog32...),
	}
	for kind, want := range scripts {
		for _, p := range []*chaincfg.Params{reg, sig, &ltc} {
			a := nodes.Address(want, p)
			for _, typed := range []string{a, " " + strings.ToUpper(a) + "\n"} {
				got, k, err := sendScript(typed, p, "Bitcoin")
				if err != nil || !bytes.Equal(got, want) || k != kind {
					t.Fatalf("%s on %s (%q): got %x %q %v", kind, p.Name, typed, got, k, err)
				}
			}
		}
	}
	refused := func(text string, p *chaincfg.Params, contains string) {
		t.Helper()
		if _, _, err := sendScript(text, p, "Bitcoin"); err == nil || !strings.Contains(err.Error(), contains) {
			t.Fatalf("%q on %s: want a refusal with %q, got %v", text, p.Name, contains, err)
		}
	}
	tb := nodes.Address(scripts["SegWit address"], sig)
	refused(tb, reg, "another test network")
	refused(nodes.Address(scripts["SegWit address"], reg), sig, "another test network")
	refused(tb, &ltc, "another test network")
	refused(nodes.Address(scripts["Taproot address"], &chaincfg.MainNetParams), sig, "main network")
	refused("1BoatSLRHtKNngkdXEeobR76b53LETtpyT", reg, "main network")
	refused("ltc1qg82tyjkdj5w5m7ynzp0hz7ls6ztsre6ydzsxgy", sig, "main network")
	refused(tb[:len(tb)-1]+map[bool]string{true: "q", false: "p"}[tb[len(tb)-1] != 'q'], sig, "doesn't check out")
	refused("0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed", sig, "EVM chain")
	refused("", sig, "Type or paste")
	refused("hello", sig, "isn't a Bitcoin test-network address")
	// Taproot written with the old checksum (bech32, not bech32m) isn't valid.
	conv, _ := bech32.ConvertBits(prog32, 8, 5, true)
	old, _ := bech32.Encode("tb", append([]byte{1}, conv...))
	refused(old, sig, "doesn't check out")
	// Older-style test-network addresses are fine.
	if _, k, err := sendScript("mipcBbFg9gMiCh81Kj8tqqdgoZub1ZJRfn", sig, "Bitcoin"); err != nil || k != "older-style address" {
		t.Fatalf("older-style address: %q %v", k, err)
	}

	// EVM: any case is fine, mixed case must match its checksum (EIP-55).
	good := "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	for _, typed := range []string{good, strings.ToLower(good), "0x" + strings.ToUpper(good[2:]), "  " + good} {
		if got, err := evmAddress(typed, "Ethereum"); err != nil || got != good {
			t.Fatalf("%q: got %q %v", typed, got, err)
		}
	}
	for text, contains := range map[string]string{
		"0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAeD": "doesn't check out",
		"0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAe":  "whole address",
		tb: "isn't an address on Ethereum",
		"": "Type or paste",
	} {
		if _, err := evmAddress(text, "Ethereum"); err == nil || !strings.Contains(err.Error(), contains) {
			t.Fatalf("%q: want a refusal with %q, got %v", text, contains, err)
		}
	}
}
