//go:build !js

package main

// The wallet's -server option (wallet/server.go) and go run . start
// (app_start.go). Test networks only.

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/store"
	"castlekeep-console/wallet"
)

func TestSavedServer(t *testing.T) {
	data := t.TempDir()
	if s := savedServer(data, "bob"); s != "" {
		t.Fatalf("no file, but a server: %q", s)
	}
	// A server runs the public test networks, so its wallet file is in testnets.
	if err := store.WriteFile(filepath.Join(data, publicFolder, "wallet-bob.json"), []byte(`{"Version":1,"Server":"https://s.example"}`)); err != nil {
		t.Fatal(err)
	}
	if s := savedServer(data, "bob"); s != "https://s.example" {
		t.Fatalf("saved server: %q", s)
	}
	// A file with a password can't be read before it's asked for.
	if err := store.WriteFile(filepath.Join(data, "wallet-carol.json"), []byte(`{"castlekeep":"sealed"}`)); err != nil {
		t.Fatal(err)
	}
	if s := savedServer(data, "carol"); s != "" {
		t.Fatalf("a sealed file gave a server: %q", s)
	}
	// Saved and loaded with the wallet.
	w, err := wallet.NewWallet("http://127.0.0.1:1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "wallet.json")
	w.SaveTo(file)
	w.SetServer("https://s.example")
	w2, _ := wallet.NewWallet("http://127.0.0.1:1", nil, nil)
	if _, err := w2.Load(file); err != nil || w2.Server != "https://s.example" {
		t.Fatalf("server after loading: %q, %v", w2.Server, err)
	}
}

func TestStartHelpers(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if portFree(port) {
		t.Fatal("a port in use was free")
	}
	ln.Close()
	if !portFree(port) {
		t.Fatal("a closed port wasn't free")
	}
	os.Setenv("CASTLEKEEP_START", "1")
	if !underStart() {
		t.Fatal("CASTLEKEEP_START=1 not seen")
	}
	os.Unsetenv("CASTLEKEEP_START")
	if underStart() {
		t.Fatal("underStart without CASTLEKEEP_START")
	}
}

// go run . start without -name uses the wallet saved last.
func TestLastWallet(t *testing.T) {
	dir := t.TempDir()
	if n := lastWallet(dir); n != "" {
		t.Fatalf("no wallets, but %q", n)
	}
	at := time.Now().Add(-time.Hour)
	for i, f := range []string{"wallet-bob.json", "wallet-alice.json", "exchange.json", "wallet-carol.json.old-20261127-010000", "wallet-dave.json.tmp"} {
		p := filepath.Join(dir, f)
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(p, at.Add(time.Duration(i)*time.Minute), at.Add(time.Duration(i)*time.Minute))
	}
	if n := lastWallet(dir); n != "alice" {
		t.Fatalf("last wallet %q, want alice (renamed and half-written files don't count)", n)
	}
	p := filepath.Join(dir, "wallet.json") // the unnamed wallet, newest
	os.WriteFile(p, []byte("{}"), 0o600)
	if n := lastWallet(dir); n != "" {
		t.Fatalf("the unnamed wallet is newest, but %q", n)
	}
}

func TestWaitHint(t *testing.T) {
	if h := waitHint("http://127.0.0.1:9100"); !strings.Contains(h, "go run . chains") {
		t.Fatalf("local hint: %q", h)
	}
	if h := waitHint("https://castlekeep.example.com/chains"); !strings.Contains(h, "server") || strings.Contains(h, "go run . chains") {
		t.Fatalf("server hint: %q", h)
	}
}
