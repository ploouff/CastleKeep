package main

// "Try to rob it": a page (web/rob.html, at /rob) where a visitor plays the
// exchange and tries to take a user's bitcoin out of a vault.
//
// It isn't a film. The page runs the real programs: the exchange (exchange/exchange.go)
// with the visitor in charge of it and of its keys, the wallet of a user
// called Ann (wallet/wallet.go), and a watchtower (watchtower/watchtower.go). Only the Bitcoin
// chain is a stand-in, in the page's own memory (nodes/btc_practice.go), and it
// checks payments the way a node does. Every try really happens there, and
// what the page says about it is what came of it: who holds what is read off
// the chain. TestRobOnBitcoin makes the same tries on a real node.
//
// One of the tries works: bringing back an old balance while nobody watches.
// That's how it is, so the page shows it.
//
// The coins exist only in the page. Nothing here is a claim that nobody can
// find another way: the code hasn't been audited.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/wire"
)

// What Ann locks, sells to the exchange and buys back. So the vault starts
// with 0.9 for her and 0.1 for the exchange, and there's an old balance that
// was better for the exchange: 0.4.
const (
	robLocked = basics.Unit
	robSold   = 4 * basics.Unit / 10
	robBought = 3 * basics.Unit / 10
	robOwn    = robSold - robBought // the exchange's by right
	robStock  = 10 * basics.Unit    // the exchange's other coins
	robTrade  = basics.Unit / 10    // what Ann sells when the exchange cheats on a trade
)

// RobSplit is who holds what, in units of 1e-8 coin: Ann, the exchange (you),
// and what the exchange has asked for but has to wait for.
type RobSplit struct {
	Ann, You, Wait int64
	Vault          bool // still in the vault, shared as in the newest balance
}

// RobStep is one thing that happened, and how things stood after it.
type RobStep struct {
	Who   string // you, ann, tower, net
	Text  string
	Block int64
	RobSplit
}

// RobTx is a payment of a try, for whoever wants to look at it.
type RobTx struct {
	What, ID, Hex string
	Said          string // the network's own words; "" if it took it
}

// RobResult is what came of a try.
type RobResult struct {
	Move  string
	Took  int64  // more (or less) than the exchange's own share
	Head  string // in a few words
	Why   string
	Quote string `json:",omitempty"` // what Ann's wallet said, in its own words
	Steps []RobStep
	Txs   []RobTx
	Over  bool // the vault is closed: the next try gets a new one
}

// RobView is the vault before a try.
type RobView struct {
	Block int64
	RobSplit
}

// robChain is where a robbery takes place: the practice chain, or in a test a
// real node.
type robChain interface {
	Mine(n int)
	Give(script []byte, sats int64) wire.OutPoint
	Holds(is func(script []byte) bool) int64
	Height() int64
}

// robbery is a vault with Ann on one side and the visitor on the other.
type robbery struct {
	net   robChain
	x     *exchange.Exchange                             // the visitor's
	w     *wallet.Wallet                                 // Ann's
	tower *watchtower.Tower                              // hers too
	gone  bool                                           // the exchange doesn't answer any more
	trick func(talk.StateOffer) (talk.StateOffer, error) // changes the exchange's offer for a trade on its way to Ann

	annHad, youHad int64 // besides what's in the vault
	res            *RobResult
}

// insideOf asks a program in this one, as if over the network.
type insideOf struct {
	h    http.Handler
	gone func() bool
}

func (p insideOf) Do(r *http.Request) (*http.Response, error) {
	if p.gone != nil && p.gone() {
		return nil, errors.New("no answer")
	}
	a := &insideAnswer{h: http.Header{}, code: http.StatusOK}
	p.h.ServeHTTP(a, r)
	return &http.Response{StatusCode: a.code, Status: fmt.Sprint(a.code), Header: a.h, Body: io.NopCloser(&a.body)}, nil
}

type insideAnswer struct {
	h    http.Header
	code int
	body bytes.Buffer
}

func (a *insideAnswer) Header() http.Header         { return a.h }
func (a *insideAnswer) WriteHeader(code int)        { a.code = code }
func (a *insideAnswer) Write(p []byte) (int, error) { return a.body.Write(p) }

// newRobbery has Ann lock a bitcoin at the visitor's exchange, sell some and
// buy most of it back.
func newRobbery() (*robbery, error) {
	node := nodes.NewPracticeBTC(200)
	return newRobberyOn(node, nodes.BTCConfig(""), "practice", func(c *nodes.ChainConn) { c.RPC.Here = node })
}

func newRobberyOn(net robChain, cfg nodes.UTXOConfig, rpc string, use func(*nodes.ChainConn)) (*robbery, error) {
	cfgs, at := map[string]nodes.UTXOConfig{"btc": cfg}, map[string]string{"btc": rpc}
	x, err := exchange.NewExchange(cfgs, at)
	if err != nil {
		return nil, err
	}
	w, err := wallet.NewWallet("http://exchange", cfgs, at)
	if err != nil {
		return nil, err
	}
	t, err := watchtower.NewTower(cfgs, at)
	if err != nil {
		return nil, err
	}
	r := &robbery{net: net, x: x, w: w, tower: t}
	use(x.Chains["btc"].C)
	use(w.Chains["btc"].C)
	use(t.Chains["btc"].C)
	w.ExchHere = insideOf{r.exchange(), func() bool { return r.gone }}
	watching := http.NewServeMux()
	watching.Handle("/v1/tower/update", door.Handle(t.Update))
	watching.Handle("/v1/tower/status", door.Handle(t.Status))
	w.TowerHere = insideOf{h: watching}
	w.UseTower("http://watchtower")

	x.AddCoins("btc", net.Give(x.WalletScript("btc"), robStock), robStock)
	w.AddCoins("btc", net.Give(w.WalletScript("btc"), robLocked+100_000), robLocked+100_000)
	if err := w.Open("btc", robLocked); err != nil {
		return nil, err
	}
	r.block(true, true)
	r.annHad, r.youHad = r.ann(), r.you()
	for _, o := range []struct {
		side string
		sats int64
	}{{"sell", robSold}, {"buy", robBought}} {
		if err := w.Order("btc", o.side, o.sats); err != nil {
			return nil, err
		}
	}
	r.block(true, true)
	return r, nil
}

// exchange is the visitor's exchange as Ann's wallet reaches it. It has the
// parts of Exchange.Handler that her wallet uses here: all of them would make
// every visitor's download half a megabyte bigger.
func (r *robbery) exchange() http.Handler {
	x, h := r.x, http.NewServeMux()
	h.Handle("/v1/open/keys", door.Handle(x.OpenKeys))
	h.Handle("/v1/open/start", door.Handle(x.OpenStart))
	h.Handle("/v1/open/finish", door.Handle(x.OpenFinish))
	h.Handle("/v1/order", door.Handle(x.Order))
	h.Handle("/v1/order/commit", door.Handle(x.Commit))
	h.Handle("/v1/order/drop", door.Handle(x.Drop))
	h.Handle("/v1/info", door.Handle(func(talk.InfoReq) (talk.InfoResp, error) {
		return talk.InfoResp{Price: x.Chains["btc"].Price, Mode: "honest"}, nil
	}))
	h.Handle(talk.FillsPath, door.Handle(func(talk.Empty) (talk.Empty, error) { return talk.Empty{}, nil })) // (no limit orders)
	return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if r.trick == nil || q.URL.Path != "/v1/order" {
			h.ServeHTTP(w, q)
			return
		}
		a := &insideAnswer{h: http.Header{}, code: http.StatusOK}
		h.ServeHTTP(a, q)
		var off talk.StateOffer
		err := json.Unmarshal(a.body.Bytes(), &off)
		if err == nil && a.code == http.StatusOK {
			if off, err = r.trick(off); err == nil {
				a.body.Reset()
				json.NewEncoder(&a.body).Encode(off)
			}
		}
		w.WriteHeader(a.code)
		w.Write(a.body.Bytes())
	})
}

// block mines a block. Then Ann's wallet looks at it, if it's open, and so does
// her watchtower, if it's on.
func (r *robbery) block(wallet, tower bool) {
	r.net.Mine(1)
	if wallet {
		r.w.TickOne()
	}
	if tower {
		r.towerLooks()
	}
}

// towerLooks is Tower.Tick for the one chain here.
func (r *robbery) towerLooks() {
	t := r.tower
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for _, tw := range t.Wallets {
		for _, v := range tw.UTXO {
			if !v.Done {
				t.WatchUTXO(tw, t.Chains["btc"], v)
			}
		}
	}
}

func (r *robbery) vault() (*exchange.XVault, *exchange.XChain) {
	for _, v := range r.x.Vaults {
		return v, r.x.Chains["btc"]
	}
	return nil, nil
}

// ann and you are the coins in blocks that each side can spend by itself.
func (r *robbery) ann() int64 {
	r.w.Mu.Lock()
	defer r.w.Mu.Unlock()
	return r.net.Holds(r.w.Chains["btc"].Ours)
}

func (r *robbery) you() int64 {
	pay := r.x.WalletScript("btc")
	return r.net.Holds(func(s []byte) bool { return bytes.Equal(s, pay) })
}

// split reads off the chain who holds what.
func (r *robbery) split() (s RobSplit) {
	s.Ann, s.You = r.ann()-r.annHad, r.you()-r.youHad
	v, _ := r.vault()
	r.x.Mu.Lock()
	defer r.x.Mu.Unlock()
	g, l := v.Gen(), v.Latest()
	s.Vault = r.net.Holds(func(b []byte) bool {
		return bytes.Equal(b, v.Def.VaultScript(g.Num)) || bytes.Equal(b, v.Def.ExitOutScript(g.Num))
	}) > 0
	if s.Vault {
		s.Ann, s.You = s.Ann+l.UserSats, s.You+l.ExchSats
	}
	s.Wait = r.net.Holds(func(b []byte) bool {
		for _, st := range v.States {
			if bytes.Equal(b, st.R.Pk) {
				return true
			}
		}
		return false
	})
	return s
}

func (r *robbery) view() RobView { return RobView{r.net.Height(), r.split()} }

func (r *robbery) step(who, f string, a ...any) {
	r.res.Steps = append(r.res.Steps, RobStep{Who: who, Text: fmt.Sprintf(f, a...), Block: r.net.Height(), RobSplit: r.split()})
}

// send has the exchange send tx, and notes what the network said.
func (r *robbery) send(what string, tx *wire.MsgTx) error {
	_, xc := r.vault()
	_, err := xc.C.RPC.SendRawTransaction(tx)
	r.note(what, tx, err)
	return err
}

func (r *robbery) note(what string, tx *wire.MsgTx, err error) {
	t := RobTx{What: what, ID: tx.TxHash().String(), Hex: nodes.TxHex(tx)}
	if err != nil {
		t.Said = err.Error()
	}
	r.res.Txs = append(r.res.Txs, t)
}

// The page's robbery: one at a time, with a new vault once the last is closed.
var robNow struct {
	mu sync.Mutex
	r  *robbery
}

// robPage makes a try for the page, or with "" only sees to it that there's a
// vault. It answers what's in the vault before the try too.
func robPage(move string) (out struct {
	Before RobView
	Result *RobResult `json:",omitempty"`
}, err error) {
	robNow.mu.Lock()
	defer robNow.mu.Unlock()
	if robNow.r == nil {
		if robNow.r, err = newRobbery(); err != nil {
			return out, err
		}
	}
	out.Before = robNow.r.view()
	if move == "" {
		return out, nil
	}
	out.Result, err = robNow.r.rob(move)
	if err != nil || out.Result.Over {
		robNow.r = nil
	}
	return out, err
}

// robMoves are the tries, by name.
var robMoves = map[string]func(*robbery) error{
	"take":     (*robbery).take,
	"redirect": (*robbery).redirect,
	"guess":    (*robbery).guess,
	"trade":    (*robbery).cheat,
	"old":      func(r *robbery) error { return r.old(true, true) },
	"asleep":   func(r *robbery) error { return r.old(false, true) },
	"unseen":   func(r *robbery) error { return r.old(false, false) },
	"vanish":   (*robbery).vanish,
}

// rob makes one try.
func (r *robbery) rob(move string) (*RobResult, error) {
	f := robMoves[move]
	if f == nil {
		return nil, basics.UserErr("Unknown try.")
	}
	r.res = &RobResult{Move: move}
	if err := f(r); err != nil {
		return nil, err
	}
	end := r.split()
	r.res.Over, r.res.Took = !end.Vault, end.You-robOwn
	return r.res, nil
}

// take: a payment of the whole vault to the exchange. It has to have two
// signatures, so the exchange signs twice.
func (r *robbery) take() error {
	v, xc := r.vault()
	g := v.Gen()
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&g.VaultOut, nil, nil))
	tx.AddTxOut(wire.NewTxOut(g.VaultAmt-nodes.TxFee, xc.Pay))
	p := v.Def.VaultPath(g)
	mine := p.Sign(tx, v.Key)
	tx.TxIn[0].Witness = p.BothWitness(mine, mine)
	r.step("you", "You write a payment of the whole vault to yourself, and sign it twice: once as you, once as Ann.")
	if r.send("The whole vault, to the exchange", tx) == nil {
		return r.through()
	}
	r.step("net", "Every computer on the network checks both signatures. The second one isn't Ann's, so nobody passes the payment on.")
	r.res.Head, r.res.Why = "Refused by the network", "The vault takes two signatures, and Ann's key has never left her wallet."
	return nil
}

// through ends a try that shouldn't have worked but did.
func (r *robbery) through() error {
	r.block(true, true)
	r.step("net", "The network took it.")
	r.res.Head, r.res.Why = "It went through", "That wasn't supposed to happen. Please report it."
	return nil
}

// redirect: Ann signed an exit request when the vault opened, and the exchange
// has it. It changes where that pays.
func (r *robbery) redirect() error {
	v, xc := r.vault()
	g := v.Gen()
	tx := g.ExitTx.Copy()
	tx.TxOut = []*wire.TxOut{wire.NewTxOut(g.VaultAmt-nodes.TxFee, xc.Pay)}
	p := v.Def.VaultPath(g)
	tx = p.Both(tx, g.ExitSigU, p.Sign(tx, v.Key))
	r.step("you", "You do hold one real signature of Ann's: on the exit request you both signed when the vault opened. You change it to pay you, and sign it again yourself.")
	if r.send("Ann's exit request, changed to pay the exchange", tx) == nil {
		return r.through()
	}
	r.step("net", "Ann's signature was made for the old amounts and addresses. It doesn't fit the changed ones.")
	r.res.Head, r.res.Why = "Refused by the network", "A signature covers one exact payment. Change anything in it, and it's worth nothing."
	return nil
}

// guessFor is how long the exchange guesses.
var guessFor = time.Second

// guess: random keys, in case one is Ann's.
func (r *robbery) guess() error {
	v, _ := r.vault()
	r.step("you", "You make up random keys and check whether one of them is Ann's.")
	start, n := time.Now(), int64(0)
	for time.Since(start) < guessFor {
		for i := 0; i < 100; i++ {
			k, err := btcec.NewPrivateKey()
			if err != nil {
				return err
			}
			if n++; bytes.Equal(basics.Xonly(k), v.Def.User) {
				return errors.New("found it") // (no)
			}
		}
		time.Sleep(time.Millisecond) // (lets the page draw)
	}
	r.step("net", "%s keys later, none of them fits.", thousands(n))
	r.res.Head = fmt.Sprintf("%s keys, no luck", thousands(n))
	r.res.Why = fmt.Sprintf("There are about 10^77 of them. At this speed, trying them all takes 10^%d times as long as the universe has existed.", guessAges(n, time.Since(start)))
	return nil
}

// guessAges is how many ages of the universe it takes to try every key at n in
// so much time, as a power of ten.
func guessAges(n int64, in time.Duration) int {
	keys, _ := new(big.Float).SetInt(btcec.S256().N).Float64()
	const universe = 13.8e9 * 365.25 * 86400
	return int(math.Log10(keys / (float64(max(n, 1)) / in.Seconds()) / universe))
}

func thousands(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// cheat: Ann sells a little, and the exchange writes down everything for
// itself. Its answer is a proper offer, with a good signature.
func (r *robbery) cheat() error {
	v, _ := r.vault()
	tricked := false
	r.trick = func(off talk.StateOffer) (talk.StateOffer, error) {
		r.x.Mu.Lock()
		defer r.x.Mu.Unlock()
		p, g := v.Pend, v.Gen()
		if p == nil {
			return off, errors.New("no offer")
		}
		st, err := v.Def.BuildState(g, p.St.Index, p.St.Gen, p.St.Label, 0, g.VaultAmt, p.St.RHash, p.St.UHash)
		if err != nil {
			return off, err
		}
		st.RSecret, st.ExchSigU = p.St.RSecret, v.Def.StatePath(g).Sign(st.Utx, v.Key)
		p.St, tricked = st, true
		off.UserSats, off.ExchSats, off.ExchSigU = st.UserSats, st.ExchSats, st.ExchSigU
		return off, nil
	}
	defer func() { r.trick = nil }()
	r.step("ann", "Ann wants to sell %s BTC. Her wallet asks you for the new balance to sign.", robAmount(robTrade))
	before := len(r.w.Chains["btc"].Vault.States)
	err := r.w.Order("btc", "sell", robTrade)
	if !tricked {
		return fmt.Errorf("the trick didn't come to anything: %v", err)
	}
	r.step("you", "You answer with one that gives you the whole vault, properly signed, and hope her wallet signs without looking.")
	if err == nil || len(r.w.Chains["btc"].Vault.States) != before {
		return r.through()
	}
	r.step("ann", "Her wallet works out the balance itself, sees that yours is different, and signs nothing.")
	r.res.Head, r.res.Why, r.res.Quote = "Ann's wallet said no", "It checks every number and signature you send before it signs. The trade is off, and her coins stay where they are.", err.Error()
	return nil
}

func robAmount(sats int64) string {
	return fmt.Sprintf("%.2f", float64(sats)/basics.Unit)
}

// old: the exchange leaves the vault with a balance from before Ann bought
// coins back. That balance was signed by both, so the network takes it. wallet:
// Ann's wallet is open; tower: her watchtower is on.
func (r *robbery) old(wallet, tower bool) error {
	v, xc := r.vault()
	g := v.Gen()
	exit := v.Def.SignedExit(g)
	if err := r.send("The exit request", exit); err != nil {
		return err
	}
	r.block(wallet, tower)
	r.step("you", "You ask to leave the vault. Either side may, at any time.")

	// Its own watching code does the rest, set to publish what pays it most.
	xc.Mode = "malicious"
	look := func() { r.x.Mu.Lock(); r.x.Watch(v, xc); r.x.Mu.Unlock() }
	look()
	s := v.Published
	if s == nil || v.PublishedBy != "exchange" {
		return errors.New("the old balance wasn't published")
	}
	sp := v.Def.StatePath(g)
	r.note("The old balance", sp.Both(s.Etx, s.UserSigE, sp.Sign(s.Etx, v.Key)), nil)
	r.block(wallet, tower)
	r.step("you", "You send in the balance from before Ann bought coins back: %s for you, not %s. You both signed it back then, so the network takes it. Your part has to wait %d blocks, about an hour.",
		robAmount(s.ExchSats), robAmount(v.Latest().ExchSats), v.Def.D2)

	sweep := r.w.Chains["btc"].Vault.PenaltySweep(r.w.Chains["btc"].Vault.States[s.Index])
	caught := func() bool { _, ok := xc.C.Seen(sweep.TxHash()); return ok }
	if caught() {
		who, name := "ann", "Ann's wallet"
		if !wallet {
			who, name = "tower", "Ann's watchtower"
		}
		r.note(name+" takes the exchange's part", sweep, nil)
		r.block(wallet, tower)
		r.step(who, "%s sees it in the next block. When you agreed to the newer balance, you gave up the key to this one, so it takes your whole part.", name)
	}
	for i := int64(0); i < v.Def.D2 && v.SweepKind == ""; i++ {
		r.block(wallet, tower)
		look()
	}
	switch v.SweepKind {
	case "penalty":
		r.res.Head = "Caught, and you lost your share"
		r.res.Why = "Bringing back an old balance costs the cheat everything they had in the vault. Even the " + robAmount(robOwn) + " BTC that was yours belongs to Ann now."
		if !wallet {
			r.res.Why = "Ann's computer was off, but her watchtower wasn't. It holds nothing but payments made out to her, ready to send. Even the " + robAmount(robOwn) + " BTC that was yours is hers now."
		}
		return nil
	case "exchange":
		r.note("The exchange takes its part", v.OwnSweep(s), nil)
		r.block(wallet, tower)
		r.step("you", "Nobody looked for a whole hour. You collect %s BTC.", robAmount(s.ExchSats))
		r.res.Head = "You got away with it"
		r.res.Why = "An old balance is only punished if someone is looking. With her wallet closed and no watchtower, nobody was. That's why Castlekeep's wallets use a watchtower, and it's better if somebody other than the exchange runs it."
		return nil
	}
	return fmt.Errorf("the old balance ended as %q", v.SweepKind)
}

// vanish: the exchange stops answering, to keep Ann's coins locked up.
func (r *robbery) vanish() error {
	v, xc := r.vault()
	xc.Mode, r.gone = "offline", true
	r.step("you", "You switch your servers off. Without your signature Ann can't settle, so her coins are stuck, or so you hope.")
	if err := r.w.Exit("btc"); err != nil {
		return err
	}
	g := v.Gen()
	r.note("Ann's exit request", v.Def.SignedExit(g), nil)
	r.block(true, true)
	r.step("ann", "Ann sends the exit request you both signed on the first day. She doesn't need you for that.")
	if err := r.w.Claim("btc"); err == nil {
		return errors.New("Ann could leave without waiting")
	}
	exit, _ := xc.C.Seen(g.ExitTx.TxHash())
	r.net.Mine(int(v.Def.Delay - exit - 1))
	r.w.TickOne()
	r.block(true, true)
	if err := r.w.Claim("btc"); err != nil {
		return err
	}
	r.note("Ann's deposit, back to her", v.Def.SignedRefund(g), nil)
	r.block(true, true)
	r.step("ann", "%d blocks later, about a day, her coins come out with a payment that was signed in advance.", v.Def.Delay)
	r.res.Head = "Ann left without you"
	r.res.Why = "The way out was signed before she put anything in. She gets her whole deposit back, also the " + robAmount(robOwn) + " BTC you had bought from her. The dollars you still owed her for that are gone with you."
	return nil
}
