package main

// The list of exchanges (separate programs + browser wallet). Several exchange
// programs can run on the same test chains, each with its own name, keys,
// prices, cash and file:
//
//	go run . exchange                                     (North)
//	go run . exchange -name South -port 9201              (exchange-south.json)
//
// Each one tells the chains program its name and address every announceEvery,
// and wallets ask the chains program for the list (wallet_exchanges.go). A
// wallet talks to each exchange directly: the list only says where they are.
//
// Test networks only. Not audited.

import (
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	listedMost = 12
)

const aboutPath = "/v1/about"

const firstExchange = "North" // the name of an exchange started without one

const firstPath = "/exchange"

var announceEvery = 20 * time.Second

// AboutResp is what an exchange calls itself. The ID is made once and kept in
// its file, so a wallet knows it again at another address.
type AboutResp struct {
	ID      string
	Name    string
	Contact string `json:",omitempty"` // who runs it, and how to reach them (exchange_announce.go)
}

// About answers aboutPath: public and unsigned, the same for everyone.
func (x *Exchange) About() AboutResp {
	x.mu.Lock()
	defer x.mu.Unlock()
	return AboutResp{x.id, x.name, x.contact}
}

// SetName names the exchange.
func (x *Exchange) SetName(name string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.name = name
	x.save()
}

// exchangeFile is the file of the exchange started with -name ("" for the
// first one).
func exchangeFile(name string) string {
	if name == "" || strings.EqualFold(name, firstExchange) {
		return "exchange.json"
	}
	return "exchange-" + strings.ToLower(name) + ".json"
}

// candlesFor is the price history file that belongs to an exchange's file:
// candles.json, or candles-south.json beside exchange-south.json.
func candlesFor(path string) string {
	dir, base := filepath.Split(path)
	if name, ok := strings.CutPrefix(base, "exchange-"); ok {
		return filepath.Join(dir, "candles-"+name)
	}
	return filepath.Join(dir, candlesFile)
}

// exchangePath is where an exchange is on a server's own address (SERVER.md)
// and on go run . web's.
func exchangePath(name string) string {
	if exchangeFile(name) == "exchange.json" {
		return firstPath
	}
	return "/x/" + strings.ToLower(name)
}

// ExchangeEntry is one line of the list.
type ExchangeEntry struct {
	ID, Name string
	URL      string `json:",omitempty"` // on the computer it runs on; left out on a shared server
	Path     string // on the server's address
}

// exchangeListing is the chains program's list. It isn't saved: the exchanges
// tell it again after a restart.
type exchangeListing struct {
	mu   sync.Mutex
	list []ExchangeEntry
}

// goodPath: /exchange, or /x/ and a short name.
func goodPath(p string) bool {
	name, ok := strings.CutPrefix(p, "/x/")
	return p == "/exchange" || ok && name != "" && len(name) <= 32 && only(name, func(c byte) bool { return isSmall(c) || isDigit(c) || c == '_' || c == '-' })
}

func (l *exchangeListing) add(e ExchangeEntry) (empty, error) {
	u, err := url.Parse(e.URL)
	if err != nil || u.Scheme != "http" || !isLoopback(u.Host) || !goodPath(e.Path) || !validName(e.Name) || e.Name == "" ||
		len(e.ID) == 0 || len(e.ID) > 64 {
		return empty{}, userErr("That isn't an exchange on this computer.")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	at := -1
	for i, o := range l.list {
		if o.Path == e.Path || o.ID == e.ID {
			at = i
		}
	}
	switch {
	case at >= 0:
		l.list[at] = e
	case len(l.list) >= listedMost:
		return empty{}, userErr("There are %d exchanges in the list already.", listedMost)
	default:
		l.list = append(l.list, e)
	}
	return empty{}, nil
}

// all is the list, without the addresses on this computer if it's shared.
func (l *exchangeListing) all(shared bool) []ExchangeEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]ExchangeEntry{}, l.list...)
	for i := range out {
		if shared {
			out[i].URL = ""
		}
	}
	return out
}

// announce tells the chains program about this exchange, again and again: the
// chains program may be started again, and it doesn't keep the list.
func (x *Exchange) announce(chains, at, path string) {
	for {
		me := x.About()
		callAs("the chains", towerClient, chains, "/exchanges/add", ExchangeEntry{me.ID, me.Name, at, path}, nil)
		time.Sleep(announceEvery)
	}
}

// askExchanges asks the chains program for the list, with each exchange's
// address as this wallet reaches it: on a server (or in a page) at the same
// address as the chains, else directly.
func askExchanges(chains string) func() ([]ExchangeEntry, error) {
	return func() ([]ExchangeEntry, error) {
		var out []ExchangeEntry
		err := callAs("the chains", towerClient, chains, "/exchanges", empty{}, &out)
		return out, err
	}
}
