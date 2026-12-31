package exchange

// The list of exchanges (separate programs + browser wallet). Several exchange
// programs can run on the same test chains, each with its own name, keys,
// prices, cash and file:
//
//	go run . exchange                                     (North)
//	go run . exchange -name South -port 9201              (exchange-south.json)
//
// Each one tells the chains program its name and address every announceEvery,
// and wallets ask the chains program for the list (wallet/exchanges.go). A
// wallet talks to each exchange directly: the list only says where they are.
//
// Test networks only. Not audited.

import (
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/talk"
)

const (
	listedMost = 12
)

const FirstExchange = "North" // the name of an exchange started without one

const FirstPath = "/exchange"

var announceEvery = 20 * time.Second

// About answers AboutPath: public and unsigned, the same for everyone.
func (x *Exchange) About() talk.AboutResp {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	return talk.AboutResp{ID: x.ID, Name: x.name, Contact: x.contact}
}

// SetName names the exchange.
func (x *Exchange) SetName(name string) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.name = name
	x.Save()
}

// ExchangeFile is the file of the exchange started with -name ("" for the
// first one).
func ExchangeFile(name string) string {
	if name == "" || strings.EqualFold(name, FirstExchange) {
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

// ExchangePath is where an exchange is on a server's own address (SERVER.md)
// and on go run . web's.
func ExchangePath(name string) string {
	if ExchangeFile(name) == "exchange.json" {
		return FirstPath
	}
	return "/x/" + strings.ToLower(name)
}

// ExchangeListing is the chains program's list. It isn't saved: the exchanges
// tell it again after a restart.
type ExchangeListing struct {
	mu   sync.Mutex
	list []talk.ExchangeEntry
}

// goodPath: /exchange, or /x/ and a short name.
func goodPath(p string) bool {
	name, ok := strings.CutPrefix(p, "/x/")
	return p == "/exchange" || ok && name != "" && len(name) <= 32 && basics.Only(name, func(c byte) bool { return basics.IsSmall(c) || basics.IsDigit(c) || c == '_' || c == '-' })
}

func (l *ExchangeListing) Add(e talk.ExchangeEntry) (talk.Empty, error) {
	u, err := url.Parse(e.URL)
	if err != nil || u.Scheme != "http" || !door.IsLoopback(u.Host) || !goodPath(e.Path) || !basics.ValidName(e.Name) || e.Name == "" ||
		len(e.ID) == 0 || len(e.ID) > 64 {
		return talk.Empty{}, basics.UserErr("That isn't an exchange on this computer.")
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
		return talk.Empty{}, basics.UserErr("There are %d exchanges in the list already.", listedMost)
	default:
		l.list = append(l.list, e)
	}
	return talk.Empty{}, nil
}

// All is the list, without the addresses on this computer if it's shared.
func (l *ExchangeListing) All(shared bool) []talk.ExchangeEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]talk.ExchangeEntry{}, l.list...)
	for i := range out {
		if shared {
			out[i].URL = ""
		}
	}
	return out
}

// Announce tells the chains program about this exchange, again and again: the
// chains program may be started again, and it doesn't keep the list.
func (x *Exchange) Announce(chains, at, path string) {
	for {
		me := x.About()
		door.CallAs("the chains", door.TowerClient, chains, "/exchanges/add", talk.ExchangeEntry{ID: me.ID, Name: me.Name, URL: at, Path: path}, nil)
		time.Sleep(announceEvery)
	}
}
