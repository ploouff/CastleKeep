// An example trading bot for Castlekeep. It keeps a fixed share of your money
// in one coin: when the coin has gone up and is worth more than that share, it
// sells a little, and when it has gone down, it buys a little.
//
//	go run ./bot                              only says what it would do
//	go run ./bot -trade                       does it
//	go run ./bot -coin eth -share 30 -trade   keeps 30% in Ethereum
//
// It talks to your own wallet program on this computer, the same way the
// wallet's page does, so your wallet checks and signs every trade as always.
// It's an example to change, not advice, and it's for the test networks only,
// like everything here. BOTS.md explains it, and what else a bot can ask.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// ---------------------------------------------------------------- the idea
//
// This is the part to change for a bot of your own.

// Seen is what the bot knows when it decides. Amounts are in coins and dollars.
type Seen struct {
	Price float64 // dollars for one coin, now
	Coins float64 // yours in the vault, and not set aside for your orders
	Cash  float64 // yours on the exchange, and not set aside either
}

// Trade is what it wants to do: buy or sell coins for about this many dollars.
type Trade struct {
	Side    string // "buy", "sell", or "" for nothing
	Dollars float64
	Why     string
}

func decide(s Seen, o Options) Trade {
	worth := s.Coins * s.Price
	all := worth + s.Cash
	if all <= 0 {
		return Trade{}
	}
	over := worth - all*o.Share/100 // dollars too much in the coin; below zero: too little
	if math.Abs(over) < all*o.Band/100 {
		return Trade{} // close enough
	}
	why := fmt.Sprintf("%.1f%% of your $%.2f is in the coin, and it should be %.0f%%", 100*worth/all, all, o.Share)
	if over > 0 {
		return Trade{"sell", over, why}
	}
	return Trade{"buy", -over, why}
}

// ---------------------------------------------------------------- the limits

// Options are what you can set on the command line.
type Options struct {
	Wallet, Coin string
	Share, Band  float64 // percent
	Most, Day    float64 // dollars
	Slip, Jump   float64 // percent
	Every        time.Duration
	Rounds       int
	Trade        bool
}

type trade struct {
	at      time.Time
	dollars float64
}

// Bot is one run of it. The limits hold whatever decide comes up with.
type Bot struct {
	o     Options
	done  []trade // the last day's
	last  float64 // the price at the last look
	fails int     // trades refused in a row
	said  string
}

// left is how many dollars it may still trade today.
func (b *Bot) left(now time.Time) float64 {
	left, keep := b.o.Day, b.done[:0]
	for _, t := range b.done {
		if now.Sub(t.at) < 24*time.Hour {
			left -= t.dollars
			keep = append(keep, t)
		}
	}
	b.done = keep
	return math.Max(0, left)
}

// errStop: something is odd enough to stop for, so a person looks at it.
type errStop struct{ why string }

func (e errStop) Error() string { return e.why }

// round is one look and at most one trade.
func (b *Bot) round(now time.Time) error {
	st, err := b.state()
	if err != nil {
		return err
	}
	if why := st.wait(); why != "" {
		b.say("Waiting: " + why)
		return nil
	}
	seen := st.seen()
	if last := b.last; last > 0 && math.Abs(seen.Price/last-1)*100 > b.o.Jump {
		return errStop{fmt.Sprintf("The price went from $%.2f to $%.2f between two looks. Have a look yourself, then start the bot again.", last, seen.Price)}
	}
	b.last = seen.Price
	t := decide(seen, b.o)
	if t.Side == "" {
		b.say(fmt.Sprintf("Nothing to do at $%.2f.", seen.Price))
		return nil
	}
	dollars := math.Min(math.Min(t.Dollars, b.o.Most), b.left(now))
	if t.Side == "sell" {
		dollars = math.Min(dollars, seen.Coins*seen.Price)
	} else {
		dollars = math.Min(dollars, seen.Cash*0.98) // (the fee and a price that moves have to fit)
	}
	if dollars < 1 {
		b.say(fmt.Sprintf("Waiting: it has traded its $%.0f for today, or there's nothing left to trade with.", b.o.Day))
		return nil
	}
	what := fmt.Sprintf("%s for about $%.2f at $%.2f, because %s", t.Side, dollars, seen.Price, t.Why)
	if !b.o.Trade {
		b.say("It would " + what + ". (Add -trade to let it.)")
		return nil
	}
	fmt.Println(stamp(now), "It wants to "+what+".")
	if err := b.do(t.Side, dollars, st); err != nil {
		if b.fails++; b.fails >= 5 {
			return errStop{"Five trades in a row were refused, the last one with: " + err.Error()}
		}
		return err
	}
	b.fails, b.said = 0, ""
	b.done = append(b.done, trade{now, dollars})
	return nil
}

// say prints a line unless it's the same as the last one.
func (b *Bot) say(line string) {
	if line != b.said {
		fmt.Println(stamp(time.Now()), line)
	}
	b.said = line
}

func stamp(t time.Time) string { return t.Format("2006-01-02 15:04:05") }

// ---------------------------------------------------------------- the wallet
//
// Coins are counted in 1e-8 of a coin ("sats"), prices in millionths of a
// dollar for a whole coin, and cash in cents.

// State is the part of /api/state that the bot uses.
type State struct {
	Ready        bool
	Price        int64
	Fee          int64 // the exchange's, in hundredths of a percent
	CashCents    int64
	ExchangeDown string
	Unfinished   string
	Vault        *struct {
		Status    string
		UserSats  int64
		CloseTxid string
	}
	Buy *struct {
		End string
	}
	Book *struct {
		Hold *struct{ Sell, Cash int64 } // what your open orders set aside
	}
}

// wait says why there can't be a trade right now ("" if there can).
func (s *State) wait() string {
	switch {
	case !s.Ready:
		return "the wallet is still starting."
	case s.ExchangeDown != "":
		return s.ExchangeDown
	case s.Unfinished != "":
		return "your wallet is still finishing the last step."
	case s.Vault == nil || s.Vault.Status == "closed" || s.Vault.Status == "closing":
		return "there's no open vault for this coin. Open one on the wallet's Trade page."
	case s.Vault.Status != "open":
		return "the vault isn't open for trading right now (" + strings.ReplaceAll(s.Vault.Status, "_", " ") + ")."
	case s.Buy != nil && s.Buy.End == "":
		return "your wallet is still buying."
	case s.Price <= 0:
		return "there's no price."
	}
	return ""
}

func (s *State) seen() Seen {
	coins, cash := s.Vault.UserSats, s.CashCents
	if s.Book != nil && s.Book.Hold != nil {
		coins, cash = coins-s.Book.Hold.Sell, cash-s.Book.Hold.Cash
	}
	return Seen{float64(s.Price) / 1e6, float64(coins) / 1e8, float64(cash) / 100}
}

func (b *Bot) state() (*State, error) {
	s := &State{}
	return s, b.ask("GET", "/api/state?chain="+url.QueryEscape(b.o.Coin), nil, s)
}

// do trades. The price goes along: the wallet turns the trade down if the
// exchange wants a worse one than that.
func (b *Bot) do(side string, dollars float64, s *State) error {
	price := float64(s.Price) / 1e6
	sats := int64(dollars / price * 1e8)
	act := map[string]any{"chain": b.o.Coin, "action": "order", "side": "sell", "sats": sats, "price": int64(float64(s.Price) * (1 - b.o.Slip/100)), "fee": s.Fee}
	if side == "buy" {
		// (This one also gets the exchange to add coins to your vault, if there aren't enough in it.)
		act["action"], act["side"], act["price"] = "buy", "buy", int64(float64(s.Price)*(1+b.o.Slip/100))
	}
	return b.ask("POST", "/api/action", act, &struct{}{})
}

// ask sends one request to the wallet program.
func (b *Bot) ask(method, path string, in, out any) error {
	var body bytes.Buffer
	if in != nil {
		json.NewEncoder(&body).Encode(in)
	}
	req, err := http.NewRequest(method, b.o.Wallet+path, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return fmt.Errorf("the wallet program at %s doesn't answer. Is its window still open?", b.o.Wallet)
	}
	defer resp.Body.Close()
	var all json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&all); err != nil || resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the wallet program answered %s", resp.Status)
	}
	var said struct{ Error string }
	if json.Unmarshal(all, &said); said.Error != "" {
		return errors.New(said.Error)
	}
	return json.Unmarshal(all, out)
}

// ownComputer: whoever can reach the wallet program can trade with it, so a
// bot belongs on the same computer.
func ownComputer(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

func main() {
	var o Options
	flag.StringVar(&o.Wallet, "wallet", "http://127.0.0.1:9300", "your wallet program's address")
	flag.StringVar(&o.Coin, "coin", "btc", "which coin: btc, ltc, eth, pol, base, bnb, avax or sol")
	flag.Float64Var(&o.Share, "share", 50, "the percentage of your money to keep in the coin")
	flag.Float64Var(&o.Band, "band", 2, "how far off that may be before it trades, in percent of your money")
	flag.Float64Var(&o.Most, "most", 200, "the most dollars in one trade")
	flag.Float64Var(&o.Day, "day", 1000, "the most dollars traded in 24 hours")
	flag.Float64Var(&o.Slip, "slip", 1, "the most a price may be worse than the one it saw, in percent")
	flag.Float64Var(&o.Jump, "jump", 10, "stop if the price moves more than this many percent between two looks")
	flag.DurationVar(&o.Every, "every", 30*time.Second, "how often it looks")
	flag.IntVar(&o.Rounds, "rounds", 0, "stop after this many looks (0: go on until you stop it)")
	flag.BoolVar(&o.Trade, "trade", false, "really trade; without this it only says what it would do")
	flag.Parse()
	o.Wallet = strings.TrimSuffix(o.Wallet, "/")
	if !ownComputer(o.Wallet) {
		fmt.Println("The wallet program has to be on this computer (http://127.0.0.1:...).")
		os.Exit(1)
	}
	b := &Bot{o: o}
	fmt.Printf("Keeping %.0f%% of your money in %s, with at most $%.0f a trade and $%.0f a day. Press Ctrl+C to stop.\n", o.Share, strings.ToUpper(o.Coin), o.Most, o.Day)
	for i := 1; ; i++ {
		var stop errStop
		if err := b.round(time.Now()); errors.As(err, &stop) {
			fmt.Println(stamp(time.Now()), "Stopped.", stop.why)
			os.Exit(1)
		} else if err != nil {
			b.say("It didn't work: " + err.Error())
		}
		if i == o.Rounds {
			return
		}
		time.Sleep(o.Every)
	}
}
