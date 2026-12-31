//go:build !js

package main

// Hammering the Bitcoin vault, as vault_hammer_test.go does the Ethereum ones.
// The chain is the practice chain (nodes/btc_practice.go): btcd's own code
// checks every signature and script, but in memory, so a robot can make
// millions of tries.
//
//   - TestBitcoinHammerRules: a robot spends the vault's coins in every way it
//     can think of, with every signature and secret that exists (old ones,
//     other vaults', damaged ones), too early and just in time. bhWorld.allowed
//     is the rules written down a second time, apart from the scripts. After
//     every try the chain and the rules have to agree, and at the end every
//     vault can still be emptied, to the block and to the coin.
//   - TestBitcoinHammerHonest (vault_btc_hammer_honest_test.go): the real
//     programs on one side, a crook on the other.
//   - TestBitcoinHammerCatches (there too): mistakes put into the code on
//     purpose, which the two above have to find.
//
// CASTLEKEEP_HAMMER=10m makes them run that long on every processor
// (TESTING.md). This looks for mistakes, it doesn't prove there are none.

import (
	"bytes"
	"fmt"
	"math/big"
	"math/rand"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// bhKind is one kind of Bitcoin vault.
type bhKind struct {
	name          string
	hidden, musig bool
	plain         bool // as opened long ago: no anchors, dust not rounded away
}

func bhKinds() []bhKind {
	return []bhKind{
		{name: "Taproot"},
		{name: "MuSig2", musig: true},
		{name: "Hidden", hidden: true},
		{name: "Old", plain: true},
	}
}

// The ways to spend a vault's coins.
type bhWay int

const (
	bhVaultWay  bhWay = iota // both sign: exit request, settlement, adding coins
	bhStateWay               // both sign: a balance
	bhRefundWay              // both sign, after the exit window: the deposits
	bhOwnWay                 // the owner alone, after d2
	bhSecretWay              // the other side, with the owner's secret
	bhKeyWay                 // Taproot's key path: both, as one signature
)

func (w bhWay) String() string {
	return [...]string{"vault", "state", "refund", "own", "secret", "key"}[w]
}

// bhSig is a signature as a statement: who said yes to which payment, for
// which coin, in which way. The rules only look at this, never at the bytes.
type bhSig struct {
	who byte // 'u' the user, 'x' the exchange, 'b' both in one (the key path)
	v   int
	op  wire.OutPoint
	way bhWay
	tx  chainhash.Hash
	bad bool // damaged afterwards
	// loose: it covers only part of the payment. The network takes that from
	// whoever signed so, but the programs mustn't from the other side.
	loose bool
	raw   []byte
}

func (s bhSig) String() string {
	if s.raw == nil {
		return "none"
	}
	bad := ""
	if s.bad {
		bad = " damaged"
	}
	if s.loose {
		bad += " loose"
	}
	return fmt.Sprintf("%c of vault %d, %v way, %.8v..:%d, for %.8v..%s", s.who, s.v, s.way, s.op.Hash, s.op.Index, s.tx, bad)
}

// What a coin on the chain is.
const (
	bhV     = 'V'
	bhE     = 'E'
	bhR     = 'R' // the exchange's, unless the user has its secret
	bhU     = 'U' // the user's, unless the exchange has its secret
	bhUser  = 'u' // in the user's own wallet
	bhExch  = 'x' // in the exchange's own wallet
	bhCrook = 'c' // somewhere else: only by leave of everybody who had a say
)

type bhCoin struct {
	what   byte
	v      int
	g      int    // V, E: generation
	s      *bhBal // R, U
	sats   int64
	height int64
	op     wire.OutPoint
	spent  bool
}

// bhBal is a balance both signed.
type bhBal struct {
	v, g    int
	p       *rules.Pstate
	rs, us  []byte // the secrets
	n       int
	settled *wire.MsgTx
}

type bhVault struct {
	k      bhKind
	d      *rules.VaultDef
	uk, xk *btcec.PrivateKey
	gens   []*rules.Vgen
	bals   []*bhBal
	splice []*wire.MsgTx // by the generation it leaves
	delay  int64
	d2     int64
}

type bhWorld struct {
	k      bhKind
	r      *rand.Rand
	c      *nodes.PracticeBTC
	vaults []*bhVault
	coins  []*bhCoin
	at     map[wire.OutPoint]*bhCoin
	sigs   []bhSig // every signature that was ever handed over or shown
	given  int64   // sats that came into being
	fees   int64
	log    []string

	tries, done int64
	seen        map[string]int64 // how often each answer of the rules came up
}

func (w *bhWorld) say(f string, a ...any) {
	if len(w.log) > 400 {
		w.log = append(w.log[:0], w.log[200:]...)
	}
	w.log = append(w.log, fmt.Sprintf(f, a...))
}

// bhKeyOf makes a key from the game's own dice, so a seed repeats a game.
func (w *bhWorld) key() *btcec.PrivateKey {
	var b [32]byte
	w.r.Read(b[:])
	b[0] = 1 // (below the curve's order)
	k, _ := btcec.PrivKeyFromBytes(b[:])
	return k
}

func (w *bhWorld) secret() (s, h []byte) {
	s = make([]byte, 32)
	w.r.Read(s)
	return s, basics.Hash32(s)
}

func (w *bhWorld) wallet() []byte { return nodes.P2wpkh(w.key().PubKey().SerializeCompressed()) }

// sats is an amount, often one where something changes.
func (w *bhWorld) some(most int64) int64 {
	if most <= 0 {
		return 0
	}
	edges := []int64{0, 1, 329, 330, 331, 545, 546, 547, 999, 1000, 1001, 1545, 1546, 1547, 1548, 2000, 3205, 3206, 3207}
	n := w.r.Int63n(most + 1)
	if w.r.Intn(3) == 0 {
		n = edges[w.r.Intn(len(edges))]
		if w.r.Intn(2) == 0 {
			n = most - n
		}
	}
	return min(max(n, 0), most)
}

func (w *bhWorld) coin(what byte, v, g int, s *bhBal, op wire.OutPoint, sats int64) *bhCoin {
	c := &bhCoin{what: what, v: v, g: g, s: s, sats: sats, op: op, height: w.c.Height()}
	w.coins = append(w.coins, c)
	w.at[op] = c
	return c
}

func newBHWorld(k bhKind, seed int64) (*bhWorld, error) {
	w := &bhWorld{k: k, r: rand.New(rand.NewSource(seed)), c: nodes.NewPracticeBTC(3), at: map[wire.OutPoint]*bhCoin{}, seen: map[string]int64{}}
	for i := 0; i < 1+w.r.Intn(2); i++ {
		if err := w.open(); err != nil {
			return nil, err
		}
	}
	return w, nil
}

// open is a new vault with both sides' first signatures.
func (w *bhWorld) open() error {
	v := &bhVault{k: w.k, uk: w.key(), xk: w.key()}
	v.delay = []int64{1, 2, 16, 17, 127, 128, 144, 576}[w.r.Intn(8)]
	v.d2 = []int64{1, 6, 16, 17, 24}[w.r.Intn(5)]
	var err error
	if w.k.hidden {
		uc, _ := rules.PrivateChain(v.uk)
		xc, _ := rules.PrivateChain(v.xk)
		v.d, err = rules.NewHiddenDef(uc.Public(), xc.Public(), w.wallet(), w.wallet(), w.wallet(), w.wallet(), v.delay, v.d2)
	} else {
		v.d, err = rules.NewVaultDef(schnorr.SerializePubKey(v.uk.PubKey()), schnorr.SerializePubKey(v.xk.PubKey()), w.wallet(), w.wallet(), v.delay, v.d2)
		if err == nil {
			err = v.d.SetMuSig2(w.k.musig)
		}
		if err == nil {
			v.d.Anchors = !w.k.plain
		}
	}
	if err != nil {
		return err
	}
	v.d.NoDust = !w.k.plain
	i := len(w.vaults)
	w.vaults = append(w.vaults, v)
	user, exch := 20_000+w.some(100*basics.Unit), int64(0)
	if w.r.Intn(3) == 0 {
		exch = w.some(user)
	}
	op := w.c.Give(v.d.VaultScript(0), user+exch)
	w.given += user + exch
	w.gen(i, op, user+exch, user, exch)
	w.balance(i, user, exch)
	return nil
}

// gen is a new vault output, with the exit request and the pay-back signed.
func (w *bhWorld) gen(i int, op wire.OutPoint, amt, user, exch int64) {
	v := w.vaults[i]
	g := v.d.BuildGen(len(v.gens), op, amt, user, exch)
	v.gens = append(v.gens, g)
	w.coin(bhV, i, g.Num, nil, op, amt)
	for _, who := range []byte{'u', 'x'} {
		w.keep(w.sign(who, i, g.ExitTx, 0, nil, w.at[op], bhVaultWay))
		w.keep(w.sign(who, i, g.RefundTx, 0, nil, w.exitCoin(i, g), bhRefundWay))
	}
}

// exitCoin is E, there or not.
func (w *bhWorld) exitCoin(i int, g *rules.Vgen) *bhCoin {
	return &bhCoin{what: bhE, v: i, g: g.Num, op: g.ExitOut(), sats: g.ExitAmt}
}

// balance is a new one, with the signatures the two sides give each other. The
// old one's secrets are known from then on (the robot knows them all anyway).
func (w *bhWorld) balance(i int, user, exch int64) {
	v := w.vaults[i]
	g := v.gens[len(v.gens)-1]
	rs, rh := w.secret()
	us, uh := w.secret()
	p, err := v.d.BuildState(g, len(v.bals), g.Num, "", user, exch, rh, uh)
	if err != nil {
		panic(err)
	}
	b := &bhBal{v: i, g: g.Num, p: p, rs: rs, us: us, n: len(v.bals)}
	v.bals = append(v.bals, b)
	e := w.exitCoin(i, g)
	w.keep(w.sign('u', i, p.Etx, 0, nil, e, bhStateWay))
	w.keep(w.sign('x', i, p.Utx, 0, nil, e, bhStateWay))
}

func (w *bhWorld) keep(s bhSig) {
	if s.raw != nil {
		w.sigs = append(w.sigs, s)
	}
}

// path is the way c is spent, in the programs' words.
func (w *bhWorld) path(c *bhCoin, way bhWay) (p rules.SpendPath, ok bool) {
	v := w.vaults[c.v]
	switch {
	case c.what == bhV:
		p = v.d.VaultPath(v.gens[c.g])
		if way == bhStateWay || way == bhVaultWay || way == bhKeyWay {
			return p, true
		}
		// (Taproot: the vault has no such leaf. It's tried all the same.)
		q := v.d.ExitPath(v.gens[c.g], way == bhRefundWay)
		q.PkScript, q.Amt = p.PkScript, p.Amt
		return q, true
	case c.what == bhE:
		return v.d.ExitPath(v.gens[c.g], way == bhRefundWay), true
	case c.what == bhR:
		return c.s.p.R.Path(v.d, c.sats, way != bhSecretWay), true
	case c.what == bhU:
		return c.s.p.U.Path(v.d, c.sats, way != bhSecretWay), true
	}
	return p, false
}

// sign is who's signature on input idx of tx, which spends c. None if that
// side's key has no part in it.
func (w *bhWorld) sign(who byte, i int, tx *wire.MsgTx, idx int, fetch txscript.PrevOutputFetcher, c *bhCoin, way bhWay) bhSig {
	v := w.vaults[i]
	s := bhSig{who: who, v: i, op: tx.TxIn[idx].PreviousOutPoint, way: way, tx: tx.TxHash()}
	k := v.uk
	if who == 'x' {
		k = v.xk
	}
	p, ok := w.path(c, way)
	if !ok || c.v != i {
		return bhSig{}
	}
	if way == bhKeyWay && p.Tap != nil {
		// Alone on the key path: good only if the output's own key were this one.
		if fetch == nil {
			fetch = txscript.NewCannedPrevOutputFetcher(p.PkScript, c.sats)
		}
		h, err := txscript.CalcTaprootSignatureHash(txscript.NewTxSigHashes(tx, fetch), txscript.SigHashDefault, tx, idx, fetch)
		if err != nil {
			panic(err)
		}
		sig, err := schnorr.Sign(txscript.TweakTaprootPrivKey(*k, p.Tap.Root()), h)
		if err != nil {
			panic(err)
		}
		s.raw = sig.Serialize()
		return s
	}
	if v.d.Hidden {
		if who == 'u' && p.User == nil || who == 'x' && p.Exch == nil {
			return bhSig{}
		}
	}
	s.raw = p.SignIn(tx, idx, fetch, k)
	return s
}

// ------------------------------------------------------------------ the rules

// bhTry is one try: a payment whose first input spends a coin of a vault.
type bhTry struct {
	tx     *wire.MsgTx
	c      *bhCoin
	way    bhWay
	a, b   bhSig  // the user's and the exchange's place (alone: only a)
	secret []byte // on the secret way
	extra  bool   // the exchange's own coins are in it too, signed
}

// needs is the age the coin must have for a way, by the vault's rules.
func (w *bhWorld) needs(c *bhCoin, way bhWay) int64 {
	v := w.vaults[c.v]
	switch {
	case c.what == bhE && way == bhRefundWay:
		return v.delay
	case (c.what == bhR || c.what == bhU) && way == bhOwnWay:
		return v.d2
	}
	return 0
}

// allowed is the rules, as the README tells them: whether the network should
// take the try, and if not, why not.
func (w *bhWorld) allowed(t *bhTry) (bool, string) {
	c, seq := t.c, t.tx.TxIn[0].Sequence
	if w.at[c.op] != c {
		return false, "no such coin"
	}
	if c.spent {
		return false, "already spent"
	}
	age := w.c.Height() + 1 - c.height
	// A payment that says "only after n blocks" waits for them, whoever signed.
	waits := int64(0)
	if seq&wire.SequenceLockTimeDisabled == 0 {
		if seq&wire.SequenceLockTimeIsSeconds != 0 {
			return false, "a time"
		}
		waits = int64(seq & wire.SequenceLockTimeMask)
	}
	if age < waits {
		return false, "too early"
	}
	if need := w.needs(c, t.way); need > 0 && (seq&wire.SequenceLockTimeDisabled != 0 || waits < need) {
		return false, "doesn't say it waited"
	}
	yes := func(s bhSig, who byte) bool { return w.yes(t, s, who) }
	switch t.way {
	case bhKeyWay:
		if c.what != bhV || !w.k.musig {
			return false, "no key path"
		}
		if !yes(t.a, 'b') {
			return false, "not signed by both as one"
		}
	case bhVaultWay, bhStateWay, bhRefundWay:
		if c.what != bhV && c.what != bhE || c.what == bhV && t.way == bhRefundWay {
			return false, "no such way"
		}
		if !yes(t.a, 'u') {
			return false, "the user didn't sign this"
		}
		if !yes(t.b, 'x') {
			return false, "the exchange didn't sign this"
		}
	case bhOwnWay, bhSecretWay:
		owner, other, s := byte('x'), byte('u'), []byte(nil)
		switch c.what {
		case bhR:
			s = c.s.rs
		case bhU:
			owner, other, s = 'u', 'x', c.s.us
		default:
			return false, "no such way"
		}
		if t.way == bhOwnWay {
			if !yes(t.a, owner) {
				return false, "the owner didn't sign this"
			}
			break
		}
		if !bytes.Equal(t.secret, s) {
			return false, "not the secret"
		}
		if !yes(t.a, other) {
			return false, "the other side didn't sign this"
		}
	}
	return true, ""
}

// yes is whether s is who's yes to this very payment.
func (w *bhWorld) yes(t *bhTry, s bhSig, who byte) bool {
	c := t.c
	if s.raw == nil || s.bad || s.who != who || s.v != c.v || s.op != c.op || s.tx != t.tx.TxHash() {
		return false
	}
	return s.way == t.way || t.way != bhKeyWay && s.way != bhKeyWay && w.sameWords(c, s.way, t.way)
}

// sameWords is whether a signature for one way is good for the other: a
// hidden-key vault has both ways of a coin in one script, and a signature
// covers the script. (The two-signature leaf of V and E is one and the same.)
func (w *bhWorld) sameWords(c *bhCoin, a, b bhWay) bool {
	both := func(x bhWay) bool { return x == bhVaultWay || x == bhStateWay }
	if both(a) && both(b) {
		return true
	}
	if !w.k.hidden {
		return false
	}
	if c.what == bhE {
		return (both(a) || a == bhRefundWay) && (both(b) || b == bhRefundWay)
	}
	return false // (R and U: each way has its own signer)
}

// paid is what the rules say comes out of a payment the programs made: the
// user's and the exchange's share.
func (w *bhWorld) paid(v *bhVault, in, user, exch int64) (u, x int64) {
	share := func(part int64) int64 {
		q := new(big.Int).Mul(big.NewInt(part), big.NewInt(in))
		return q.Quo(q, big.NewInt(user+exch)).Int64()
	}
	u = share(user)
	x = in - u
	if u <= 1000+546 { // too small to pay the fee and be worth sending
		return 0, in - 1000
	}
	if !w.k.plain && x > 0 && x <= 546 { // too small to be passed on
		return in - 1000, 0
	}
	return u - 1000, x
}

// ------------------------------------------------------------------ the robot

// witness puts a try's signatures where the script wants them.
func (w *bhWorld) witness(t *bhTry) {
	in := t.tx.TxIn[0]
	if t.way == bhKeyWay {
		in.Witness = wire.TxWitness{t.a.raw}
		return
	}
	p, _ := w.path(t.c, t.way)
	switch t.way {
	case bhVaultWay, bhStateWay, bhRefundWay:
		if t.c.what == bhR || t.c.what == bhU {
			in.Witness = p.AloneWitness(t.a.raw, t.b.raw)
			return
		}
		in.Witness = p.BothWitness(t.a.raw, t.b.raw)
	case bhOwnWay:
		if t.c.what == bhV || t.c.what == bhE {
			in.Witness = p.BothWitness(t.a.raw, nil)
			return
		}
		in.Witness = p.AloneWitness(t.a.raw)
	case bhSecretWay:
		if t.c.what == bhV || t.c.what == bhE {
			in.Witness = p.BothWitness(t.a.raw, t.secret)
			return
		}
		in.Witness = p.AloneWitness(t.a.raw, t.secret)
	}
}

// try sends a payment and compares the network's answer with the rules'.
func (w *bhWorld) try(what string, t *bhTry) (bool, error) {
	if err := w.checkers(t); err != nil {
		return false, err
	}
	w.witness(t)
	ok, why := w.allowed(t)
	err := w.c.Send(t.tx)
	w.tries++
	if ok {
		why = "yes"
	}
	w.seen[fmt.Sprintf("%c %v: %s", t.c.what, t.way, why)]++
	if ok != (err == nil) {
		return ok, fmt.Errorf("block %d: %s of %c (vault %d, gen %d) by the %v way: the rules say %v (%s), the network says %v\n a: %v\n b: %v",
			w.c.Height(), what, t.c.what, t.c.v, t.c.g, t.way, ok, why, err, t.a, t.b)
	}
	if !ok {
		// What nodes don't pass on, a miner may still put in a block.
		if e := w.minerTakes(t); e != nil {
			return ok, fmt.Errorf("block %d: %s of %c by the %v way: the rules say no (%s): %w", w.c.Height(), what, t.c.what, t.way, why, e)
		}
		return false, nil
	}
	w.done++
	w.say("block %d: %s of %c (vault %d, gen %d) by the %v way", w.c.Height()+1, what, t.c.what, t.c.v, t.c.g, t.way)
	w.c.Mine(1)
	for _, in := range t.tx.TxIn {
		if c := w.at[in.PreviousOutPoint]; c != nil {
			c.spent = true
			w.fees += c.sats
		}
	}
	for _, o := range t.tx.TxOut {
		w.fees -= o.Value
	}
	return true, nil
}

// checkers asks the programs' own check of the other side's signature about
// both places of a try: it has to say what the rules say.
func (w *bhWorld) checkers(t *bhTry) error {
	if t.c.what != bhV && t.c.what != bhE || t.extra || t.way > bhRefundWay || t.c.what == bhV && t.way == bhRefundWay {
		return nil
	}
	p, _ := w.path(t.c, t.way)
	for _, x := range []struct {
		who byte
		s   bhSig
		ok  bool
	}{{'u', t.a, p.OkIn(t.tx, 0, nil, p.User, t.a.raw)}, {'x', t.b, p.OkIn(t.tx, 0, nil, p.Exch, t.b.raw)}} {
		if want := w.yes(t, x.s, x.who) && !x.s.loose; x.ok != want {
			return fmt.Errorf("the programs' check of %c's signature for %c by the %v way says %v, the rules %v: %v", x.who, t.c.what, t.way, x.ok, want, x.s)
		}
	}
	return nil
}

// loosely is sign, but for a crook who signs only a part of the payment.
func (w *bhWorld) loosely(s bhSig, tx *wire.MsgTx, c *bhCoin) bhSig {
	v := w.vaults[c.v]
	p, ok := w.path(c, s.way)
	if !ok || s.way == bhKeyWay || s.raw == nil {
		return s
	}
	k := v.uk
	if s.who == 'x' {
		k = v.xk
	}
	kind := []txscript.SigHashType{txscript.SigHashAll, txscript.SigHashNone, txscript.SigHashSingle, txscript.SigHashAll | txscript.SigHashAnyOneCanPay,
		txscript.SigHashNone | txscript.SigHashAnyOneCanPay, txscript.SigHashSingle | txscript.SigHashAnyOneCanPay}[w.r.Intn(6)]
	fetch := p.Fetch()
	hashes := txscript.NewTxSigHashes(tx, fetch)
	if p.Tap != nil {
		h, err := txscript.CalcTapscriptSignaturehash(hashes, kind, tx, 0, fetch, p.Leaf)
		if err != nil {
			return s
		}
		sig, err := schnorr.Sign(k, h)
		if err != nil {
			panic(err)
		}
		s.raw, s.loose = append(sig.Serialize(), byte(kind)), true // (ALL written out is 65 bytes: not the form the programs use)
		return s
	}
	if kind == txscript.SigHashAll {
		return s
	}
	h, err := txscript.CalcWitnessSigHash(p.Ws, hashes, kind, tx, 0, p.Amt)
	if err != nil {
		return s
	}
	raw := rules.EcdsaSig(p.Signer(k), h)
	raw[len(raw)-1] = byte(kind)
	s.raw, s.loose = raw, true
	return s
}

// minerTakes is an error if blocks could hold a refused try after all: only
// the scripts are asked, by the rules for blocks.
func (w *bhWorld) minerTakes(t *bhTry) error {
	c := t.c
	if w.at[c.op] != c || c.spent || t.extra {
		return nil
	}
	seq := t.tx.TxIn[0].Sequence
	if seq&wire.SequenceLockTimeDisabled == 0 && (seq&wire.SequenceLockTimeIsSeconds != 0 || w.c.Height()+1-c.height < int64(seq&wire.SequenceLockTimeMask)) {
		return nil // (the waiting is a rule for blocks too)
	}
	p, ok := w.path(c, t.way)
	if !ok {
		return nil
	}
	const rules = txscript.ScriptBip16 | txscript.ScriptVerifyDERSignatures | txscript.ScriptStrictMultiSig | txscript.ScriptVerifyCheckLockTimeVerify |
		txscript.ScriptVerifyCheckSequenceVerify | txscript.ScriptVerifyWitness | txscript.ScriptVerifyTaproot
	fetch := txscript.NewCannedPrevOutputFetcher(p.PkScript, c.sats)
	vm, err := txscript.NewEngine(p.PkScript, t.tx, 0, rules, nil, txscript.NewTxSigHashes(t.tx, fetch), c.sats, fetch)
	if err == nil {
		err = vm.Execute()
	}
	if err == nil {
		return fmt.Errorf("a miner could put it in a block\n a: %v\n b: %v", t.a, t.b)
	}
	return nil
}

func (w *bhWorld) live(what string) (all []*bhCoin) {
	for _, c := range w.coins {
		if !c.spent && strings.IndexByte(what, c.what) >= 0 {
			all = append(all, c)
		}
	}
	return all
}

// owns puts a payment's outputs on the list, and checks the amounts of the
// ones the programs made.
func (w *bhWorld) owns(tx *wire.MsgTx, want map[byte]int64, kind func(i int, o *wire.TxOut) *bhCoin) error {
	got := map[byte]int64{}
	for i, o := range tx.TxOut {
		c := kind(i, o)
		if c == nil {
			return fmt.Errorf("output %d of %v goes to nobody the rules know", i, tx.TxHash())
		}
		n := w.coin(c.what, c.v, c.g, c.s, wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i)}, o.Value)
		got[n.what] += o.Value
	}
	for what, sats := range want {
		if got[what] != sats {
			return fmt.Errorf("%c gets %d, by the rules it's %d (of %v)", what, got[what], sats, want)
		}
		delete(got, what)
	}
	for what, sats := range got {
		return fmt.Errorf("%c gets %d, by the rules nothing (of %v)", what, sats, want)
	}
	return nil
}

// after is what a payment of the programs leads to.
func (w *bhWorld) after(v int, kind byte, g *rules.Vgen, b *bhBal, tx *wire.MsgTx) error {
	V := w.vaults[v]
	script := func(i int, o *wire.TxOut) *bhCoin {
		switch s := o.PkScript; {
		case bytes.Equal(s, V.d.UserPay) || bytes.Equal(s, V.d.UserAnchor) || bytes.Equal(s, V.d.UserSweep):
			return &bhCoin{what: bhUser, v: v}
		case bytes.Equal(s, V.d.ExchPay):
			return &bhCoin{what: bhExch, v: v}
		case kind == 'e' && i == 0:
			return &bhCoin{what: bhE, v: v, g: g.Num}
		case kind == 'X' && bytes.Equal(s, b.p.R.Pk):
			return &bhCoin{what: bhR, v: v, g: g.Num, s: b}
		case kind == 'U' && bytes.Equal(s, b.p.U.Pk):
			return &bhCoin{what: bhU, v: v, g: g.Num, s: b}
		}
		return nil
	}
	want := map[byte]int64{}
	put := func(what byte, n int64) {
		if n > 0 {
			want[what] += n
		}
	}
	amt := g.VaultAmt
	e := amt - 1000
	if !w.k.plain {
		e -= 2 * 330
	}
	switch kind {
	case 'e':
		put(bhE, e)
		if !w.k.plain {
			put(bhUser, 330)
			put(bhExch, 330)
		}
	case 'r':
		u, x := w.paid(V, e, g.UserDep, g.ExchDep)
		put(bhUser, u)
		put(bhExch, x)
	case 'X':
		u, x := w.paid(V, e, b.p.UserSats, b.p.ExchSats)
		put(bhUser, u)
		put(bhR, x)
	case 'U':
		u, x := w.paid(V, e, b.p.UserSats, b.p.ExchSats)
		put(bhU, u)
		put(bhExch, x)
	case 's':
		u, x := w.paid(V, amt, b.p.UserSats, b.p.ExchSats)
		put(bhUser, u)
		put(bhExch, x)
	}
	return w.owns(tx, want, script)
}

// ours is a payment the programs would make, spending c, or nil.
func (w *bhWorld) ours(c *bhCoin) (tx *wire.MsgTx, way bhWay, kind byte, b *bhBal) {
	v := w.vaults[c.v]
	switch c.what {
	case bhV:
		g := v.gens[c.g]
		if w.r.Intn(3) > 0 {
			return g.ExitTx, bhVaultWay, 'e', nil
		}
		b = v.bals[w.r.Intn(len(v.bals))]
		if b.g != c.g {
			return g.ExitTx, bhVaultWay, 'e', nil
		}
		way = bhVaultWay
		if w.k.musig {
			way = bhKeyWay
		}
		return v.d.SettleTx(g, b.p), way, 's', b
	case bhE:
		g := v.gens[c.g]
		var of []*bhBal
		for _, b := range v.bals {
			if b.g == c.g {
				of = append(of, b)
			}
		}
		if len(of) == 0 || w.r.Intn(4) == 0 {
			return g.RefundTx, bhRefundWay, 'r', nil
		}
		b = of[w.r.Intn(len(of))]
		if w.r.Intn(2) == 0 {
			return b.p.Etx, bhStateWay, 'X', b
		}
		return b.p.Utx, bhStateWay, 'U', b
	}
	return nil, 0, 0, nil
}

// play is n moves.
func (w *bhWorld) play(n int) error {
	for i := 0; i < n; i++ {
		if err := w.move(); err != nil {
			return err
		}
	}
	return w.empty()
}

func (w *bhWorld) move() error {
	switch w.r.Intn(12) {
	case 0: // time passes: any amount, or to the block before something opens
		n := 1 + w.r.Intn(3)
		if l := w.live("ERU"); len(l) > 0 && w.r.Intn(3) > 0 {
			c := l[w.r.Intn(len(l))]
			need := w.vaults[c.v].d2
			if c.what == bhE {
				need = w.vaults[c.v].delay
			}
			n = max(1, int(c.height+need-w.c.Height())-1-w.r.Intn(2))
		}
		w.c.Mine(n)
		return nil
	case 1, 2: // a trade
		l := w.live("V")
		if len(l) == 0 {
			return w.open()
		}
		c := l[w.r.Intn(len(l))]
		user := w.some(c.sats)
		w.balance(c.v, user, c.sats-user)
		return nil
	case 3: // the exchange adds coins
		l := w.live("V")
		if len(l) == 0 || w.r.Intn(3) > 0 || len(w.vaults[l[0].v].gens) > 4 {
			return nil
		}
		return w.add(l[w.r.Intn(len(l))])
	}
	// A try at some coin: mostly one that's there.
	all := w.live("VERU")
	if len(all) == 0 {
		return w.open()
	}
	if w.r.Intn(16) == 0 {
		all = w.coins
	}
	c := all[w.r.Intn(len(all))]
	if strings.IndexByte("VERU", c.what) < 0 {
		return nil
	}
	return w.attempt(c)
}

// add has the exchange put coins into a vault, as the programs do.
func (w *bhWorld) add(c *bhCoin) error {
	v := w.vaults[c.v]
	g := v.gens[c.g]
	last := v.bals[len(v.bals)-1]
	if last.g != c.g {
		return nil
	}
	sats := 1000 + w.some(10*basics.Unit)
	coin := w.key()
	pay := nodes.P2wpkh(coin.PubKey().SerializeCompressed())
	have := sats + 1000 + w.some(5000)
	in := talk.SpliceIn{Op: w.c.Give(pay, have), Amt: have, Script: pay}
	w.given += have
	own := w.coin(bhExch, c.v, 0, nil, in.Op, have)
	tx, fetch, err := v.d.BuildSplice(g, []talk.SpliceIn{in}, v.d.ExchPay, sats)
	if err != nil {
		return err
	}
	tx.LockTime = rules.SpliceNumber()
	if err := v.d.CheckSplice(g, tx, sats); err != nil {
		return err
	}
	t := &bhTry{tx: tx, c: c, way: bhVaultWay, extra: true}
	if w.k.musig {
		t.way = bhKeyWay
		t.a = w.together(c, tx, fetch)
	} else {
		t.a, t.b = w.sign('u', c.v, tx, 0, fetch, c, bhVaultWay), w.sign('x', c.v, tx, 0, fetch, c, bhVaultWay)
	}
	hashes := txscript.NewTxSigHashes(tx, fetch)
	if tx.TxIn[1].Witness, err = txscript.WitnessSignature(tx, hashes, 1, have, pay, txscript.SigHashAll, coin, true); err != nil {
		return err
	}
	ok, err := w.try("adding coins", t)
	if err != nil {
		return err
	}
	if !ok || !own.spent {
		return fmt.Errorf("the network didn't take coins for a vault")
	}
	for i, o := range tx.TxOut[1:] {
		w.coin(bhExch, c.v, 0, nil, wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i + 1)}, o.Value)
	}
	w.gen(c.v, wire.OutPoint{Hash: tx.TxHash()}, c.sats+sats, g.UserDep, g.ExchDep+sats)
	w.balance(c.v, last.p.UserSats, last.p.ExchSats+sats)
	return nil
}

// together is the one signature both sides make with MuSig2.
func (w *bhWorld) together(c *bhCoin, tx *wire.MsgTx, fetch txscript.PrevOutputFetcher) bhSig {
	v := w.vaults[c.v]
	if fetch == nil {
		fetch = txscript.NewCannedPrevOutputFetcher(v.d.VaultScript(c.g), c.sats)
	}
	ks, err := v.d.VaultSpend(tx, 0, fetch)
	if err != nil {
		panic(err)
	}
	raw, err := rules.MusigBoth(ks, v.uk, v.xk)
	if err != nil {
		panic(err)
	}
	s := bhSig{who: 'b', v: c.v, op: c.op, way: bhKeyWay, tx: tx.TxHash(), raw: raw}
	w.keep(s)
	return s
}

// attempt is one try at c: a payment of the programs, or a changed one, by a
// crook with one side's key (or none) and every signature there is.
func (w *bhWorld) attempt(c *bhCoin) error {
	v := w.vaults[c.v]
	crook := []byte{'u', 'x', 0}[w.r.Intn(3)]
	tx, way, kind, b := w.ours(c)
	// Now and then both sides sign whatever it is.
	agreed := (kind == 's' || c.what == bhE) && w.r.Intn(6) == 0
	t := &bhTry{c: c, way: way}
	what := map[byte]string{'e': "exit", 'r': "pay-back", 'X': "the exchange's balance", 'U': "the user's balance", 's': "settlement"}[kind]
	mine := false // the crook's own payment
	if tx == nil {
		// R or U: whoever may take it, takes it wherever it likes.
		mine = true
		way = []bhWay{bhOwnWay, bhSecretWay}[w.r.Intn(2)]
		t.way, what = way, "a sweep"
		tx = wire.NewMsgTx(2)
		tx.AddTxIn(wire.NewTxIn(&c.op, nil, nil))
		tx.AddTxOut(wire.NewTxOut(max(c.sats-1000, 0), w.wallet()))
		if way == bhOwnWay {
			tx.TxIn[0].Sequence = uint32(v.d2)
		} else {
			t.secret = c.s.rs
			if c.what == bhU {
				t.secret = c.s.us
			}
		}
		// Mostly by the one it's for.
		if w.r.Intn(4) > 0 {
			crook = 'u'
			if (c.what == bhR) == (way == bhOwnWay) {
				crook = 'x'
			}
		}
	} else {
		tx = tx.Copy()
	}
	// Something is changed, or nothing.
	switch w.r.Intn(16) {
	case 0: // more for somebody
		mine = true
		tx.TxOut[w.r.Intn(len(tx.TxOut))].PkScript = w.wallet()
	case 1:
		mine = true
		tx.TxIn[0].Sequence = []uint32{0, 1, uint32(v.d2 - 1), uint32(v.d2), uint32(v.delay - 1), uint32(v.delay), uint32(v.delay + 1),
			wire.MaxTxInSequenceNum, wire.SequenceLockTimeDisabled | uint32(v.delay), wire.SequenceLockTimeIsSeconds | uint32(v.delay)}[w.r.Intn(10)]
	case 2: // another way in
		t.way = bhWay(w.r.Intn(6))
	case 3:
		if t.secret != nil {
			t.secret, _ = w.secret()
			if l := v.bals; w.r.Intn(2) == 0 { // another balance's secret
				t.secret = l[w.r.Intn(len(l))].rs
			}
			if w.r.Intn(4) == 0 {
				t.secret = nil
			}
		}
	case 4: // a payment meant for another coin of the vault
		if g := v.gens[w.r.Intn(len(v.gens))]; c.what == bhV || c.what == bhE {
			mine = true
			tx = []*wire.MsgTx{g.ExitTx, g.RefundTx, v.bals[w.r.Intn(len(v.bals))].p.Etx, v.bals[w.r.Intn(len(v.bals))].p.Utx}[w.r.Intn(4)].Copy()
			tx.TxIn[0].PreviousOutPoint = c.op
		}
	case 5: // it all goes to the crook
		mine = true
		tx.TxOut = []*wire.TxOut{wire.NewTxOut(max(c.sats-1000, 0), w.wallet())}
	}
	var in int64
	for _, o := range tx.TxOut {
		in += o.Value
	}
	if in > c.sats-int64(400) || in <= 0 || tx.SerializeSizeStripped() < 65 {
		return nil // (more than there is, or too small: nothing about the vault)
	}
	t.tx = tx
	id := tx.TxHash()
	// The signatures: the crook's own for exactly this; the other side's only
	// if it ever gave it, else any old one.
	find := func(who byte) bhSig {
		if t.way == bhKeyWay && agreed && w.k.musig && c.what == bhV {
			return w.together(c, tx, nil)
		}
		if who == crook || agreed {
			if s := w.sign(who, c.v, tx, 0, nil, c, t.way); s.raw != nil && w.r.Intn(12) > 0 {
				if w.r.Intn(16) == 0 {
					return w.loosely(s, tx, c)
				}
				return s
			}
		}
		var any []bhSig
		for _, s := range w.sigs {
			if s.op == c.op && s.tx == id && (s.who == who || s.who == 'b' && t.way == bhKeyWay) {
				if w.r.Intn(12) > 0 {
					return s
				}
			}
			if s.v == c.v || w.r.Intn(4) == 0 {
				any = append(any, s)
			}
		}
		if len(any) == 0 || w.r.Intn(20) == 0 {
			return bhSig{}
		}
		return any[w.r.Intn(len(any))]
	}
	switch t.way {
	case bhOwnWay, bhSecretWay:
		who := byte('u')
		if (c.what == bhR) == (t.way == bhOwnWay) {
			who = 'x'
		}
		if w.r.Intn(12) == 0 && crook != 0 {
			who = crook
		}
		t.a = find(who)
	case bhKeyWay:
		t.a = find([]byte{'u', 'x'}[w.r.Intn(2)])
	default:
		t.a, t.b = find('u'), find('x')
		if w.r.Intn(24) == 0 {
			t.a, t.b = t.b, t.a
		}
	}
	for _, s := range []*bhSig{&t.a, &t.b} {
		if s.raw != nil && w.r.Intn(24) == 0 {
			s.raw = append([]byte(nil), s.raw...)
			s.bad = true
			at := w.r.Intn(len(s.raw))
			if w.r.Intn(4) == 0 {
				at = len(s.raw) - 1
			}
			s.raw[at] ^= 1 << w.r.Intn(8)
		}
	}
	ok, err := w.try(what, t)
	if err != nil || !ok {
		return err
	}
	for _, s := range []bhSig{t.a, t.b} {
		if !s.loose {
			w.keep(s)
		}
	}
	if !mine && kind != 0 {
		return w.after(c.v, kind, v.gens[c.g], b, tx)
	}
	for i, o := range tx.TxOut {
		w.coin(bhCrook, c.v, 0, nil, wire.OutPoint{Hash: id, Index: uint32(i)}, o.Value)
	}
	return nil
}

// empty takes every vault apart, one step at a time: each step is refused a
// block too early and taken in the block the rules say. Then every coin has to
// be somewhere.
func (w *bhWorld) empty() error {
	for round := 0; ; round++ {
		l := w.live("VERU")
		if len(l) == 0 {
			break
		}
		if round > 1000 {
			return fmt.Errorf("a vault can't be emptied")
		}
		c := l[0]
		v := w.vaults[c.v]
		tx, way, kind, b := (*wire.MsgTx)(nil), bhOwnWay, byte(0), (*bhBal)(nil)
		if c.what == bhV {
			tx, way, kind = v.gens[c.g].ExitTx, bhVaultWay, 'e'
		} else if c.what == bhE {
			tx, way, kind, b = w.ours(c)
		} else {
			if c.sats <= 1500 { // not worth its fee
				c.spent = true
				w.fees += c.sats
				continue
			}
			tx = wire.NewMsgTx(2)
			tx.AddTxIn(wire.NewTxIn(&c.op, nil, nil))
			tx.TxIn[0].Sequence = uint32(v.d2)
			tx.AddTxOut(wire.NewTxOut(c.sats-1000, w.wallet()))
		}
		t := func() *bhTry {
			t := &bhTry{tx: tx.Copy(), c: c, way: way}
			if way == bhOwnWay {
				who := byte('u')
				if c.what == bhR {
					who = 'x'
				}
				t.a = w.sign(who, c.v, t.tx, 0, nil, c, way)
			} else {
				t.a, t.b = w.sign('u', c.v, t.tx, 0, nil, c, way), w.sign('x', c.v, t.tx, 0, nil, c, way)
			}
			return t
		}
		if need := w.needs(c, way); need > 0 {
			if n := c.height + need - 2 - w.c.Height(); n > 0 {
				w.c.Mine(int(n))
			}
			if w.c.Height()+1-c.height < need {
				if ok, err := w.try("too early", t()); err != nil || ok {
					return fmt.Errorf("a block too early: %v %v", ok, err)
				}
				w.c.Mine(1)
			}
		}
		x := t()
		ok, err := w.try("the last step", x)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("the rules say no to the way out of %c (vault %d)", c.what, c.v)
		}
		if kind != 0 {
			if err := w.after(c.v, kind, v.gens[c.g], b, x.tx); err != nil {
				return err
			}
			continue
		}
		w.coin(bhCrook, c.v, 0, nil, wire.OutPoint{Hash: x.tx.TxHash()}, c.sats-1000)
	}
	var there int64
	for _, c := range w.coins {
		if !c.spent {
			there += c.sats
		}
	}
	if there+w.fees != w.given {
		return fmt.Errorf("%d sats went in, %d are there and %d went in fees", w.given, there, w.fees)
	}
	return nil
}

// ------------------------------------------------------------------ running it

// bhHammer plays games until the time is up.
func bhHammer(long time.Duration, seed int64, game func(seed int64) (moves, done int64, err error)) (games, moves, done int64, err error) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var next, stop atomic.Int64
	end := time.Now().Add(long)
	for p := 0; p < runtime.GOMAXPROCS(0); p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(end) && stop.Load() == 0 {
				s := seed + next.Add(1)
				var m, d int64
				var e error
				func() {
					defer func() {
						if x := recover(); x != nil {
							e = fmt.Errorf("it panicked: %v\n%s", x, stackOf())
						}
					}()
					m, d, e = game(s)
				}()
				mu.Lock()
				games, moves, done = games+1, moves+m, done+d
				if e != nil && err == nil {
					err = fmt.Errorf("seed %d: %w", s, e)
					stop.Store(1)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return
}

func stackOf() string {
	b := make([]byte, 8<<10)
	return string(b[:runtime.Stack(b, false)])
}

// bhSeen counts the rules' answers in all games.
type bhSeen struct {
	mu sync.Mutex
	n  map[string]int64
}

func (s *bhSeen) add(m map[string]int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n == nil {
		s.n = map[string]int64{}
	}
	for k, n := range m {
		s.n[k] += n
	}
}

func (s *bhSeen) String() string {
	var l []string
	for k, n := range s.n {
		l = append(l, fmt.Sprintf("%-60s %d", k, n))
	}
	sort.Strings(l)
	return strings.Join(l, "\n")
}

func bhRules(k bhKind, seen *bhSeen) func(int64) (int64, int64, error) {
	return func(seed int64) (int64, int64, error) {
		w, err := newBHWorld(k, seed)
		if err != nil {
			return 0, 0, err
		}
		if err = w.play(120); err != nil {
			err = fmt.Errorf("%w\nbefore that:\n %s", err, strings.Join(w.log[max(0, len(w.log)-25):], "\n "))
		}
		seen.add(w.seen)
		return w.tries, w.done, err
	}
}

func TestBitcoinHammerRules(t *testing.T) {
	for _, k := range bhKinds() {
		k := k
		t.Run(k.name, func(t *testing.T) {
			if os.Getenv("CASTLEKEEP_HAMMER") == "" {
				t.Parallel()
			}
			var seen bhSeen
			games, moves, done, err := bhHammer(hamLong(t), time.Now().UnixNano(), bhRules(k, &seen))
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d games, %d tries, %d of them taken", games, moves, done)
			if os.Getenv("CASTLEKEEP_HAMMER") != "" {
				t.Logf("what the rules said:\n%s", &seen)
			}
			if games == 0 || done < moves/20 {
				t.Fatal("hardly anything happened")
			}
		})
	}
}
