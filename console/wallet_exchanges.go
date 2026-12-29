package main

// One wallet, several exchanges (separate programs + browser wallet).
//
// The coins in the wallet are the same everywhere: one purse per coin (wallet.go,
// vault_eth.go). For each exchange there is a Wallet of its own around it, with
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
// The chains program says which exchanges there are (exchange_list.go). The
// page asks each one what an amount costs there (Offers) and can pick the best.
//
// Test networks only. Not audited.

import (
	http "castlekeep-console/nethttp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

const mainKey = "main"

var (
	exchangesEvery = time.Minute     // how often the wallet asks for the list
	knockEvery     = 3 * time.Second // and whether a quiet exchange is back
	exchangesMost  = 8               // exchanges one wallet uses
	aboutClient    = &http.Client{Timeout: 5 * time.Second}
	manyClient     = &http.Client{Timeout: 15 * time.Second} // with several exchanges: one that hangs holds up the others for so long, once
)

// exchangeList is what the first wallet needs to find the others.
type exchangeList struct {
	mu    sync.Mutex // one look at a time
	ask   func() ([]ExchangeEntry, error)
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
	w.list.ask, w.list.site = askExchanges(chains), site
}

// first is the wallet at the first exchange.
func (w *Wallet) first() *Wallet {
	if w.main != nil {
		return w.main
	}
	return w
}

// allHeld is the wallet at every exchange, the first one first (w.mu held).
func (w *Wallet) allHeld() []*Wallet {
	f := w.first()
	return append([]*Wallet{f}, f.others...)
}

// everywhere is allHeld without the lock held.
func (w *Wallet) everywhere() []*Wallet {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.allHeld()
}

// exchangeAt is the wallet at the exchange the page calls key; nil if there's none.
func (w *Wallet) exchangeAt(key string) *Wallet {
	for _, e := range w.everywhere() {
		if e.key == key {
			return e
		}
	}
	return nil
}

// url is the exchange's address.
func (w *Wallet) url() string {
	if b := w.moved.Load(); b != nil {
		return *b
	}
	return w.base
}

// about is what the exchange calls itself; the Name is never empty.
func (w *Wallet) about() AboutResp {
	a := AboutResp{}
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
// account there (wallet_catchup.go).
func accountAt(key *btcec.PrivateKey, exchange string) (id, ak *btcec.PrivateKey) {
	if exchange == "" {
		id, _ = btcec.NewPrivateKey()
		ak, _ = btcec.NewPrivateKey()
		return
	}
	of := func(what string) *btcec.PrivateKey {
		m := hmac.New(sha256.New, key.Serialize())
		fmt.Fprintf(m, "castlekeep-account-at-1/%s/%s", what, exchange)
		k, _ := btcec.PrivKeyFromBytes(m.Sum(nil))
		return k
	}
	return of("name"), of("requests")
}

// addExchange gives the wallet a place at another exchange (w.mu held; w is
// the first). The coins are the same; the rest is new, or filled in by Load.
func (w *Wallet) addExchange(at string, a AboutResp) *Wallet {
	id, ak := accountAt(w.acctKey, a.ID)
	last := 0
	for _, o := range w.others {
		if n, err := strconv.Atoi(strings.TrimPrefix(o.key, "x")); err == nil {
			last = max(last, n)
		}
	}
	o := &Wallet{mu: w.mu, main: w, key: fmt.Sprintf("x%d", last+1), at: at, Name: w.Name, WT: w.WT, acctKey: ak,
		Account: fmt.Sprintf("%x", xonly(id))[:16], chains: map[string]*wChain{}, evm: map[string]*wEth{}}
	o.reads.more = o.forgetNodes
	if w.Name != "" {
		o.Account = w.Name + "-" + o.Account[:8]
	}
	o.exch.Store(&a)
	o.movedTo(w.list.site, at)
	for id, wc := range w.chains {
		o.chains[id] = &wChain{purse: wc.purse, seek: seek{seeking: true}} // the wallet may have used it before (accountAt)
	}
	for id, we := range w.evm {
		o.evm[id] = &wEth{evmPurse: we.evmPurse, seek: seek{seeking: true}}
	}
	if w.tower != "" {
		o.useTower(w.tower)
	}
	for _, m := range w.more {
		o.more = append(o.more, &wMore{URL: m.URL, Token: newTowerToken(), here: m.here})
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
	f := w.first()
	l := &f.list
	if l.ask == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next = time.Now().Add(exchangesEvery)
	if l.looks++; l.looks <= 6 {
		l.next = time.Now().Add(exchangesEvery / 6) // they may all be starting
	}
	entries, err := l.ask()
	if err != nil {
		return err
	}
	// Who the first one is, so it isn't taken in twice.
	var me AboutResp
	if callAs("the exchange", aboutClient, f.base, aboutPath, empty{}, &me) == nil && me.ID != "" {
		f.exch.Store(&me)
	}
	for _, e := range entries {
		at := e.URL
		if l.site != "" {
			at = e.Path
		}
		if at == "" || e.ID == "" || e.ID == f.about().ID || at == f.base || l.site+at == f.base {
			continue
		}
		f.mu.Lock()
		var o *Wallet
		for _, k := range f.others {
			if k.about().ID == e.ID || o == nil && k.at == at {
				o = k
			}
		}
		full := len(f.others)+1 >= exchangesMost
		f.mu.Unlock()
		if o == nil && full {
			continue
		}
		// It has to say the same itself. (One that was started afresh at the
		// same address is a new exchange that doesn't know this wallet yet.)
		var a AboutResp
		to := at
		if l.site != "" {
			to = l.site + at
		}
		if callAs("the exchange", aboutClient, to, aboutPath, empty{}, &a) != nil || a.ID != e.ID || !validName(a.Name) {
			continue
		}
		f.mu.Lock()
		if o == nil {
			f.addExchange(at, a)
		} else {
			o.exch.Store(&a)
			o.movedTo(l.site, at)
		}
		f.save()
		f.mu.Unlock()
	}
	return nil
}

// lookForExchanges is FindExchanges when it's time for it.
func (w *Wallet) lookForExchanges() {
	f := w.first()
	if f.list.ask == nil || !f.list.mu.TryLock() {
		return
	}
	due := time.Now().After(f.list.next)
	f.list.mu.Unlock()
	if due {
		f.FindExchanges()
	}
}

// ------------------------------------------------------------------ one that doesn't answer

// quietErr is why nothing is asked of an exchange that didn't answer the last
// time. Only with several exchanges: a request that waits holds up the others,
// since they share the wallet's lock.
func (w *Wallet) quietErr() error {
	if !w.many.Load() || w.quiet.Load() == nil {
		return nil
	}
	return lostErr{userErr("Couldn't reach the exchange: %s isn't answering. Your wallet tries again every few seconds.", w.about().Name)}
}

// heard notes whether an answer came.
func (w *Wallet) heard(err error) {
	if !w.many.Load() || !unreachable(err) {
		return
	}
	if w.quiet.CompareAndSwap(nil, &exchQuiet{next: time.Now().Add(knockEvery)}) {
		w.reads.forget() // so that the page doesn't go on as if it were there
	}
}

// unreachable: nobody was there, or only the web server in front of it.
func unreachable(err error) bool {
	var l lostErr
	var s saidErr
	return errors.As(err, &l) && strings.Contains(err.Error(), "Couldn't reach") ||
		errors.As(err, &s) && s.code >= http.StatusBadGateway && s.code <= http.StatusGatewayTimeout
}

// knock asks a quiet exchange whether it's back, at most every knockEvery
// unless now is set. Not with w.mu held.
func (w *Wallet) knock(now bool) {
	q := w.quiet.Load()
	if q == nil || !q.mu.TryLock() {
		return // it answers, or somebody is asking
	}
	defer q.mu.Unlock()
	if !now && time.Now().Before(q.next) {
		return
	}
	var a AboutResp
	err := callAs("the exchange", aboutClient, w.url(), aboutPath, empty{}, &a)
	if !unreachable(err) {
		w.quiet.Store(nil)
		return
	}
	q.next = time.Now().Add(knockEvery)
}

// ------------------------------------------------------------------ all of them together

// seeCash asks for the cash at this exchange. Without an answer it's what was
// there the last time; ok is false if that isn't known either.
func (w *Wallet) seeCash() (cents int64, up, ok bool) {
	var cr CashResp
	up = w.look("/v1/cashbalance", CashReq{w.Account}, &cr) == nil
	w.mu.Lock()
	defer w.mu.Unlock()
	if up {
		c := cr.CashCents
		w.cashSeen = &c
	}
	if w.cashSeen == nil {
		return 0, up, false
	}
	return *w.cashSeen, up, true
}

// inVaults is the wallet's side of its open vaults at this exchange (w.mu held).
func (w *Wallet) inVaults() map[string]int64 {
	out := map[string]int64{}
	for id, wc := range w.chains {
		if v := wc.vault; v != nil && v.closed == "" {
			out[id] = v.latest().UserSats
		}
	}
	for id, we := range w.evm {
		v := we.vault
		if v == nil || v.closed != "" {
			continue
		}
		if len(v.states) > 0 {
			out[id] = v.latest().UserSats
		} else if we.holds(v) {
			if cv, err := we.cv(v).readVaultID(v.id); err == nil {
				out[id] = cv.amount
			}
		}
	}
	return out
}

// anyOpen says whether the wallet has an open vault for this coin at any
// exchange; pq asks for a quantum-resistant one (w.mu held).
func (w *Wallet) anyOpen(chain string, pq bool) bool {
	for _, e := range w.allHeld() {
		if wc := e.chains[chain]; wc != nil && !pq && wc.vault != nil && wc.vault.closed == "" {
			return true
		}
		if we := e.evm[chain]; we != nil && we.vault != nil && we.vault.closed == "" && (!pq || we.vault.pq != nil) {
			return true
		}
	}
	return false
}

// watchtowerOn turns the wallet's own watchtower on or off, at every exchange.
func (w *Wallet) watchtowerOn(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.allHeld() {
		e.WT = on
	}
}

// downText says, for the page, why the exchange didn't answer.
func (w *Wallet) downText(err error) string {
	if w.many.Load() && unreachable(err) {
		return w.about().Name + " isn't answering (" + w.url() + ")."
	}
	return exchDown(err, w.url())
}

// ElsewhereView is what the account holds at another exchange than the one shown.
type ElsewhereView struct {
	Key       string           `json:"key"`
	Name      string           `json:"name"`
	CashCents int64            `json:"cashCents"`
	Vaults    map[string]int64 `json:"vaults,omitempty"`
	Down      bool             `json:"down,omitempty"`
}

// accountAt is the whole account as the page of this exchange shows it: the
// coins in the wallet, and the vaults and cash here and at the other exchanges.
func (w *Wallet) accountAt(engines []Engine) AccountView {
	all := w.everywhere()
	type answer struct {
		cash   int64
		up, ok bool
	}
	got := make([]answer, len(all))
	var asks []func()
	for i, e := range all {
		i, e := i, e
		asks = append(asks, func() { got[i].cash, got[i].up, got[i].ok = e.seeCash() })
	}
	allAtOnce(asks)
	a := NewAccount()
	here := answer{}
	for i, e := range all {
		if e == w {
			here = got[i]
		}
	}
	a.set(here.cash)
	v := accountView(a, engines)
	v.old = v.old || !here.ok
	for i, e := range all {
		if e == w {
			continue
		}
		w.mu.Lock()
		o := ElsewhereView{Key: e.key, Name: e.about().Name, CashCents: got[i].cash, Down: !got[i].up, Vaults: e.inVaults()}
		w.mu.Unlock()
		v.old = v.old || !got[i].ok
		v.TotalCents += o.CashCents
		for n := range v.Holdings {
			h := &v.Holdings[n]
			if sats := o.Vaults[h.Chain]; sats > 0 {
				h.ElseSats += sats
				v.TotalCents -= h.ValueCents
				h.ValueCents = orderCost(h.WalletSats+h.VaultSats+h.ElseSats, h.Price)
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
	for _, e := range w.everywhere() {
		if e.quietErr() == nil {
			e.heard(call(e.url(), "/v1/tick", empty{}, nil))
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

// offer is what trading sats of chain comes to here; with "usd", paid from the
// dollar vault here (vault_dollars.go).
func (w *Wallet) offer(chain, side string, sats int64, with string) ExchOffer {
	o := ExchOffer{Key: w.key, Name: w.about().Name, URL: w.url()}
	var info InfoResp
	if err := w.look("/v1/info", InfoReq{chain}, &info); err != nil {
		o.Down = w.downText(err)
	}
	o.Price = info.Price
	if cents, _, ok := w.seeCash(); ok {
		o.Cash = &cents
	}
	w.mu.Lock()
	b := w.buyLook(chain)
	t := w.tickerOf(chain)
	w.mu.Unlock()
	o.User, o.Exch, o.Hold = b.user, b.exch, b.hold.Sell
	switch {
	case b.open && b.why == "" && !b.block && !b.unfinished && b.leaving == "" && b.fault == "":
		o.Vault = "open"
	case b.open || b.closing:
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
			o.Total = q.Cost + orderCost(q.Fee, q.Price) + q.TradeFee
		}
		if o.Can = err == nil; !o.Can {
			o.Why = err.Error()
		}
		return o
	}
	rate, err := info.rate(false)
	if isUSD(chain) {
		rate, err = 0, nil
	}
	o.Rate, o.Charge, o.Total = rate, feeOf(orderCost(sats, info.Price), rate), withFee(false, orderCost(sats, info.Price), rate)
	switch {
	case err != nil:
		o.Why = err.Error()
	case info.Price <= 0:
		o.Why = "It has no price for this coin yet."
	case info.Mode == "offline":
		o.Why = "It isn't accepting orders."
	case b.fault != "":
		o.Why = "Not trading: " + dot(b.fault)
	case b.leaving != "":
		o.Why = "Your vault there is closing: " + b.leaving + "."
	case b.unfinished:
		o.Why = "Your last step there isn't finished yet."
	case b.open && (b.why != "" || b.block):
		o.Why = "Your vault there isn't ready yet."
	case !b.open:
		o.Why = "You have no vault there. Lock " + t + " there first to sell it."
	case b.user < sats:
		o.Why = fmt.Sprintf("Your vault there holds %s.", fmtCoin(b.user, t))
	case b.user-b.hold.Sell < sats:
		o.Why = fmt.Sprintf("Your vault there has %s free to sell: your orders in its order book set the rest aside.", fmtCoin(max(0, b.user-b.hold.Sell), t))
	default:
		o.Can = true
	}
	return o
}

// Offers asks every exchange and marks the best: the lowest cost or the
// highest proceeds among those where it can be done, else among them all.
func (w *Wallet) Offers(chain, side string, sats int64, with string) []ExchOffer {
	all := w.everywhere()
	out := make([]ExchOffer, len(all))
	var asks []func()
	for i, e := range all {
		i, e := i, e
		asks = append(asks, func() { out[i] = e.offer(chain, side, sats, with) })
	}
	allAtOnce(asks)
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

// exchangesReq is a POST to /api/exchanges: which one the page shows ("pick"),
// and whether to pick the best price ("auto").
type exchangesReq struct {
	Op, Key string
	On      bool
}

func exchangesAPI(w *Wallet) http.HandlerFunc {
	f := w.first()
	return func(rw http.ResponseWriter, r *http.Request) {
		var v ExchangesView
		if r.Method == http.MethodPost {
			var req exchangesReq
			if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10)).Decode(&req); err != nil {
				v.Error = "Bad request."
			}
			switch {
			case req.Op == "pick" && f.exchangeAt(req.Key) != nil:
				f.mu.Lock()
				f.picked, f.autoBest = req.Key, req.On // On: the page picked it, for its price; picking one by hand ends that
				f.save()
				f.mu.Unlock()
			case req.Op == "auto":
				f.mu.Lock()
				f.autoBest = req.On
				f.save()
				f.mu.Unlock()
			case v.Error == "":
				v.Error = "Unknown exchange."
			}
		}
		q := r.URL.Query()
		v.Chain, v.Side = q.Get("chain"), q.Get("side")
		v.Sats, _ = strconv.ParseInt(q.Get("sats"), 10, 64)
		if chainOrder(v.Chain) == 100 || !f.runs(v.Chain) {
			v.Chain, v.Sats = "", 0
		}
		if v.Side != "buy" {
			v.Side = "sell"
		}
		with := q.Get("with")
		if !isUSD(with) || isUSD(v.Chain) || !f.runs(with) {
			with = ""
		}
		if v.Chain != "" {
			v.List = f.Offers(v.Chain, v.Side, v.Sats, with)
		} else {
			for _, e := range f.everywhere() {
				v.List = append(v.List, ExchOffer{Key: e.key, Name: e.about().Name, URL: e.url()})
			}
		}
		f.mu.Lock()
		v.Auto, v.Picked = f.autoBest, f.picked
		f.mu.Unlock()
		if v.Picked == "" {
			v.Picked = mainKey
		}
		writeJSON(rw, v)
	}
}

// runs says whether the wallet has this coin.
func (w *Wallet) runs(chain string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.chains[chain] != nil || w.evm[chain] != nil
}

// ------------------------------------------------------------------ the page

// exchangePages serves the page's API for each exchange: the one named by ex
// in the address, or the first.
type exchangePages struct {
	w       *Wallet
	engines []Engine
	mu      sync.Mutex
	pages   map[string]http.Handler
}

func (p *exchangePages) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("ex")
	if key == "" || !strings.HasPrefix(r.URL.Path, "/api/") {
		key = mainKey
	}
	h := p.page(key)
	if h == nil {
		writeJSON(rw, map[string]any{"error": "Your wallet doesn't know that exchange. Reload the page."})
		return
	}
	h.ServeHTTP(rw, r)
}

func (p *exchangePages) page(key string) http.Handler {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h := p.pages[key]; h != nil {
		return h
	}
	w, engines := p.w, p.engines
	if key != mainKey {
		if w = p.w.exchangeAt(key); w == nil {
			return nil
		}
		// The same coins, at another exchange.
		engines = nil
		for _, e := range p.engines {
			switch e := e.(type) {
			case *walletEngine:
				engines = append(engines, &walletEngine{w: w, id: e.id, info: e.info, chains: e.chains})
			case *walletEthEngine:
				engines = append(engines, &walletEthEngine{w: w, id: e.id, info: e.info, chains: e.chains})
			}
		}
	}
	h := pageMux(w, engines)
	p.pages[key] = h
	return h
}
