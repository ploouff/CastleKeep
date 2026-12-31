//go:build !js

package main

// The second Bitcoin hammer: the real programs against a crook. The wallet
// (wallet.go), the exchange (exchange.go) and the watchtower run in memory on
// the practice chain, as on the robbery page (app_rob.go). One of them is
// honest: it does what the program does and nothing else. The other side is a
// crook, who
//
//   - has its own key, and every signature and secret it was ever given;
//   - loses, changes and repeats messages;
//   - finds the blocks too: it picks what goes in, throws out waiting
//     payments that are in its way, and holds the honest side's back for a few
//     blocks (never as long as the vault gives it to answer).
//
// However it goes, the honest side ends with at least its share of the newest
// balance, apart from network fees (bhnFees).

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	http "castlekeep-console/nethttp"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

const (
	bhnFees = 30_000 // the most that fees and dust may take, in sats
	bhnSlow = 2      // the honest side looks at least every so many blocks,
	bhnHeld = 2      // and its payments wait at most so many more (d2 is 6)
)

// crookLine is the line between the wallet and the exchange, in a crook's hands.
type crookLine struct {
	h     http.Handler
	r     *rand.Rand
	on    bool
	wish  bool // changes requests (a crooked wallet), else answers
	often int  // one message in so many
	old   map[string][][]byte
	lie   func(path string, b []byte) []byte // a change that fits: signed anew
	mute  string                             // requests for this never arrive
	deaf  string                             // these do, but the answers don't
	must  string                             // this answer is a lie
}

func (l *crookLine) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	hit := func() bool { return l.on && l.r.Intn(l.often) == 0 }
	var body bytes.Buffer
	if q.Body != nil {
		body.ReadFrom(q.Body)
	}
	b := body.Bytes()
	if l.wish && hit() {
		if l.r.Intn(2) == 0 {
			b = l.lie(q.URL.Path, b)
		} else {
			b = l.change(q.URL.Path, b)
		}
	}
	if l.mute != "" && strings.HasPrefix(q.URL.Path, l.mute) || hit() && l.r.Intn(2) == 0 { // the request gets lost
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	q2 := httptest.NewRequest(q.Method, q.URL.String(), bytes.NewReader(b))
	for k, v := range q.Header {
		q2.Header[k] = v
	}
	a := &insideAnswer{h: http.Header{}, code: http.StatusOK}
	l.h.ServeHTTP(a, q2)
	if l.deaf != "" && strings.HasPrefix(q.URL.Path, l.deaf) || hit() && l.r.Intn(2) == 0 { // the answer does
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	out := append([]byte(nil), a.body.Bytes()...)
	if must := l.must == q.URL.Path; !l.wish && a.code == http.StatusOK && (must || hit()) {
		if must || l.r.Intn(2) == 0 {
			out = l.lie(q.URL.Path, out)
		} else {
			out = l.change(q.URL.Path, out)
		}
	}
	if a.code == http.StatusOK && len(l.old[q.URL.Path]) < 20 {
		l.old[q.URL.Path] = append(l.old[q.URL.Path], append([]byte(nil), a.body.Bytes()...))
	}
	for k, v := range a.h {
		w.Header()[k] = v
	}
	w.WriteHeader(a.code)
	w.Write(out)
}

// change is a message with something else in it: an earlier one, or one value
// changed.
func (l *crookLine) change(path string, b []byte) []byte {
	if old := l.old[path]; !l.wish && len(old) > 0 && l.r.Intn(4) == 0 {
		return old[l.r.Intn(len(old))]
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return b
	}
	var at []func(any)
	var is []any
	var walk func(v any, set func(any))
	walk = func(v any, set func(any)) {
		switch x := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			for _, k := range keys {
				k := k
				walk(x[k], func(n any) { x[k] = n })
			}
			return
		case []any:
			for i := range x {
				i := i
				walk(x[i], func(n any) { x[i] = n })
			}
			return
		}
		at, is = append(at, set), append(is, v)
	}
	walk(v, func(n any) { v = n })
	if len(at) == 0 {
		return b
	}
	i := l.r.Intn(len(at))
	switch x := is[i].(type) {
	case json.Number:
		n, _ := x.Int64()
		at[i]([]any{n + 1, n - 1, 0, -n, n * 2, n / 2, n + 100_000, 1 << 62}[l.r.Intn(8)])
	case bool:
		at[i](!x)
	case string:
		raw, err := base64.StdEncoding.DecodeString(x)
		if err != nil || len(raw) < 16 {
			at[i](x + "0")
			break
		}
		switch l.r.Intn(3) {
		case 0:
			at[i]("")
		case 1:
			at[i](base64.StdEncoding.EncodeToString(raw[:len(raw)-1]))
		default:
			raw[l.r.Intn(len(raw))] ^= 1 << l.r.Intn(8)
			at[i](base64.StdEncoding.EncodeToString(raw))
		}
	default:
		at[i](1)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return b
	}
	return out
}

// lie is a message that says something else than the program did, and is
// signed to match: another split, a signature on something else, a wrong secret.
func (g *bhnGame) lie(path string, b []byte) []byte {
	v, x := g.mine(), g.theirs()
	if v == nil || x == nil || len(v.states) == 0 {
		return b
	}
	enc := func(a any) []byte { out, _ := json.Marshal(a); return out }
	some := make([]byte, 32)
	g.r.Read(some)
	switch path {
	case "/v1/order", "/v1/capacity": // the exchange's offer
		p := x.pend
		if p == nil || p.st == nil {
			return b
		}
		n, s := x.gen(), p.st
		if p.gen != nil {
			n = p.gen
		}
		sig, user := s.exchSigU, s.UserSats
		to := user - 1 - g.r.Int63n(max(user, 1))
		if g.r.Intn(4) == 0 {
			to = user + 1 + g.r.Int63n(max(s.ExchSats, 1))
		}
		st, err := x.def.buildState(n, s.Index, s.Gen, s.Label, to, user+s.ExchSats-to, s.rHash, s.uHash)
		if err != nil {
			return b
		}
		st.rSecret, st.exchSigU = s.rSecret, x.def.statePath(n).sign(st.utx, x.key)
		if g.r.Intn(2) == 0 {
			sig = st.exchSigU // (the right split, and a signature on another)
		} else {
			p.st, sig, user = st, st.exchSigU, to // another split altogether
		}
		if path == "/v1/order" {
			var o StateOffer
			if json.Unmarshal(b, &o) != nil {
				return b
			}
			o.UserSats, o.ExchSats, o.ExchSigU = user, s.UserSats+s.ExchSats-user, sig
			return enc(o)
		}
		var o CapacityOffer
		if json.Unmarshal(b, &o) != nil {
			return b
		}
		o.State.UserSats, o.State.ExchSats, o.ExchSigU, o.State.ExchSigU = user, s.UserSats+s.ExchSats-user, sig, sig
		return enc(o)
	case "/v1/order/commit":
		if g.crook == 'x' {
			var a CommitResp
			if json.Unmarshal(b, &a) != nil {
				return b
			}
			a.RSecretPrev = some
			return enc(a)
		}
		var q CommitReq
		if json.Unmarshal(b, &q) != nil {
			return b
		}
		if g.r.Intn(2) == 0 {
			q.USecretPrev = some
		} else if s := v.states[g.r.Intn(len(v.states))]; s.Index != q.Index {
			q.UserSigE = v.def.statePath(v.gens[s.Gen]).sign(s.etx, v.key)
		}
		return enc(q)
	case "/v1/capacity/commit":
		var q CapacityCommitReq
		if g.crook != 'u' || json.Unmarshal(b, &q) != nil {
			return b
		}
		s := v.latest()
		sig := v.def.statePath(v.gens[s.Gen]).sign(s.etx, v.key)
		switch g.r.Intn(3) {
		case 0:
			q.UserSigE = sig
		case 1:
			q.ExitSig = sig
		default:
			q.RefundSig = sig
		}
		return enc(q)
	}
	return b
}

// bhnGame is one vault, from the deposit to the last coin.
type bhnGame struct {
	r      *rand.Rand
	net    *practiceBTC
	x      *Exchange
	w      *Wallet
	tower  *Tower
	line   *crookLine
	crook  byte // 'x' or 'u'
	hidden bool
	asleep bool    // the wallet is closed; its watchtower isn't
	waits  *pstate // the balance of a trade that isn't answered yet (or wasn't when the vault closed)
	looked int64
	held   map[chainhash.Hash]int64 // honest payments held back, since when
	asked  map[int64]bool           // what the user asked to add to its share
	added  int64                    // cash that came in
	log    []string
	acts   int64
	took   int64
	// The crook's payments, until there's something new.
	had   string
	shun  map[string]bool // what it leaves alone this time: it has a plan
	all   []*wire.MsgTx
	names []string
}

func (g *bhnGame) say(f string, a ...any) {
	g.log = append(g.log, fmt.Sprintf("block %d: ", g.net.height())+fmt.Sprintf(f, a...))
}

func newBHN(crook byte, seed int64) (*bhnGame, error) {
	r := rand.New(rand.NewSource(seed))
	g := &bhnGame{r: r, crook: crook, net: newPracticeBTC(5), hidden: r.Intn(3) == 0, held: map[chainhash.Hash]int64{}, asked: map[int64]bool{}}
	cfgs, at := map[string]UTXOConfig{"btc": btcConfig("")}, map[string]string{"btc": "practice"}
	var err error
	if g.x, err = NewExchange(cfgs, at); err != nil {
		return nil, err
	}
	if g.w, err = NewWallet("http://exchange", cfgs, at); err != nil {
		return nil, err
	}
	if g.tower, err = NewTower(cfgs, at); err != nil {
		return nil, err
	}
	g.x.chains["btc"].c.rpc.here, g.w.chains["btc"].c.rpc.here, g.tower.chains["btc"].c.rpc.here = g.net, g.net, g.net
	g.line = &crookLine{h: g.x.Handler(), r: r, often: 6 + r.Intn(20), old: map[string][][]byte{}, wish: crook == 'u', lie: g.lie}
	g.w.exchHere = insideOf{h: g.line}
	if crook == 'x' && r.Intn(2) == 0 {
		g.w.towerHere = insideOf{h: g.tower.Handler()}
		g.w.UseTower("http://watchtower")
		g.asleep = r.Intn(2) == 0
	}
	for i := 0; i < 4; i++ {
		g.x.AddCoins("btc", g.net.give(g.x.WalletScript("btc"), 5*unit), 5*unit)
	}
	sats := int64(1_000_000) + r.Int63n(unit)
	g.w.AddCoins("btc", g.net.give(g.w.WalletScript("btc"), sats+200_000), sats+200_000)
	if r.Intn(3) > 0 {
		if g.added, err = g.w.AddCash(); err != nil {
			return nil, err
		}
	}
	g.line.on = r.Intn(4) == 0 // mostly the vault opens without trouble
	for try := 0; try < 5; try++ {
		if err = g.w.open("btc", sats, g.hidden); err == nil {
			break
		}
		g.line.on = false
	}
	if err != nil {
		return nil, fmt.Errorf("opening: %w", err)
	}
	g.line.on = false
	g.block(nil)
	g.look()
	g.line.on = true
	return g, nil
}

func (g *bhnGame) mine() *wVault {
	wc := g.w.chains["btc"]
	return wc.vault
}

func (g *bhnGame) theirs() *xVault {
	id := ""
	if v := g.mine(); v != nil {
		id = v.id
	}
	return g.x.vaults[id]
}

// look: the honest side's programs look at the chain.
// tick lets the wallet look.
func (g *bhnGame) tick() {
	if v := g.mine(); v != nil && v.wait != nil {
		g.waits = v.latest()
	} else if v != nil && v.closed == "" {
		g.waits = nil
	}
	g.w.tick()
}

func (g *bhnGame) look() {
	g.looked = g.net.height()
	if g.crook == 'u' {
		g.x.Tick()
		return
	}
	if !g.asleep {
		g.tick()
	}
	if g.w.tower != "" {
		g.tower.Tick()
	}
}

// block is the next one, made by the crook: with its own payment first (first
// may be nil), and without the honest side's as long as it dares.
func (g *bhnGame) block(first *wire.MsgTx) (took bool) {
	p := g.net
	if first != nil {
		took = pushIn(p, first)
	}
	p.mu.Lock()
	now := p.tip()
	hold := map[chainhash.Hash]bool{}
	for _, tx := range p.pool {
		id := tx.TxHash()
		if first != nil && id == first.TxHash() {
			continue
		}
		since, ok := g.held[id]
		if !ok {
			since = now
			g.held[id] = now
		}
		for _, in := range tx.TxIn {
			hold[id] = hold[id] || hold[in.PreviousOutPoint.Hash]
		}
		if now-since < bhnHeld && g.r.Intn(3) > 0 {
			hold[id] = true
		}
	}
	p.mu.Unlock()
	mineWithout(p, hold)
	return took
}

// pushIn puts tx among what's waiting, and throws out whatever is in its way,
// if tx is good.
func pushIn(p *practiceBTC, tx *wire.MsgTx) bool {
	p.mu.Lock()
	id := tx.TxHash()
	if p.txs[id] != nil {
		p.mu.Unlock()
		return p.txs[id].height == 0
	}
	out := map[chainhash.Hash]bool{}
	for _, in := range tx.TxIn {
		if by, ok := p.spent[in.PreviousOutPoint]; ok {
			out[by] = true
		}
	}
	pool, spent := p.pool, p.spent
	was := map[chainhash.Hash]*practiceTx{}
	p.pool, p.spent = nil, map[wire.OutPoint]chainhash.Hash{}
	for _, t := range pool {
		h := t.TxHash()
		for _, in := range t.TxIn {
			out[h] = out[h] || out[in.PreviousOutPoint.Hash]
		}
		if out[h] {
			was[h] = p.txs[h]
			delete(p.txs, h)
			continue
		}
		p.pool = append(p.pool, t)
		for _, in := range t.TxIn {
			p.spent[in.PreviousOutPoint] = h
		}
	}
	bad := p.check(tx) != nil
	if bad {
		p.pool, p.spent = pool, spent
		for h, t := range was {
			p.txs[h] = t
		}
	}
	p.mu.Unlock()
	return !bad && p.send(tx) == nil
}

// throwOut forgets a waiting payment, and what spends it.
func throwOut(p *practiceBTC, id chainhash.Hash) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[chainhash.Hash]bool{id: true}
	pool := p.pool
	p.pool, p.spent = nil, map[wire.OutPoint]chainhash.Hash{}
	for _, t := range pool {
		h := t.TxHash()
		for _, in := range t.TxIn {
			out[h] = out[h] || out[in.PreviousOutPoint.Hash]
		}
		if out[h] {
			delete(p.txs, h)
			continue
		}
		p.pool = append(p.pool, t)
		for _, in := range t.TxIn {
			p.spent[in.PreviousOutPoint] = h
		}
	}
}

// mineWithout mines a block with everything that's waiting but hold.
func mineWithout(p *practiceBTC, hold map[chainhash.Hash]bool) {
	p.mu.Lock()
	var back []*wire.MsgTx
	pool := p.pool
	p.pool = nil
	for _, tx := range pool {
		id := tx.TxHash()
		for _, in := range tx.TxIn {
			hold[id] = hold[id] || hold[in.PreviousOutPoint.Hash]
		}
		if hold[id] {
			back = append(back, tx)
		} else {
			p.pool = append(p.pool, tx)
		}
	}
	p.mu.Unlock()
	p.mine(1)
	p.mu.Lock()
	p.pool = append(p.pool, back...)
	p.mu.Unlock()
}

// ------------------------------------------------------------------ the crook

// loot is every payment the crook could make about the vault, whole and signed.
func (g *bhnGame) loot() ([]*wire.MsgTx, []string) {
	v, x := g.mine(), g.theirs()
	if v == nil || x == nil {
		return nil, nil
	}
	now := fmt.Sprint(len(v.gens), len(v.states), len(v.splices), len(x.gens), len(x.states), len(x.dropped), x.pend != nil, x.spliceTx != nil, v.settleTx != nil)
	for _, s := range v.states {
		now += fmt.Sprint(s.rSecret != nil, s.exchSigU != nil)
	}
	for _, s := range x.states {
		now += fmt.Sprint(s.uSecret != nil, s.userSigE != nil)
	}
	if now != g.had {
		g.all, g.names = g.makeLoot(v, x)
		g.had = now
	}
	return g.all, g.names
}

func (g *bhnGame) makeLoot(v *wVault, x *xVault) (all []*wire.MsgTx, names []string) {
	add := func(name string, tx *wire.MsgTx) {
		if tx != nil && len(tx.TxOut) > 0 && tx.TxOut[0].Value > 0 {
			all, names = append(all, tx), append(names, name)
		}
	}
	d := x.def
	if g.crook == 'u' {
		d = v.def
	}
	gens, states := x.gens, append([]*pstate(nil), x.states...)
	if g.crook == 'u' {
		gens, states = v.gens, append([]*pstate(nil), v.states...)
		for _, c := range v.splices {
			gens = append(gens[:len(gens):len(gens)], c.gen)
			states = append(states, c.st)
		}
	} else {
		if x.pend != nil {
			states = append(states, x.pend.st)
			if x.pend.gen != nil {
				gens = append(gens[:len(gens):len(gens)], x.pend.gen)
			}
		}
		states = append(states, x.dropped...)
		add("the coins it adds", x.spliceTx)
	}
	if g.crook == 'u' {
		add("the settlement", v.settleTx)
	}
	for i, n := range gens {
		if n.exitSigU != nil && n.exitSigX != nil {
			add(fmt.Sprintf("the exit request (%d)", i), d.signedExit(n))
		}
		if n.refundSigU != nil && n.refundSigX != nil {
			add(fmt.Sprintf("the pay-back (%d)", i), d.signedRefund(n))
		}
	}
	for _, s := range states {
		if s.Gen >= len(gens) {
			continue
		}
		p := d.statePath(gens[s.Gen])
		if g.crook == 'x' {
			if s.userSigE != nil {
				add(fmt.Sprintf("balance #%d (%d for it)", s.Index, s.ExchSats), p.both(s.etx, s.userSigE, p.sign(s.etx, x.key)))
				if s.rIdx >= 0 {
					add(fmt.Sprintf("its share of #%d", s.Index), s.R.ownPath(d, s.rAmt).sweepTx(s.rOut(), d.d2, x.key, d.exchPay))
				}
			}
			if s.uSecret != nil && s.uIdx >= 0 {
				add(fmt.Sprintf("the user's share of #%d, with its secret", s.Index), s.U.revPath(d, s.uAmt).sweepTx(s.uOut(), 0, x.key, d.exchPay, s.uSecret))
			}
			continue
		}
		if s.exchSigU != nil {
			add(fmt.Sprintf("balance #%d (%d for it)", s.Index, s.UserSats), p.both(s.utx, p.sign(s.utx, v.key), s.exchSigU))
			if s.uIdx >= 0 {
				add(fmt.Sprintf("its share of #%d", s.Index), s.U.ownPath(d, s.uAmt).sweepTx(s.uOut(), d.d2, v.key, d.userPay))
			}
		}
		if s.rSecret != nil && s.rIdx >= 0 {
			add(fmt.Sprintf("the exchange's share of #%d, with its secret", s.Index), s.R.revPath(d, s.rAmt).sweepTx(s.rOut(), 0, v.key, d.userPay, s.rSecret))
		}
	}
	return
}

// kindOf is what sort of payment it is: its name up to the number.
func (g *bhnGame) kindOf(name string) string {
	if strings.HasPrefix(name, "balance #") && !strings.HasPrefix(name, fmt.Sprintf("balance #%d ", g.newest())) {
		return "an old balance"
	}
	kind, _, _ := strings.Cut(name, " #")
	kind, _, _ = strings.Cut(kind, " (")
	return kind
}

func (g *bhnGame) newest() int { return g.mine().latest().Index }

// pick is one of the crook's payments whose name starts like this.
func (g *bhnGame) pick(start string) (*wire.MsgTx, string) {
	all, names := g.loot()
	var good []int
	for i := range all {
		if strings.HasPrefix(names[i], start) && wouldTake(g.net, all[i]) {
			good = append(good, i)
		}
	}
	if len(good) == 0 {
		return nil, ""
	}
	i := good[g.r.Intn(len(good))]
	return all[i], names[i]
}

// inAndOut leaves the vault from an output that no block has yet, lets the
// other side see that, and then from the one before it, which throws all of
// that out again.
func (g *bhnGame) inAndOut() {
	n := len(g.mine().gens) - 1
	for _, start := range []string{fmt.Sprintf("the exit request (%d)", n), "balance #"} {
		if tx, name := g.pick(start); tx != nil && pushIn(g.net, tx) {
			g.say("the crook sent %s", name)
		}
		if g.r.Intn(3) > 0 {
			g.look()
		}
	}
	if s := g.theirs().spliceTx; s != nil && g.r.Intn(2) == 0 {
		throwOut(g.net, s.TxHash())
	}
	for _, start := range []string{fmt.Sprintf("the exit request (%d)", n-1), "balance #"} {
		if tx, name := g.pick(start); tx != nil && g.block(tx) {
			g.say("the crook got in %s", name)
		}
		if g.r.Intn(2) == 0 {
			g.look()
		}
	}
}

// showAndSwap leaves the vault, lets the other side see one balance waiting,
// and puts another one in a block instead, or none.
func (g *bhnGame) showAndSwap() {
	if tx, name := g.pick("the exit request"); tx != nil && g.block(tx) {
		g.say("the crook got in %s", name)
	}
	g.net.mine(bhnHeld)
	tx, name := g.pick("balance #")
	if tx == nil || !pushIn(g.net, tx) {
		return
	}
	g.say("the crook sent %s", name)
	g.look()
	if g.r.Intn(2) == 0 {
		throwOut(g.net, tx.TxHash())
		g.look()
	}
	if tx, name = g.pick("balance #"); tx != nil && g.r.Intn(2) == 0 && g.block(tx) {
		g.say("the crook got in %s", name)
	}
}

// steal is one thing the crook puts into the next block: usually something
// that the network would take now.
func (g *bhnGame) steal() (*wire.MsgTx, string) {
	all, names := g.loot()
	var good []int
	for i, tx := range all {
		if !g.shun[g.kindOf(names[i])] && wouldTake(g.net, tx) {
			good = append(good, i)
		}
	}
	if len(good) == 0 {
		return nil, ""
	}
	i := good[g.r.Intn(len(good))]
	return all[i], names[i]
}

// wouldTake is whether the network would take tx if nothing were waiting that
// is in its way.
func wouldTake(p *practiceBTC, tx *wire.MsgTx) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.txs[tx.TxHash()] != nil {
		return false
	}
	spent := p.spent
	p.spent = nil
	err := p.check(tx)
	p.spent = spent
	return err == nil
}

// ------------------------------------------------------------------ a game

func (g *bhnGame) play() error {
	// First they trade.
	if g.r.Intn(3) == 0 {
		g.line.on = false
		g.room()
		g.block(nil)
		g.look()
		g.line.on = true
	}
	for n := 3 + g.r.Intn(14); n > 0; n-- {
		if err := g.step(); err != nil {
			return err
		}
	}
	switch g.r.Intn(4) {
	case 0: // a last trade that the other side never hears the end of
		g.line.on = false
		switch {
		case g.crook == 'u':
			g.line.mute = "/v1/order/"
		case g.r.Intn(2) == 0:
			g.line.deaf = "/v1/order/"
		default:
			g.room() // (so that there's something to buy)
			g.block(nil)
			g.look()
			g.line.must = "/v1/order"
		}
		if g.line.must == "" && g.r.Intn(3) == 0 {
			g.sell()
		} else {
			g.buy()
		}
		g.line.must = ""
		if g.r.Intn(2) == 0 {
			g.showAndSwap()
		}
	case 1: // buying capacity that isn't in a block yet
		g.line.on = false
		g.room()
		if g.r.Intn(2) == 0 {
			g.inAndOut()
		}
	default:
		g.line.on = false // sometimes everything gets finished
		g.look()
		if g.crook == 'x' && g.r.Intn(2) == 0 {
			g.tick()
		}
	}
	// Then the crook goes for the coins, in whatever order it likes.
	g.shun = map[string]bool{}
	if g.r.Intn(2) == 0 {
		for _, kind := range []string{"balance", "an old balance", "the pay-back", "the exit request", "its share of", "the coins it adds"} {
			g.shun[kind] = g.r.Intn(2) == 0
		}
	}
	g.line.on = true
	g.w.exchHere = insideOf{h: g.line, gone: func() bool { return g.crook == 'x' || g.r.Intn(2) == 0 }}
	for n := 20 + g.r.Intn(300); n > 0; n-- {
		g.turn()
	}
	// The honest side wants its coins too.
	return g.end()
}

// turn is one block of the crook's, and what the honest side makes of it.
func (g *bhnGame) turn() {
	var tx *wire.MsgTx
	name := ""
	if g.r.Intn(4) > 0 {
		tx, name = g.steal()
	}
	if s := g.theirs().spliceTx; s != nil && g.crook == 'x' && g.r.Intn(6) == 0 {
		throwOut(g.net, s.TxHash()) // it kept that to itself, or a miner forgot it
	}
	if tx != nil && g.r.Intn(4) == 0 {
		// It lets everyone see it, and no block comes yet.
		if g.acts++; pushIn(g.net, tx) {
			g.say("the crook sent %s", name)
		}
		if g.r.Intn(2) == 0 {
			g.look()
		}
		return
	}
	if tx != nil {
		g.acts++
		if g.block(tx) {
			g.took++
			g.say("the crook got in %s", name)
		}
	} else {
		g.block(nil)
	}
	if g.net.height()-g.looked >= bhnSlow || g.r.Intn(2) == 0 {
		g.look()
	}
}

// buy buys some, usually no more than the cash is enough for.
func (g *bhnGame) buy() {
	v := g.mine()
	if v == nil || v.closed != "" {
		return
	}
	most := v.latest().ExchSats
	if g.r.Intn(4) > 0 {
		most = min(most, coinsFor(g.x.Cash(g.w.Account), g.x.chains["btc"].price)*99/100)
	}
	sats := 1000 + g.r.Int63n(max(most, 1))
	g.asked[sats] = true
	err := g.w.Order("btc", "buy", sats)
	g.say("bought %d: %v", sats, err)
}

func (g *bhnGame) sell() {
	v := g.mine()
	if v == nil || v.closed != "" {
		return
	}
	sats := 1000 + g.r.Int63n(max(v.latest().UserSats, 1))
	g.asked[-sats] = true
	err := g.w.Order("btc", "sell", sats)
	g.say("sold %d: %v", sats, err)
}

func (g *bhnGame) room() {
	if v := g.mine(); v == nil || v.closed != "" {
		return
	}
	sats := 100_000 + g.r.Int63n(unit/2)
	g.asked[-capacityFee(sats)] = true
	err := g.w.Capacity("btc", sats)
	g.say("room for %d: %v", sats, err)
}

// step is one thing the user does with the vault, or a block.
func (g *bhnGame) step() error {
	v := g.mine()
	if v == nil || v.closed != "" {
		return nil
	}
	switch g.r.Intn(8) {
	case 0, 1, 2:
		g.sell()
	case 3, 4:
		g.buy()
	case 5:
		g.room()
	case 6:
		if g.r.Intn(8) == 0 {
			err := g.w.Settle("btc")
			g.say("settled: %v", err)
			break
		}
		if g.r.Intn(6) == 0 {
			tx, name := g.steal()
			if tx != nil && g.block(tx) {
				g.say("the crook got in %s", name)
			}
			g.look()
		}
	default:
		g.block(nil)
		g.look()
	}
	return nil
}

// end waits until nothing is left to happen, then counts.
func (g *bhnGame) end() error {
	v, x := g.mine(), g.theirs()
	delay := int(v.def.delay)
	if g.crook == 'x' {
		g.asleep = false // the user opens the wallet again
	}
	for round := 0; round < 4; round++ {
		if g.crook == 'x' {
			g.tick()
			if v = g.mine(); v.closed == "" {
				g.w.Exit("btc")
				for i := 0; i < 4; i++ {
					g.block(nil)
					g.tick()
				}
				if v.closed == "" {
					g.net.mine(delay)
					g.tick()
				}
				if v.closed == "" {
					if err := g.w.Claim("btc"); err != nil {
						g.say("claiming: %v", err)
					}
				}
			}
		} else {
			// The exchange can wait: only the user's side can start here.
			if tx, name := g.steal(); tx != nil && g.block(tx) {
				g.say("the crook got in %s", name)
			}
			g.x.Tick()
			if round == 1 {
				g.net.mine(delay)
			}
		}
		for i := 0; i < 2*int(v.def.d2); i++ {
			g.block(nil)
			g.look()
		}
	}
	g.net.mine(1)
	g.look()
	if g.crook == 'x' {
		return g.userHas(v)
	}
	return g.exchangeHas(x)
}

// started is the vault output that was left, if any: its number.
func (g *bhnGame) started(gens []*vgen) int {
	g.net.mu.Lock()
	defer g.net.mu.Unlock()
	for i, n := range gens {
		if t := g.net.txs[n.exitTx.TxHash()]; t != nil && t.height > 0 {
			return i
		}
	}
	return -1
}

// settled is whether a block has a payment both sides made to end the vault.
func (g *bhnGame) settled(d *vaultDef, gens []*vgen, states []*pstate) *pstate {
	g.net.mu.Lock()
	defer g.net.mu.Unlock()
	for _, s := range states {
		if t := g.net.txs[d.settleTx(gens[s.Gen], s).TxHash()]; t != nil && t.height > 0 {
			return s
		}
	}
	return nil
}

// userHas checks what the user got: its share of the least of the balances
// that the exchange can still publish without being punished. (Usually that's
// the newest one. If the exchange kept its secret for the one before, the
// wallet can't know which of the two it will be, and trades no more.)
func (g *bhnGame) userHas(v *wVault) error {
	for i := 1; i < len(v.states); i++ {
		a, b := v.states[i-1], v.states[i]
		if !g.asked[b.UserSats-a.UserSats] {
			return fmt.Errorf("balance #%d has %d for the user after %d, and nobody asked for that", b.Index, b.UserSats, a.UserSats)
		}
	}
	if s := g.settled(v.def, v.gens, v.states); s != nil {
		if got := g.net.holds(g.w.chains["btc"].ours) - g.leftOver(); s != v.latest() || got < s.UserSats-bhnFees {
			return fmt.Errorf("settled with balance #%d of %d: the user has %d, not %d", s.Index, v.latest().Index, got, s.UserSats)
		}
		return nil
	}
	gen := g.started(v.gens)
	if gen < 0 {
		return fmt.Errorf("the vault is still closed to its owner (%q)", v.closed)
	}
	n := v.gens[gen]
	least, which := int64(-1), 0
	for _, s := range v.states {
		if s.Gen == gen && !s.revoked && (least < 0 || s.UserSats < least) {
			least, which = s.UserSats, s.Index
		}
	}
	if least < 0 {
		return fmt.Errorf("no balance left that counts")
	}
	// With a trade unanswered the user has given up the balance before it, so
	// that can't be published any more. The new one can, and a pay-back that's
	// better than that is good too.
	if s := g.waits; s != nil && s.Gen == gen && s.UserSats < least {
		least, which = s.UserSats, s.Index
	}
	if n.userDep < least && v.closed == "claimed" {
		return fmt.Errorf("the deposit came back (%d), but balance #%d was better (%d)", n.userDep, which, least)
	}
	got := g.net.holds(g.w.chains["btc"].ours) - g.leftOver()
	if got < least-bhnFees {
		return fmt.Errorf("the user has %d from the vault, but balance #%d gives them %d (closed %q by %q, sweep %q)", got, which, least, v.closed, v.publishedBy, v.sweepKind)
	}
	return nil
}

// leftOver is what the wallet kept outside the vault, at least.
func (g *bhnGame) leftOver() int64 { return 200_000 - bhnFees/2 }

// exchangeHas checks what the exchange has: at the one price of the game, its
// coins and the cash it doesn't owe are worth no less than before.
func (g *bhnGame) exchangeHas(x *xVault) error {
	pay := g.x.WalletScript("btc")
	coins := g.net.holds(func(s []byte) bool { return bytes.Equal(s, pay) })
	if g.started(x.gens) < 0 && g.settled(x.def, x.gens, x.states) == nil {
		coins += x.latest().ExchSats // it's all still there
	}
	price := g.x.chains["btc"].price
	owed := g.x.Cash(x.account)
	worth := func(sats, cents int64) float64 { return float64(sats) - float64(cents)*1e4*unit/float64(price) }
	was, is := worth(20*unit, g.added), worth(coins, owed)
	if is < was-2*bhnFees {
		return fmt.Errorf("the exchange had %d sats and owed %d cents; now it has %d and owes %d: %.0f sats less (closed %q by %q, sweep %q)",
			int64(20*unit), g.added, coins, owed, was-is, x.closed, x.publishedBy, x.sweepKind)
	}
	return nil
}

func bhHonest(crook byte) func(int64) (int64, int64, error) {
	return func(seed int64) (int64, int64, error) {
		g, err := newBHN(crook, seed)
		if err != nil {
			return 0, 0, err
		}
		if err = g.play(); err != nil {
			g.w.mu.Lock()
			for _, e := range g.mine().Events {
				g.log = append(g.log, "wallet: "+e)
			}
			g.w.mu.Unlock()
			if x := g.theirs(); x != nil {
				for _, e := range x.events {
					g.log = append(g.log, "exchange: "+e)
				}
			}
			err = fmt.Errorf("%w\nhidden keys: %v, asleep: %v, watchtower: %v; before that:\n %s", err, g.hidden, g.asleep, g.w.tower != "", strings.Join(g.log[max(0, len(g.log)-60):], "\n "))
		}
		return g.acts, g.took, err
	}
}

func bhnQuick(t *testing.T) {
	a, l, s := askAgain, lookAgain, sendAgainEvery
	askAgain, lookAgain, sendAgainEvery = time.Millisecond, 0, 0
	t.Cleanup(func() { askAgain, lookAgain, sendAgainEvery = a, l, s })
}

func TestBitcoinHammerHonest(t *testing.T) {
	bhnQuick(t)
	for name, crook := range map[string]byte{"CrookedExchange": 'x', "CrookedWallet": 'u'} {
		crook := crook
		t.Run(name, func(t *testing.T) {
			long := hamLong(t)
			games, acts, took, err := bhHammer(long, time.Now().UnixNano(), bhHonest(crook))
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d games, the crook tried %d payments, %d got into a block", games, acts, took)
			if games == 0 || took == 0 {
				t.Fatal("hardly anything happened")
			}
		})
	}
}

// ------------------------------------------------------------------ what it found

// quietGame is a game whose line works, up to the first trade.
func quietGame(t *testing.T, crook byte, hidden bool) *bhnGame {
	t.Helper()
	bhnQuick(t)
	for seed := int64(1); ; seed++ {
		g, err := newBHN(crook, seed)
		if err != nil {
			t.Fatal(err)
		}
		if g.hidden != hidden || g.w.tower != "" || g.added == 0 || g.mine().latest().UserSats > unit {
			continue
		}
		g.line.on = false
		g.net.mine(2) // (the deposit may have been held back)
		return g
	}
}

func (g *bhnGame) mustOrder(t *testing.T, side string, sats int64) {
	t.Helper()
	if err := g.w.Order("btc", side, sats); err != nil {
		t.Fatal(err)
	}
}

// A wallet asks for coins, gets the exchange's signature on the new balance
// and never answers. Then it leaves the vault, and its payment with that
// balance gets into a block although the exchange had already sent the one
// from before. The exchange has to notice, and take the cash.
func TestUnfinishedTradeGetsIn(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		g := quietGame(t, 'u', hidden)
		g.mustOrder(t, "sell", 500_000)
		had := g.x.Cash(g.w.Account)
		answers := g.w.exchHere
		g.w.exchHere = insideOf{h: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if q.URL.Path == "/v1/order/commit" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			g.line.ServeHTTP(w, q)
		})}
		if err := g.w.Order("btc", "buy", 400_000); !isUnfinished(err) {
			t.Fatalf("the trade was to stay unfinished: %v", err)
		}
		g.w.exchHere = answers
		v, x := g.mine(), g.theirs()
		n, l := v.gen(), v.latest()
		if !pushIn(g.net, v.def.signedExit(n)) {
			t.Fatal("no exit")
		}
		g.net.mine(1)
		g.x.Tick()
		if x.publishedBy != "exchange" || x.published.Index != 1 {
			t.Fatalf("the exchange was to answer with #1: %q %v", x.publishedBy, x.published)
		}
		p := v.def.statePath(n)
		if !pushIn(g.net, p.both(l.utx, p.sign(l.utx, v.key), l.exchSigU)) {
			t.Fatal("no balance #2")
		}
		g.x.Tick()
		g.net.mine(1)
		g.x.Tick()
		if got := g.x.Cash(g.w.Account); got >= had || x.latest().Index != 2 || x.publishedBy != "user" {
			t.Fatalf("the coins went out for nothing: %d cents before, %d after, newest balance #%d, published by %q", had, got, x.latest().Index, x.publishedBy)
		}
		if err := g.exchangeHas(x); err != nil {
			t.Fatal(err)
		}
	}
}

// The exchange adds coins to a vault, and before a block has them, the vault is
// left from its new output: exit request and balance, all still waiting. Then
// the first of them is thrown out, and with it the others: the vault is left
// from the output before instead, with an old balance. The honest side has to
// notice that what it saw can't come any more, and take the cheat's share.
func TestWaitingExitThrownOut(t *testing.T) {
	for _, crook := range []byte{'u', 'x'} {
		for _, hidden := range []bool{false, true} {
			g := quietGame(t, crook, hidden)
			if crook == 'u' {
				g.mustOrder(t, "sell", 600_000)
			} else {
				g.mustOrder(t, "sell", 600_000)
				g.mustOrder(t, "buy", 500_000)
			}
			if err := g.w.Capacity("btc", 700_000); err != nil {
				t.Fatal(err)
			}
			v, x := g.mine(), g.theirs()
			d, key := v.def, v.key
			if crook == 'x' {
				d, key = x.def, x.key
			}
			balance := func(i int) *wire.MsgTx {
				if crook == 'u' {
					s := v.states[i]
					p := d.statePath(v.gens[s.Gen])
					return p.both(s.utx, p.sign(s.utx, key), s.exchSigU)
				}
				s := x.states[i]
				p := d.statePath(x.gens[s.Gen])
				return p.both(s.etx, s.userSigE, p.sign(s.etx, key))
			}
			old := map[byte]int{'u': 0, 'x': 1}[crook]
			for i, tx := range []*wire.MsgTx{v.def.signedExit(v.gens[1]), balance(len(v.states) - 1)} {
				if !pushIn(g.net, tx) {
					t.Fatalf("payment %d wasn't taken", i)
				}
			}
			g.look()
			if crook == 'x' && v.closed != "published" || crook == 'u' && x.closed != "published" {
				t.Fatalf("nobody saw the vault close: %q %q", v.closed, x.closed)
			}
			throwOut(g.net, x.spliceTx.TxHash())
			if !pushIn(g.net, v.def.signedExit(v.gens[0])) {
				t.Fatal("the older exit request wasn't taken")
			}
			g.net.mine(1)
			if !pushIn(g.net, balance(old)) {
				t.Fatal("the old balance wasn't taken")
			}
			g.net.mine(1)
			g.look()
			g.net.mine(1)
			g.look()
			if crook == 'u' && x.sweepKind != "exchange-penalty" || crook == 'x' && v.sweepKind != "penalty" {
				t.Fatalf("crook %c, hidden %v: the old balance wasn't punished (%q %q)", crook, hidden, x.sweepKind, v.sweepKind)
			}
		}
	}
}

// unheard: the exchange gets the wallet's commits (or not), and its answers are
// lost either way.
func (g *bhnGame) unheard(arrive bool) (back func()) {
	was := g.w.exchHere
	g.w.exchHere = insideOf{h: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/v1/order/commit" {
			if arrive {
				g.line.ServeHTTP(&insideAnswer{h: http.Header{}}, q)
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		g.line.ServeHTTP(w, q)
	})}
	return func() { g.w.exchHere = was }
}

// A wallet sells, gets the exchange's signature on the new balance and never
// finishes the trade. It leaves the vault and shows the network a payment with
// that balance; then a block gets the one from before the sale. The cash must
// not have been paid out for a payment that was only waiting.
func TestSaleThatOnlyWaited(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		g := quietGame(t, 'u', hidden)
		had := g.x.Cash(g.w.Account)
		back := g.unheard(false)
		if err := g.w.Order("btc", "sell", 600_000); !isUnfinished(err) {
			t.Fatalf("the trade was to stay unfinished: %v", err)
		}
		back()
		v, x := g.mine(), g.theirs()
		p := v.def.statePath(v.gen())
		publish := func(i int) {
			t.Helper()
			if s := v.states[i]; !pushIn(g.net, p.both(s.utx, p.sign(s.utx, v.key), s.exchSigU)) {
				t.Fatalf("balance #%d wasn't taken", i)
			}
		}
		if !pushIn(g.net, v.def.signedExit(v.gen())) {
			t.Fatal("no exit")
		}
		g.net.mine(1)
		publish(1)
		g.x.Tick()
		if got := g.x.Cash(g.w.Account); got != had {
			t.Fatalf("%d cents were paid out for a payment that's only waiting", got-had)
		}
		publish(0)
		g.net.mine(1)
		g.x.Tick()
		g.net.mine(int(v.def.d2))
		g.x.Tick()
		if got := g.x.Cash(g.w.Account); got != had || x.latest().Index != 0 {
			t.Fatalf("cash %d, not %d; newest balance #%d", got, had, x.latest().Index)
		}
		if err := g.exchangeHas(x); err != nil {
			t.Fatal(err)
		}
	}
}

// The wallet gives up the balance before a trade, but doesn't hear back. The
// exchange leaves the vault and shows a payment with that old balance, without
// getting it into a block, and takes it back. The wallet must not have
// forgotten the new balance: publishing the old one would cost it everything.
func TestOldBalanceOnlyShown(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		g := quietGame(t, 'x', hidden)
		if err := g.w.Capacity("btc", 30_000_000); err != nil {
			t.Fatal(err)
		}
		g.net.mine(1)
		g.look()
		g.mustOrder(t, "buy", 5_000_000)
		back := g.unheard(true)
		g.asked[4_000_000] = true
		if err := g.w.Order("btc", "buy", 4_000_000); !isUnfinished(err) {
			t.Fatalf("the trade was to stay unfinished: %v", err)
		}
		v, x := g.mine(), g.theirs()
		n, count := v.gen(), len(v.states)
		old := x.states[count-2]
		if old.uSecret == nil {
			t.Fatal("the exchange was to have the secret of the balance before")
		}
		if !pushIn(g.net, x.def.signedExit(x.gen())) {
			t.Fatal("no exit")
		}
		g.w.tick()
		p := x.def.statePath(x.gen())
		tx := p.both(old.etx, old.userSigE, p.sign(old.etx, x.key))
		g.net.mine(1)
		if !pushIn(g.net, tx) {
			t.Fatal("the old balance wasn't taken")
		}
		g.w.tick()
		if len(v.states) != count {
			t.Fatal("the wallet forgot its newest balance, and no block has the older one")
		}
		throwOut(g.net, tx.TxHash())
		g.w.tick()
		g.w.tick()
		if v.publishedBy != "user" || v.published != v.states[count-1] {
			t.Fatalf("published by %q: %v", v.publishedBy, v.published)
		}
		g.net.mine(int(v.def.d2) + 1)
		g.w.tick()
		g.net.mine(1)
		g.w.tick()
		back()
		if g.started(v.gens) != n.num {
			t.Fatal("another output was left")
		}
		if g.net.holds(g.w.chains["btc"].ours)-g.leftOver() < v.latest().UserSats-bhnFees {
			t.Fatal("the user didn't get the newest balance")
		}
	}
}

// Everything the wallet saw of an exit is gone again, and so is the output the
// vault was left from: it's open, and its owner can leave it.
func TestExitThatVanished(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		g := quietGame(t, 'x', hidden)
		g.asked[-600_000], g.asked[-capacityFee(700_000)] = true, true
		g.mustOrder(t, "sell", 600_000)
		if err := g.w.Capacity("btc", 700_000); err != nil {
			t.Fatal(err)
		}
		v, x := g.mine(), g.theirs()
		s := x.latest()
		p := x.def.statePath(x.gen())
		for _, tx := range []*wire.MsgTx{x.def.signedExit(x.gen()), p.both(s.etx, s.userSigE, p.sign(s.etx, x.key))} {
			if !pushIn(g.net, tx) {
				t.Fatal("not taken")
			}
		}
		g.w.tick()
		if v.closed != "published" {
			t.Fatalf("closed %q", v.closed)
		}
		throwOut(g.net, x.spliceTx.TxHash())
		g.w.tick()
		if v.closed != "" {
			t.Fatalf("still closed (%q), though nothing of that is left", v.closed)
		}
		if err := g.end(); err != nil {
			t.Fatal(err)
		}
	}
}

// A settlement is sent, and the wallet closes. Before a block has it, the
// exchange gets an exit request in instead, and an old balance after that. The
// watchtower has to go on watching until the settlement is in a block. (It used
// to be told that the vault was finished as soon as the settlement was sent.)
func TestSettlementThatOnlyWaited(t *testing.T) {
	bhnQuick(t)
	done := map[bool]bool{}
	for seed := int64(1); len(done) < 2; seed++ {
		g, err := newBHN('x', seed)
		if err != nil {
			t.Fatal(err)
		}
		if done[g.hidden] || g.w.tower == "" || g.added == 0 || g.mine().latest().UserSats > unit {
			continue
		}
		done[g.hidden] = true
		g.line.on = false
		g.net.mine(2)
		g.w.tick()
		g.asked[-600_000], g.asked[500_000] = true, true
		g.mustOrder(t, "sell", 600_000)
		g.mustOrder(t, "buy", 500_000)
		if err := g.w.Settle("btc"); err != nil {
			t.Fatal(err)
		}
		g.w.tick() // (it tells the watchtower)
		g.asleep = true
		x := g.theirs()
		p, old := x.def.statePath(x.gen()), x.states[1]
		for _, tx := range []*wire.MsgTx{x.def.signedExit(x.gen()), p.both(old.etx, old.userSigE, p.sign(old.etx, x.key))} {
			if !pushIn(g.net, tx) {
				t.Fatal("not taken")
			}
			g.net.mine(1)
		}
		g.tower.Tick()
		if v := g.mine(); !g.w.chains["btc"].c.isSeen(v.penaltySweep(v.states[1])) {
			t.Fatalf("hidden keys %v: the watchtower let the exchange have old balance #1", g.hidden)
		}
		if err := g.end(); err != nil {
			t.Fatal(err)
		}
	}
}
