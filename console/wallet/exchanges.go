package wallet

// One wallet, several exchanges (separate programs + browser wallet).
//
// The coins in the wallet are the same everywhere: one purse per coin (wallet/wallet.go,
// wallet/eth.go). For each exchange there is a Wallet of its own around it, with
// its own account, account key, cash, vaults, orders and place at the
// watchtower. So everything a wallet checks and signs is as it was with one
// exchange, and:
//
//   - Exchanges can't tell from the account that two belong to one user, and a
//     request signed for one is no use at another (each has its own key).
//     (On the chain they can: the vaults are paid from the same wallet.)
//   - They share one lock, so two of them never spend the same coin. An
//     exchange that doesn't answer is left alone (quiet) until it does (knock),
//     which happens without the lock, so it doesn't hold up the others.
//   - The first one (main) keeps the wallet's file, with the others in it, and
//     the things that aren't about one exchange: history, messages, alerts,
//     favourites, the backup or account.
//
// The chains program says which exchanges there are (exchange/list.go). The
// page asks each one what an amount costs there (Offers) and can pick the best.
//
// Test networks only. Not audited.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
)

const MainKey = "main"

var (
	exchangesEvery = time.Minute     // how often the wallet asks for the list
	KnockEvery     = 3 * time.Second // and whether a quiet exchange is back
	exchangesMost  = 8               // exchanges one wallet uses
	AboutClient    = &http.Client{Timeout: 5 * time.Second}
	ManyClient     = &http.Client{Timeout: 15 * time.Second} // with several exchanges: one that hangs holds up the others for so long, once
)

// exchangeList is what the first wallet needs to find the others.
type exchangeList struct {
	mu    sync.Mutex // one look at a time
	Ask   func() ([]talk.ExchangeEntry, error)
	site  string // the server's address, for entries that are a path on it; "" for programs on this computer
	next  time.Time
	looks int
}

// exchQuiet: the exchange didn't answer the last request.
type exchQuiet struct {
	mu   sync.Mutex
	next time.Time
}

// ListExchanges makes the wallet use every exchange the chains program at
// chains lists. site is the server they are all on, "" for programs on this
// computer. Call it before Load.
func (w *Wallet) ListExchanges(chains, site string) {
	w.List.Ask, w.List.site = door.AskExchanges(chains), site
}

// First is the wallet at the first exchange.
func (w *Wallet) First() *Wallet {
	if w.main != nil {
		return w.main
	}
	return w
}

// allHeld is the wallet at every exchange, the first one first (w.mu held).
func (w *Wallet) allHeld() []*Wallet {
	f := w.First()
	return append([]*Wallet{f}, f.others...)
}

// Everywhere is allHeld without the lock held.
func (w *Wallet) Everywhere() []*Wallet {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.allHeld()
}

// ExchangeAt is the wallet at the exchange the page calls key; nil if there's none.
func (w *Wallet) ExchangeAt(key string) *Wallet {
	for _, e := range w.Everywhere() {
		if e.Key == key {
			return e
		}
	}
	return nil
}

// URL is the exchange's address.
func (w *Wallet) URL() string {
	if b := w.moved.Load(); b != nil {
		return *b
	}
	return w.Base
}

// About is what the exchange calls itself; the Name is never empty.
func (w *Wallet) About() talk.AboutResp {
	a := talk.AboutResp{}
	if p := w.exch.Load(); p != nil {
		a = *p
	}
	if a.Name == "" {
		a.Name = "The exchange"
	}
	return a
}

// ------------------------------------------------------------------ finding them

// accountAt gives the keys behind the wallet's account name and its requests at
// another exchange. They follow from its key at the first one, so a wallet
// opened from a copy that was made before it used that exchange has the same
// account there (wallet/catchup.go).
func accountAt(key *btcec.PrivateKey, exchange string) (id, ak *btcec.PrivateKey) {
	if exchange == "" {
		id, _ = btcec.NewPrivateKey()
		ak, _ = btcec.NewPrivateKey()
		return
	}
	of := func(what string) *btcec.PrivateKey {
		k, _ := btcec.PrivKeyFromBytes(basics.MacOf(key.Serialize(), fmt.Sprintf("castlekeep-account-at-1/%s/%s", what, exchange)))
		return k
	}
	return of("name"), of("requests")
}

// addExchange gives the wallet a place at another exchange (w.mu held; w is
// the first). The coins are the same; the rest is new, or filled in by Load.
func (w *Wallet) addExchange(at string, a talk.AboutResp) *Wallet {
	id, ak := accountAt(w.AcctKey, a.ID)
	last := 0
	for _, o := range w.others {
		if n, err := strconv.Atoi(strings.TrimPrefix(o.Key, "x")); err == nil {
			last = max(last, n)
		}
	}
	o := &Wallet{Mu: w.Mu, main: w, Key: fmt.Sprintf("x%d", last+1), at: at, Name: w.Name, WT: w.WT, AcctKey: ak,
		Account: fmt.Sprintf("%x", basics.Xonly(id))[:16], Chains: map[string]*wChain{}, EVM: map[string]*WEth{}}
	o.Reads.more = o.forgetNodes
	if w.Name != "" {
		o.Account = w.Name + "-" + o.Account[:8]
	}
	o.exch.Store(&a)
	o.movedTo(w.List.site, at)
	for id, wc := range w.Chains {
		o.Chains[id] = &wChain{Purse: wc.Purse, Seek: Seek{Seeking: true}} // the wallet may have used it before (accountAt)
	}
	for id, we := range w.EVM {
		o.EVM[id] = &WEth{evmPurse: we.evmPurse, Seek: Seek{Seeking: true}}
	}
	if w.Tower != "" {
		o.useTower(w.Tower)
	}
	for _, m := range w.More {
		o.More = append(o.More, &wMore{URL: m.URL, Token: newTowerToken(), here: m.here})
	}
	w.others = append(w.others, o)
	for _, e := range w.allHeld() {
		e.many.Store(true)
	}
	return o
}

// movedTo sets the exchange's address: at is one, or a path on the server.
func (w *Wallet) movedTo(site, at string) {
	w.at = at
	to := at
	if strings.HasPrefix(at, "/") {
		to = site + at
	}
	w.moved.Store(&to)
}

// FindExchanges asks for the list and takes in what's new on it.
func (w *Wallet) FindExchanges() error {
	f := w.First()
	l := &f.List
	if l.Ask == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next = time.Now().Add(exchangesEvery)
	if l.looks++; l.looks <= 6 {
		l.next = time.Now().Add(exchangesEvery / 6) // they may all be starting
	}
	entries, err := l.Ask()
	if err != nil {
		return err
	}
	// Who the first one is, so it isn't taken in twice.
	var me talk.AboutResp
	if door.CallAs("the exchange", AboutClient, f.Base, talk.AboutPath, talk.Empty{}, &me) == nil && me.ID != "" {
		f.exch.Store(&me)
	}
	for _, e := range entries {
		at := e.URL
		if l.site != "" {
			at = e.Path
		}
		if at == "" || e.ID == "" || e.ID == f.About().ID || at == f.Base || l.site+at == f.Base {
			continue
		}
		f.Mu.Lock()
		var o *Wallet
		for _, k := range f.others {
			if k.About().ID == e.ID || o == nil && k.at == at {
				o = k
			}
		}
		full := len(f.others)+1 >= exchangesMost
		f.Mu.Unlock()
		if o == nil && full {
			continue
		}
		// It has to say the same itself. (One that was started afresh at the
		// same address is a new exchange that doesn't know this wallet yet.)
		var a talk.AboutResp
		to := at
		if l.site != "" {
			to = l.site + at
		}
		if door.CallAs("the exchange", AboutClient, to, talk.AboutPath, talk.Empty{}, &a) != nil || a.ID != e.ID || !basics.ValidName(a.Name) {
			continue
		}
		f.Mu.Lock()
		if o == nil {
			f.addExchange(at, a)
		} else {
			o.exch.Store(&a)
			o.movedTo(l.site, at)
		}
		f.Keep()
		f.Mu.Unlock()
	}
	return nil
}

// lookForExchanges is FindExchanges when it's time for it.
func (w *Wallet) lookForExchanges() {
	f := w.First()
	if f.List.Ask == nil || !f.List.mu.TryLock() {
		return
	}
	due := time.Now().After(f.List.next)
	f.List.mu.Unlock()
	if due {
		f.FindExchanges()
	}
}

// ------------------------------------------------------------------ one that doesn't answer

// quietErr is why nothing is asked of an exchange that didn't answer the last
// time. Only with several exchanges: a request that waits holds up the others,
// since they share the wallet's lock.
func (w *Wallet) quietErr() error {
	if !w.many.Load() || w.Quiet.Load() == nil {
		return nil
	}
	return basics.Unanswered(basics.UserErr("Couldn't reach the exchange: %s isn't answering. Your wallet tries again every few seconds.", w.About().Name))
}

// heard notes whether an answer came.
func (w *Wallet) heard(err error) {
	if !w.many.Load() || !basics.Unreachable(err) {
		return
	}
	if w.Quiet.CompareAndSwap(nil, &exchQuiet{next: time.Now().Add(KnockEvery)}) {
		w.Reads.forget() // so that the page doesn't go on as if it were there
	}
}

// Knock asks a quiet exchange whether it's back, at most every KnockEvery
// unless now is set. Not with w.mu held.
func (w *Wallet) Knock(now bool) {
	q := w.Quiet.Load()
	if q == nil || !q.mu.TryLock() {
		return // it answers, or somebody is asking
	}
	defer q.mu.Unlock()
	if !now && time.Now().Before(q.next) {
		return
	}
	var a talk.AboutResp
	err := door.CallAs("the exchange", AboutClient, w.URL(), talk.AboutPath, talk.Empty{}, &a)
	if !basics.Unreachable(err) {
		w.Quiet.Store(nil)
		return
	}
	q.next = time.Now().Add(KnockEvery)
}

// ------------------------------------------------------------------ all of them together

// SeeCash asks for the cash at this exchange. Without an answer it's what was
// there the last time; ok is false if that isn't known either.
func (w *Wallet) SeeCash() (cents int64, up, ok bool) {
	var cr talk.CashResp
	up = w.Look("/v1/cashbalance", talk.CashReq{Account: w.Account}, &cr) == nil
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if up {
		c := cr.CashCents
		w.cashSeen = &c
	}
	if w.cashSeen == nil {
		return 0, up, false
	}
	return *w.cashSeen, up, true
}

// anyOpen says whether the wallet has an open vault for this coin at any
// exchange; pq asks for a quantum-resistant one (w.mu held).
func (w *Wallet) anyOpen(chain string, pq bool) bool {
	for _, e := range w.allHeld() {
		if wc := e.Chains[chain]; wc != nil && !pq && wc.Vault != nil && wc.Vault.Closed == "" {
			return true
		}
		if we := e.EVM[chain]; we != nil && we.Vault != nil && we.Vault.Closed == "" && (!pq || we.Vault.PQ != nil) {
			return true
		}
	}
	return false
}

// watchtowerOn turns the wallet's own watchtower on or off, at every exchange.
func (w *Wallet) watchtowerOn(on bool) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for _, e := range w.allHeld() {
		e.WT = on
	}
}

// downText says, for the page, why the exchange didn't answer.
func (w *Wallet) downText(err error) string {
	if w.many.Load() && basics.Unreachable(err) {
		return w.About().Name + " isn't answering (" + w.URL() + ")."
	}
	return exchDown(err, w.URL())
}

// AccountAt is the whole account as the page of this exchange shows it: the
// coins in the wallet, and the vaults and cash here and at the other exchanges.
func (w *Wallet) AccountAt(engines []talk.Engine) talk.AccountView {
	all := w.Everywhere()
	type answer struct {
		cash   int64
		up, ok bool
	}
	got := make([]answer, len(all))
	var asks []func()
	for i, e := range all {
		i, e := i, e
		asks = append(asks, func() { got[i].cash, got[i].up, got[i].ok = e.SeeCash() })
	}
	basics.AllAtOnce(asks)
	a := talk.NewAccount()
	here := answer{}
	for i, e := range all {
		if e == w {
			here = got[i]
		}
	}
	a.Set(here.cash)
	v := talk.ShowAccount(a, engines)
	v.Old = v.Old || !here.ok
	for i, e := range all {
		if e == w {
			continue
		}
		w.Mu.Lock()
		o := talk.ElsewhereView{Key: e.Key, Name: e.About().Name, CashCents: got[i].cash, Down: !got[i].up, Vaults: e.InVaults()}
		w.Mu.Unlock()
		v.Old = v.Old || !got[i].ok
		v.TotalCents += o.CashCents
		for n := range v.Holdings {
			h := &v.Holdings[n]
			if sats := o.Vaults[h.Chain]; sats > 0 {
				h.ElseSats += sats
				v.TotalCents -= h.ValueCents
				h.ValueCents = basics.OrderCost(h.WalletSats+h.VaultSats+h.ElseSats, h.Price)
				v.TotalCents += h.ValueCents
			}
		}
		v.Elsewhere = append(v.Elsewhere, o)
	}
	return v
}

// tickExchanges lets every exchange's watchtower look now (after mining a
// block on a private test chain).
func (w *Wallet) tickExchanges() {
	for _, e := range w.Everywhere() {
		if e.quietErr() == nil {
			e.heard(door.Call(e.URL(), "/v1/tick", talk.Empty{}, nil))
		}
	}
}

// ------------------------------------------------------------------ comparing them

// ExchOffer is one exchange for the page: what an amount costs or brings in
// there, and what the wallet has there.
type ExchOffer struct {
	Key, Name string
	URL       string
	Down      string `json:",omitempty"` // why it can't be asked
	Price     int64  // now
	Cash      *int64 `json:",omitempty"`
	Vault     string // "" (none), "open", or "busy" (being set up, unfinished or closing)
	User      int64  // the vault's split
	Exch      int64
	Hold      int64 `json:",omitempty"` // what orders there set aside of User

	// For the amount asked about.
	Can    bool
	Why    string `json:",omitempty"` // why not
	Total  int64  // cents: what buying costs in all, or what selling brings in
	Fee    int64  // in the coin: for adding the exchange's coins; its value is in Total
	Rate   int64  `json:",omitempty"` // its fee on the trade, hundredths of a percent; it's in Total
	Charge int64  `json:",omitempty"` // that in cents
	Blocks int    // how many blocks it waits for
	Best   bool
	Worse  int64 // cents worse than the best one
}

// ExchangesView is the page's /api/exchanges.
type ExchangesView struct {
	Picked      string // the exchange the page shows
	Auto        bool   // pick the best price
	Chain, Side string
	Sats        int64
	List        []ExchOffer
	Error       string `json:",omitempty"`
}

// Offer is what trading sats of chain comes to here; with "usd", paid from the
// dollar vault here (wallet/dollars.go).
func (w *Wallet) Offer(chain, side string, sats int64, with string) ExchOffer {
	o := ExchOffer{Key: w.Key, Name: w.About().Name, URL: w.URL()}
	var info talk.InfoResp
	if err := w.Look("/v1/info", talk.InfoReq{Chain: chain}, &info); err != nil {
		o.Down = w.downText(err)
	}
	o.Price = info.Price
	if cents, _, ok := w.SeeCash(); ok {
		o.Cash = &cents
	}
	w.Mu.Lock()
	b := w.buyLook(chain)
	t := w.tickerOf(chain)
	w.Mu.Unlock()
	o.User, o.Exch, o.Hold = b.user, b.exch, b.hold.Sell
	switch {
	case b.Open && b.why == "" && !b.block && !b.unfinished && b.leaving == "" && b.fault == "":
		o.Vault = "open"
	case b.Open || b.closing:
		o.Vault = "busy"
	}
	if o.Down != "" {
		o.Why = o.Down
		return o
	}
	if sats <= 0 {
		return o
	}
	if side == "buy" {
		q, err := w.BuyQuote(BuyReq{Chain: chain, Sats: sats, With: with})
		o.Fee, o.Blocks = q.Fee, q.Blocks
		if q.Price > 0 {
			o.Price = q.Price
			o.Rate, o.Charge = q.Rate, q.TradeFee
			o.Total = q.Cost + basics.OrderCost(q.Fee, q.Price) + q.TradeFee
		}
		if o.Can = err == nil; !o.Can {
			o.Why = err.Error()
		}
		return o
	}
	rate, err := feeRateOf(info, false)
	if basics.IsUSD(chain) {
		rate, err = 0, nil
	}
	o.Rate, o.Charge, o.Total = rate, rules.FeeOf(basics.OrderCost(sats, info.Price), rate), rules.WithFee(false, basics.OrderCost(sats, info.Price), rate)
	switch {
	case err != nil:
		o.Why = err.Error()
	case info.Price <= 0:
		o.Why = "It has no price for this coin yet."
	case info.Mode == "offline":
		o.Why = "It isn't accepting orders."
	case b.fault != "":
		o.Why = "Not trading: " + basics.Dot(b.fault)
	case b.leaving != "":
		o.Why = "Your vault there is closing: " + b.leaving + "."
	case b.unfinished:
		o.Why = "Your last step there isn't finished yet."
	case b.Open && (b.why != "" || b.block):
		o.Why = "Your vault there isn't ready yet."
	case !b.Open:
		o.Why = "You have no vault there. Lock " + t + " there first to sell it."
	case b.user < sats:
		o.Why = fmt.Sprintf("Your vault there holds %s.", basics.FmtCoin(b.user, t))
	case b.user-b.hold.Sell < sats:
		o.Why = fmt.Sprintf("Your vault there has %s free to sell: your orders in its order book set the rest aside.", basics.FmtCoin(max(0, b.user-b.hold.Sell), t))
	default:
		o.Can = true
	}
	return o
}

// Offers asks every exchange and marks the best: the lowest cost or the
// highest proceeds among those where it can be done, else among them all.
func (w *Wallet) Offers(chain, side string, sats int64, with string) []ExchOffer {
	all := w.Everywhere()
	out := make([]ExchOffer, len(all))
	var asks []func()
	for i, e := range all {
		i, e := i, e
		asks = append(asks, func() { out[i] = e.Offer(chain, side, sats, with) })
	}
	basics.AllAtOnce(asks)
	if sats <= 0 {
		return out
	}
	best := -1
	better := func(a, b ExchOffer) bool {
		if a.Can != b.Can {
			return a.Can
		}
		if side == "buy" {
			return a.Total < b.Total
		}
		return a.Total > b.Total
	}
	for i, o := range out {
		if o.Down == "" && o.Total > 0 && (best < 0 || better(o, out[best])) {
			best = i
		}
	}
	if best < 0 {
		return out
	}
	out[best].Best = true
	for i := range out {
		if o := &out[i]; i != best && o.Down == "" && o.Total > 0 {
			if o.Worse = o.Total - out[best].Total; side != "buy" {
				o.Worse = -o.Worse
			}
		}
	}
	return out
}

// ExchangesReq is a POST to /api/exchanges: which one the page shows ("pick"),
// and whether to pick the best price ("auto").
type ExchangesReq struct {
	Op, Key string
	On      bool
}

func ExchangesAPI(w *Wallet) http.HandlerFunc {
	f := w.First()
	return func(rw http.ResponseWriter, r *http.Request) {
		var v ExchangesView
		if r.Method == http.MethodPost {
			var req ExchangesReq
			if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10)).Decode(&req); err != nil {
				v.Error = "Bad request."
			}
			switch {
			case req.Op == "pick" && f.ExchangeAt(req.Key) != nil:
				f.Mu.Lock()
				f.Picked, f.AutoBest = req.Key, req.On // On: the page picked it, for its price; picking one by hand ends that
				f.Keep()
				f.Mu.Unlock()
			case req.Op == "auto":
				f.Mu.Lock()
				f.AutoBest = req.On
				f.Keep()
				f.Mu.Unlock()
			case v.Error == "":
				v.Error = "Unknown exchange."
			}
		}
		q := r.URL.Query()
		v.Chain, v.Side = q.Get("chain"), q.Get("side")
		v.Sats, _ = strconv.ParseInt(q.Get("sats"), 10, 64)
		if nodes.ChainOrder(v.Chain) == 100 || !f.runs(v.Chain) {
			v.Chain, v.Sats = "", 0
		}
		if v.Side != "buy" {
			v.Side = "sell"
		}
		with := q.Get("with")
		if !basics.IsUSD(with) || basics.IsUSD(v.Chain) || !f.runs(with) {
			with = ""
		}
		if v.Chain != "" {
			v.List = f.Offers(v.Chain, v.Side, v.Sats, with)
		} else {
			for _, e := range f.Everywhere() {
				v.List = append(v.List, ExchOffer{Key: e.Key, Name: e.About().Name, URL: e.URL()})
			}
		}
		f.Mu.Lock()
		v.Auto, v.Picked = f.AutoBest, f.Picked
		f.Mu.Unlock()
		if v.Picked == "" {
			v.Picked = MainKey
		}
		door.WriteJSON(rw, v)
	}
}

// runs says whether the wallet has this coin.
func (w *Wallet) runs(chain string) bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.Chains[chain] != nil || w.EVM[chain] != nil
}
