package main

// The watchtower as its own program ("go run . watchtower"). It keeps
// watching the chains for a user while their wallet is closed.
//
// It holds no key that can move the user's coins. After every trade the
// wallet hands it transactions signed in advance that can only pay the user:
//
//   - Bitcoin/Litecoin, for each revoked state: the penalty sweep that takes
//     the exchange's share of that state with the exchange's revocation
//     secret, already signed by the user. Sent if the exchange publishes the
//     old state. (The exchange can take that share itself after D2 blocks,
//     6 on Bitcoin, about an hour on signet, so this can't wait for the
//     user to come back.)
//   - Bitcoin/Litecoin, for each generation: the user's copy of the newest
//     state, signed by both, when it pays the user more than their deposit.
//     Sent if an exit request confirms and nobody has published a state.
//     The wallet gives the watchtower each new state BEFORE it hands the
//     exchange its secret for the old one (utxoAgree), so the watchtower never
//     holds a state the exchange could punish.
//   - EVM chains: the newest state with both signatures. Anyone may submit
//     it to the contract during an exit window; the watchtower pays the gas
//     from its own small fee wallet (its only key).
//
// Limits: it sees the user's vault transactions and amounts (a real one would
// get them encrypted until needed), and the transactions signed in advance
// have the flat test fee, so it can't speed them up.
//
// Test networks only. Not audited.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// ------------------------------------------------------------------ messages

// TowerGen is one generation of a Bitcoin/Litecoin vault (one exit request).
type TowerGen struct {
	ExitTxid    string    // the generation's exit request
	LatestIndex int       // the newest state of this generation
	Latest      string    // the user's copy of that state signed by both (hex); "" if it doesn't pay the user more than their deposit
	Agreed      int       `json:",omitempty"` // the states the wallet has agreed to, counted from 0: the newest one's number plus 1. A state it was only offered isn't one yet (0: a wallet that doesn't say)
	Marks       [2][]byte // the wallet's own marks on its newest state and on Agreed: so it recognises what it said itself (towerMarks)
	Sent        string    `json:",omitempty"` // the watchtower's own note: what it published
}

// TowerBreach is one revoked state and the penalty sweep for it.
type TowerBreach struct {
	Index     int
	StateTxid string // the exchange's copy of the revoked state
	Sweep     string // takes the exchange's share with its revocation secret and pays the user (hex, signed)
	Sent      string `json:",omitempty"` // the watchtower's own note: the sweep it sent
}

type TowerUTXOVault struct {
	Chain, VaultID string
	Gens           []*TowerGen
	Breaches       []*TowerBreach
	Done           bool // settled, claimed or swept: nothing left to watch
}

type TowerEVMVault struct {
	Chain, VaultID, Contract string
	PQ                       bool `json:",omitempty"` // on CastleVaultPQ: the signatures are one-time hash-based ones (vault_eth_quantum.go)
	Index                    int
	UserSats                 int64
	UserSig, ExchSig         []byte
	Done                     bool
	Pend                     string `json:",omitempty"` // the watchtower's submission waiting for a block
	Note                     string `json:",omitempty"` // its last problem, so it's only reported once
}

// TowerUpdate is everything a wallet's watchtower needs. The first update
// registers the wallet with its token; later ones must bring the same token.
type TowerUpdate struct {
	Wallet, Token, Name string
	UTXO                []*TowerUTXOVault
	EVM                 []*TowerEVMVault
}

type TowerAuth struct{ Wallet, Token string }

type TowerStatus struct {
	Vaults    int           // vaults it is watching for this wallet
	Ready     int           // transactions and states it holds ready to send
	LastCheck int64         // unix time of its last look at the chains (0: not yet)
	Chains    []string      // the chains it watches
	FeeAddr   string        // its fee address on the EVM chains
	FeeLow    []string      // EVM chains where it has too little for fees
	Events    []string      // what it did for this wallet, newest last
	Newest    []TowerNewest `json:",omitempty"` // the Bitcoin and Litecoin states it has (wallet_catchup.go)
}

// TowerNewest is the newest state the watchtower has of one vault output.
type TowerNewest struct {
	Exit   string // the exit request it follows
	Index  int
	State  string // the transaction it would publish ("" if the state doesn't pay the user more than the deposit)
	Agreed int    `json:",omitempty"` // (TowerGen)
	Marks  [2][]byte
}

// ------------------------------------------------------------------ the watchtower

type towerChain struct {
	id      string
	cfg     UTXOConfig
	c       *chainConn
	checked int64 // the height it last looked at
}

type towerEVM struct {
	id, ticker string
	c          *EthEngine
	public     bool
	known      map[string]knownCode // contracts looked at (isVaults)
}

// isVaults: addr has the code of the vault contract. Wallets name the
// contract their vault is on, and the watchtower believes no other one (nor
// pays gas for it). (t.mu held.)
func (te *towerEVM) isVaults(addr string, pq bool) bool {
	key, bin := strings.ToLower(addr), te.c.vaultBin()
	if pq {
		key, bin = "q"+key, castleVaultPQBin
	}
	k, ok := te.known[key]
	if ok && (k.yes || time.Since(k.at) < time.Hour) {
		return k.yes
	}
	yes := te.c.codeIs(addr, bin)
	if !yes {
		if _, err := te.c.callStr("eth_getCode", addr, "latest"); err != nil {
			return false // the node isn't answering: ask again next time
		}
	}
	if te.known == nil || len(te.known) > 1000 {
		te.known = map[string]knownCode{}
	}
	te.known[key] = knownCode{yes, time.Now()}
	return yes
}

type knownCode struct {
	yes bool
	at  time.Time
}

type towerWallet struct {
	Name      string
	TokenHash string
	UTXO      map[string]*TowerUTXOVault // by chain/vault
	EVM       map[string]*TowerEVMVault
	Events    []string
}

func (tw *towerWallet) log(f string, a ...any) {
	tw.Events = append(tw.Events, time.Now().Format("2006-01-02 15:04")+"  "+fmt.Sprintf(f, a...))
	if n := len(tw.Events); n > 200 {
		tw.Events = tw.Events[n-200:]
	}
}

// Tower is the watchtower program.
type Tower struct {
	mu        sync.Mutex
	chains    map[string]*towerChain
	evm       map[string]*towerEVM
	key       *btcec.PrivateKey // its fee key on the EVM chains: it never holds user coins
	addr      string
	wallets   map[string]*towerWallet // by wallet account
	lastCheck time.Time
	failed    map[string]string // txid -> last refusal, so each is reported once

	file, saveErr string
	lastSaved     []byte
	daily         dailyCopies // daily copies of its file (app_save_daily.go)

	// shared mode (app_shared.go): its page lists every wallet, so it needs the admin token
	shared     bool
	adminToken string // saved
	guard      *guard // limits (app_limits.go)

	backups  map[string]*backupRec  // encrypted wallet backups by id (watchtower_backup.go); saved
	accounts map[string]*accountRec // browser wallets' accounts by lower-case username (watchtower_accounts.go); saved
}

// towerFeeMin is what the watchtower wants on an EVM chain to pay for a
// submission (about 100,000 gas; plenty on the test networks).
const towerFeeMin = unit / 100

func NewTower(cfgs map[string]UTXOConfig, rpc map[string]string) (*Tower, error) {
	k, _ := btcec.NewPrivateKey()
	t := &Tower{chains: map[string]*towerChain{}, evm: map[string]*towerEVM{}, key: k, addr: ethAddress(k),
		wallets: map[string]*towerWallet{}, failed: map[string]string{}}
	for id, cfg := range cfgs {
		c, err := dialChain(rpc[id])
		if err != nil {
			return nil, err
		}
		t.chains[id] = &towerChain{id: id, cfg: cfg, c: c, checked: -1}
	}
	return t, nil
}

// AttachEVM lets the watchtower submit states on an EVM chain. It returns
// its fee address there (the same on every EVM chain).
func (t *Tower) AttachEVM(chain string, ep EthEndpoint) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	ticker := "ETH"
	if c, ok := evmByID(chain); ok {
		ticker = c.Ticker
	}
	te := &towerEVM{id: chain, ticker: ticker, c: newEthLight(ep), public: ep.Public}
	te.c.signer = func(a string) *btcec.PrivateKey {
		if strings.EqualFold(a, t.addr) {
			return t.key
		}
		return nil
	}
	te.c.sender = t.addr
	t.evm[chain] = te
	if chain == "eth" {
		t.attachUSD(te, ep) // chain_evm_dollars.go
	}
	return t.addr
}

// FeeAddress is where the watchtower's fees on the EVM chains come from.
func (t *Tower) FeeAddress() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.addr
}

func (t *Tower) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/v1/tower/update", func(w http.ResponseWriter, r *http.Request) {
		from := addrOf(r)
		handle(func(u TowerUpdate) (TowerStatus, error) { return t.updateFrom(from, u) })(w, r)
	})
	m.Handle("/v1/tower/status", handle(t.status))
	m.Handle("/v1/tower/forget", handle(t.forget))
	m.Handle("/v1/tower/view", adminOnly(t.adminOK, handle(func(empty) (TowerView, error) { return t.View(), nil })))
	m.Handle("/v1/tower/account", adminOnly(t.adminOK, handle(t.accountAdmin))) // watchtower_accounts.go
	t.backupHandlers(m)
	t.accountHandlers(m) // watchtower_accounts.go
	return perAddress(t.limits, m)
}

func tokenHash(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// wallet finds a wallet's record and checks its token. A wallet the
// watchtower hasn't seen is registered when register is set. (t.mu held.)
func (t *Tower) wallet(a TowerAuth, register bool) (*towerWallet, error) {
	if a.Wallet == "" || len(a.Wallet) > 64 || len(a.Token) < 32 || len(a.Token) > 128 {
		return nil, userErr("Bad wallet id or token.")
	}
	tw := t.wallets[a.Wallet]
	if tw == nil {
		if !register {
			return nil, nil
		}
		tw = &towerWallet{TokenHash: tokenHash(a.Token), UTXO: map[string]*TowerUTXOVault{}, EVM: map[string]*TowerEVMVault{}}
		t.wallets[a.Wallet] = tw
		tw.log("Started watching for this wallet")
		return tw, nil
	}
	if subtle.ConstantTimeCompare([]byte(tw.TokenHash), []byte(tokenHash(a.Token))) != 1 {
		return nil, userErr("Wrong token for this wallet: the watchtower only takes updates from the wallet that signed up with it.")
	}
	return tw, nil
}

func (t *Tower) update(u TowerUpdate) (TowerStatus, error) { return t.updateFrom("", u) }

// updateFrom is update for a request from an address (for the limits on a
// shared watchtower; "" is this computer).
func (t *Tower) updateFrom(from string, u TowerUpdate) (TowerStatus, error) {
	// Check everything before changing anything.
	for _, v := range u.UTXO {
		if err := checkTowerUTXO(v); err != nil {
			return TowerStatus{}, err
		}
	}
	for _, v := range u.EVM {
		if err := checkTowerEVM(v); err != nil {
			return TowerStatus{}, err
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	known, err := t.wallet(TowerAuth{u.Wallet, u.Token}, false)
	if err != nil {
		return TowerStatus{}, err
	}
	if err := t.towerRoom(known, u); err != nil {
		return TowerStatus{}, err
	}
	if known == nil && t.shared && t.guard != nil {
		if err := t.guard.newAddress(from, len(t.wallets), "wallet"); err != nil {
			return TowerStatus{}, err
		}
	}
	tw, err := t.wallet(TowerAuth{u.Wallet, u.Token}, true)
	if err != nil {
		return TowerStatus{}, err
	}
	if validName(u.Name) {
		tw.Name = u.Name
	}
	for _, v := range u.UTXO {
		mergeTowerUTXO(tw, v)
	}
	for _, v := range u.EVM {
		mergeTowerEVM(tw, v)
	}
	t.save()
	return t.statusFor(tw), nil
}

func (t *Tower) status(a TowerAuth) (TowerStatus, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tw, err := t.wallet(a, false)
	if err != nil {
		return TowerStatus{}, err
	}
	if tw == nil {
		return TowerStatus{}, userErr("This watchtower doesn't know that wallet yet.")
	}
	return t.statusFor(tw), nil
}

// forget drops everything the watchtower holds for a wallet (the wallet
// stops using it). Unknown wallets are fine: there is nothing to forget.
func (t *Tower) forget(a TowerAuth) (empty, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tw, err := t.wallet(a, false)
	if err != nil || tw == nil {
		return empty{}, err
	}
	delete(t.wallets, a.Wallet)
	t.save()
	return empty{}, nil
}

func checkTowerUTXO(v *TowerUTXOVault) error {
	if v == nil || v.Chain == "" || v.VaultID == "" || len(v.VaultID) > 64 || len(v.Gens) > 1000 || len(v.Breaches) > 100000 {
		return userErr("A vault in the update is malformed.")
	}
	for _, g := range v.Gens {
		if g == nil {
			return userErr("A vault generation in the update is empty.")
		}
		exit, err := chainhash.NewHashFromStr(g.ExitTxid)
		if err != nil {
			return userErr("A vault generation has a bad exit request id.")
		}
		if len(g.Marks[0])+len(g.Marks[1]) > 64 {
			return userErr("A vault generation's marks are too long.")
		}
		if g.Latest == "" {
			continue
		}
		tx, err := parseTxHex(g.Latest)
		if err != nil || len(tx.TxIn) != 1 || tx.TxIn[0].PreviousOutPoint != (wire.OutPoint{Hash: *exit, Index: 0}) {
			return userErr("State #%d doesn't spend its exit request.", g.LatestIndex)
		}
	}
	for _, b := range v.Breaches {
		if b == nil {
			return userErr("A revoked state in the update is empty.")
		}
		st, err := chainhash.NewHashFromStr(b.StateTxid)
		if err != nil {
			return userErr("Revoked state #%d has a bad id.", b.Index)
		}
		tx, err := parseTxHex(b.Sweep)
		if err != nil || len(tx.TxIn) != 1 || tx.TxIn[0].PreviousOutPoint.Hash != *st {
			return userErr("The penalty sweep for state #%d doesn't spend that state.", b.Index)
		}
	}
	return nil
}

func checkTowerEVM(v *TowerEVMVault) error {
	n := 65
	if v != nil && v.PQ {
		n = pqSigLen
	}
	if v == nil || !isEVM(v.Chain) || len(v.UserSig) != n || len(v.ExchSig) != n || v.Index < 0 || v.UserSats < 0 {
		return userErr("An EVM vault in the update is malformed.")
	}
	if _, ok := vaultNumber(v.VaultID); !ok {
		return userErr("An EVM vault in the update has a bad number.")
	}
	if v.Contract != "" && !evmAddrRe.MatchString(v.Contract) {
		return userErr("An EVM vault in the update has a bad contract address.")
	}
	return nil
}

// mergeTowerUTXO adds what's new. A generation's newest state only ever moves
// forward (an update can never bring back an older state), and penalty sweeps
// are only ever added.
func mergeTowerUTXO(tw *towerWallet, in *TowerUTXOVault) {
	key := in.Chain + "/" + in.VaultID
	have := tw.UTXO[key]
	if have == nil {
		have = &TowerUTXOVault{Chain: in.Chain, VaultID: in.VaultID}
		tw.UTXO[key] = have
	}
	for _, g := range in.Gens {
		var old *TowerGen
		for _, h := range have.Gens {
			if h.ExitTxid == g.ExitTxid {
				old = h
			}
		}
		if old == nil {
			have.Gens = append(have.Gens, &TowerGen{ExitTxid: g.ExitTxid, LatestIndex: g.LatestIndex, Latest: g.Latest, Agreed: g.Agreed, Marks: g.Marks})
			continue
		}
		if old.Sent == "" && g.LatestIndex >= old.LatestIndex {
			old.LatestIndex, old.Latest, old.Marks[0] = g.LatestIndex, g.Latest, g.Marks[0]
		}
		if g.Agreed == 0 || g.Agreed > old.Agreed {
			old.Agreed, old.Marks[1] = g.Agreed, g.Marks[1]
		}
	}
	known := map[string]bool{}
	for _, b := range have.Breaches {
		known[b.StateTxid] = true
	}
	for _, b := range in.Breaches {
		if !known[b.StateTxid] {
			have.Breaches = append(have.Breaches, &TowerBreach{Index: b.Index, StateTxid: b.StateTxid, Sweep: b.Sweep})
			known[b.StateTxid] = true
		}
	}
	have.Done = have.Done || in.Done
}

// towerEVMKey names an EVM vault in a wallet's record (the two contracts
// number their vaults separately).
func towerEVMKey(v *TowerEVMVault) string {
	if v.PQ {
		return v.Chain + "/q" + v.VaultID
	}
	return v.Chain + "/" + v.VaultID
}

func mergeTowerEVM(tw *towerWallet, in *TowerEVMVault) {
	key := towerEVMKey(in)
	have := tw.EVM[key]
	if have == nil {
		have = &TowerEVMVault{Chain: in.Chain, VaultID: in.VaultID, PQ: in.PQ, Index: -1}
		tw.EVM[key] = have
	}
	if have.Contract == "" {
		have.Contract = in.Contract
	}
	if in.Index >= have.Index {
		have.Index, have.UserSats, have.UserSig, have.ExchSig = in.Index, in.UserSats, in.UserSig, in.ExchSig
	}
	have.Done = have.Done || in.Done
}

// Tick is the watchtower's look at the chains. Bitcoin and Litecoin vaults
// are checked once per new block; EVM vaults on every tick.
func (t *Tower) Tick() {
	t.mu.Lock()
	defer t.mu.Unlock()
	ids := make([]string, 0, len(t.wallets))
	for id := range t.wallets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, tc := range t.chains {
		tc.c.sendAgain()
		h := tc.c.height()
		if h == tc.checked {
			continue
		}
		tc.checked = h
		quiet := tc.c.quiet.Load()
		for _, id := range ids {
			tw := t.wallets[id]
			for _, v := range tw.UTXO {
				if v.Chain == tc.id && !v.Done {
					carryOn("the watchtower, at a vault on "+tc.id, func() { t.watchUTXO(tw, tc, v) })
				}
			}
		}
		if tc.c.quiet.Load() != quiet {
			tc.checked = -1 // the node missed a question: look again next time, not only at the next block
		}
	}
	for _, te := range t.evm {
		if te.id != usdID { // (dollars share Ethereum's transactions)
			te.c.sendAgain()
		}
		now := int64(-1)
		for _, id := range ids {
			tw := t.wallets[id]
			for _, v := range tw.EVM {
				if v.Chain != te.id || v.Done || v.Index < 0 {
					continue
				}
				if now < 0 {
					now = te.c.chainTime()
				}
				carryOn("the watchtower, at a vault on "+te.id, func() { t.watchEVM(tw, te, v, now) })
			}
		}
	}
	t.lastCheck = time.Now()
	t.save()
	t.daily.copyDaily(t.file, time.Now())
}

// sendOnce broadcasts tx and reports a refusal only the first time. (t.mu held.)
func (t *Tower) sendOnce(tw *towerWallet, c *chainConn, tx *wire.MsgTx, what string) bool {
	id := tx.TxHash().String()
	err := c.send(tx)
	if err == nil {
		delete(t.failed, id)
		return true
	}
	if t.failed[id] != err.Error() {
		t.failed[id] = err.Error()
		tw.log("Couldn't send %s: %v", what, err)
	}
	return false
}

func (t *Tower) watchUTXO(tw *towerWallet, tc *towerChain, v *TowerUTXOVault) {
	c, name := tc.c, tc.cfg.Info.Name
	if name == "" {
		name = strings.ToUpper(tc.id)
	}
	// An old state published by the exchange: take its share with the
	// revocation secret before it can claim it after D2 blocks.
	for _, b := range v.Breaches {
		if b.Sent != "" {
			continue
		}
		h, err := chainhash.NewHashFromStr(b.StateTxid)
		if err != nil {
			continue
		}
		if n, ok := c.seen(*h); !ok || n == 0 {
			continue
		}
		tx, err := parseTxHex(b.Sweep)
		if err != nil {
			continue
		}
		if _, ok := c.unspent(tx.TxIn[0].PreviousOutPoint); !ok {
			continue // already swept (by the wallet itself, perhaps)
		}
		if t.sendOnce(tw, c, tx, fmt.Sprintf("the penalty sweep for old state #%d on %s", b.Index, name)) {
			b.Sent = tx.TxHash().String()
			tw.log("%s: the exchange published old state #%d of vault %s. Sent the penalty sweep that takes the exchange's share for you (%s).",
				name, b.Index, shortID(v.VaultID), shortID(b.Sent))
		}
	}
	// An exit request that confirmed with nobody publishing a state: publish
	// the user's newest one (the pay-back after the window would return only
	// the deposits).
	for _, g := range v.Gens {
		if g.Sent != "" || g.Latest == "" {
			continue
		}
		h, err := chainhash.NewHashFromStr(g.ExitTxid)
		if err != nil {
			continue
		}
		if n, ok := c.seen(*h); !ok || n == 0 {
			continue
		}
		if _, ok := c.unspent(wire.OutPoint{Hash: *h, Index: 0}); !ok {
			continue // a state was already published
		}
		tx, err := parseTxHex(g.Latest)
		if err != nil {
			continue
		}
		if t.sendOnce(tw, c, tx, fmt.Sprintf("your state #%d on %s", g.LatestIndex, name)) {
			g.Sent = tx.TxHash().String()
			tw.log("%s: an exit request for vault %s confirmed and nobody had published a state, so it published your newest state #%d (%s).",
				name, shortID(v.VaultID), g.LatestIndex, shortID(g.Sent))
		}
	}
}

func (t *Tower) watchEVM(tw *towerWallet, te *towerEVM, v *TowerEVMVault, now int64) {
	if v.Contract != "" {
		was := te.c.contract
		te.c.contract = v.Contract
		defer func() { te.c.contract = was }() // it's this vault's, not the next one's
	}
	id, ok := vaultNumber(v.VaultID)
	if te.c.contract == "" || !ok || !te.isVaults(te.c.contract, v.PQ) {
		return
	}
	cv, err := te.c.readVaultID(id)
	if err != nil {
		return
	}
	name := evmName(te.id)
	if cv.closed {
		v.Done = true
		return
	}
	if cv.exitStart == 0 || now >= cv.exitStart+cv.exitDelay {
		return
	}
	if v.Pend != "" && te.c.failed(v.Pend) {
		v.Pend = "" // it didn't happen: submit again
	}
	if v.Pend != "" && te.c.receipt(v.Pend) == 0 {
		return // its submission is waiting for a block
	}
	need := (cv.hasBest && cv.bestNonce < int64(v.Index)) || (!cv.hasBest && v.UserSats > cv.userDep)
	if !need {
		return
	}
	hash, err := te.c.send(t.addr, nil, ethSubmit(v.PQ, id, &ethState{Index: v.Index, UserSats: v.UserSats, userSig: v.UserSig, exchSig: v.ExchSig}),
		&TxInfo{Label: "Watchtower submits"}, "submitted", "refused")
	if err != nil {
		note := revertReason(err)
		if fromWei(te.c.balance(t.addr)) < towerFeeMin {
			note = fmt.Sprintf("it has too little test %s for fees at %s", te.ticker, t.addr)
		}
		if note != v.Note {
			v.Note = note
			tw.log("%s: couldn't submit your newest state #%d of vault #%s: %s", name, v.Index, v.VaultID, note)
		}
		return
	}
	v.Pend, v.Note = hash, ""
	what := "no state"
	if cv.hasBest {
		what = fmt.Sprintf("older state #%d", cv.bestNonce)
	}
	tw.log("%s: an exit of vault #%s is under way and the contract held %s, so it submitted your newest state #%d.", name, v.VaultID, what, v.Index)
}

func shortID(s string) string {
	if len(s) > 16 {
		return s[:8] + "…" + s[len(s)-6:]
	}
	return s
}

// statusFor is what a wallet sees about its watchtower. (t.mu held.)
func (t *Tower) statusFor(tw *towerWallet) TowerStatus {
	s := TowerStatus{}
	if !t.lastCheck.IsZero() {
		s.LastCheck = t.lastCheck.Unix()
	}
	for id := range t.chains {
		s.Chains = append(s.Chains, id)
	}
	for id := range t.evm {
		s.Chains = append(s.Chains, id)
	}
	sort.Slice(s.Chains, func(i, j int) bool { return chainOrder(s.Chains[i]) < chainOrder(s.Chains[j]) })
	for _, v := range tw.UTXO {
		if v.Done {
			continue
		}
		s.Vaults++
		for _, g := range v.Gens {
			if g.Latest != "" && g.Sent == "" {
				s.Ready++
			}
			n := TowerNewest{Exit: g.ExitTxid, Index: g.LatestIndex, Agreed: g.Agreed, Marks: g.Marks}
			if tx, err := parseTxHex(g.Latest); err == nil && g.Latest != "" {
				n.State = tx.TxHash().String()
			}
			s.Newest = append(s.Newest, n)
		}
		for _, b := range v.Breaches {
			if b.Sent == "" {
				s.Ready++
			}
		}
	}
	for _, v := range tw.EVM {
		if v.Done || v.Index < 0 {
			continue
		}
		s.Vaults++
		s.Ready++
		if te := t.evm[v.Chain]; te != nil && fromWei(te.c.balance(t.addr)) < towerFeeMin {
			s.FeeLow = append(s.FeeLow, v.Chain)
		}
	}
	if len(t.evm) > 0 {
		s.FeeAddr = t.addr
	}
	s.Events = tw.Events
	if n := len(s.Events); n > 20 {
		s.Events = s.Events[n-20:]
	}
	return s
}

// ------------------------------------------------------------------ its page

type TowerView struct {
	FeeAddr   string
	Chains    []string
	LastCheck int64
	Wallets   []TowerWalletView
	Backups   int    // encrypted wallet backups it keeps (watchtower_backup.go); it can't read them
	Accounts  int    // accounts (watchtower_accounts.go); their wallets are among the backups
	Daily     string `json:",omitempty"` // its daily copies (app_save_daily.go)
	// AccountList: each account, for the operator (watchtower_accounts.go).
	AccountList []TowerAccountView
}

type TowerWalletView struct {
	Name, Account string
	Vaults        []TowerVaultView
	Events        []string
}

type TowerVaultView struct {
	Chain, ID, Status string
}

func (t *Tower) View() TowerView {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := TowerView{Backups: len(t.backups), Accounts: len(t.accounts), Daily: t.daily.view(t.file), AccountList: t.accountsView()}
	if len(t.evm) > 0 {
		out.FeeAddr = t.addr
	}
	if !t.lastCheck.IsZero() {
		out.LastCheck = t.lastCheck.Unix()
	}
	for id := range t.chains {
		out.Chains = append(out.Chains, id)
	}
	for id := range t.evm {
		out.Chains = append(out.Chains, id)
	}
	sort.Slice(out.Chains, func(i, j int) bool { return chainOrder(out.Chains[i]) < chainOrder(out.Chains[j]) })
	for acct, tw := range t.wallets {
		wv := TowerWalletView{Name: tw.Name, Account: acct, Events: tw.Events}
		for _, v := range tw.UTXO {
			ready, sent := 0, 0
			for _, g := range v.Gens {
				if g.Sent != "" {
					sent++
				} else if g.Latest != "" {
					ready++
				}
			}
			for _, b := range v.Breaches {
				if b.Sent != "" {
					sent++
				} else {
					ready++
				}
			}
			st := "Watching. Nothing it would need to send yet"
			if ready > 0 {
				st = fmt.Sprintf("Watching, with %s ready to send if needed", plural(ready, "transaction"))
			}
			if sent > 0 {
				st += fmt.Sprintf("; sent %d", sent)
			}
			if v.Done {
				st = "Finished"
			}
			if _, ok := t.chains[v.Chain]; !ok {
				st += " (this watchtower isn't running that chain)"
			}
			wv.Vaults = append(wv.Vaults, TowerVaultView{v.Chain, v.VaultID, st})
		}
		for _, v := range tw.EVM {
			st := fmt.Sprintf("Watching, with state #%d signed by both ready to submit if needed", v.Index)
			if v.Done {
				st = "Finished"
			}
			if _, ok := t.evm[v.Chain]; !ok {
				st += " (this watchtower isn't running that chain)"
			}
			name := "#" + v.VaultID
			if v.PQ {
				name = "quantum-resistant #" + v.VaultID
			}
			wv.Vaults = append(wv.Vaults, TowerVaultView{v.Chain, name, st})
		}
		sort.Slice(wv.Vaults, func(i, j int) bool {
			a, b := wv.Vaults[i], wv.Vaults[j]
			if a.Chain != b.Chain {
				return chainOrder(a.Chain) < chainOrder(b.Chain)
			}
			return a.ID < b.ID
		})
		out.Wallets = append(out.Wallets, wv)
	}
	sort.Slice(out.Wallets, func(i, j int) bool {
		return out.Wallets[i].Name+out.Wallets[i].Account < out.Wallets[j].Name+out.Wallets[j].Account
	})
	return out
}

// ------------------------------------------------------------------ saving

type towerSave struct {
	Version    int
	Key        keyHex // the fee key on the EVM chains
	Wallets    map[string]*towerWallet
	AdminToken string                 `json:",omitempty"` // shared mode: for its page
	Backups    map[string]*backupRec  `json:",omitempty"` // encrypted wallet backups (watchtower_backup.go)
	Accounts   map[string]*accountRec `json:",omitempty"` // accounts (watchtower_accounts.go)
	Sent       map[string][]string    `json:",omitempty"` // by chain: transactions not in a block yet (chain_btc_again.go)
}

func (t *Tower) SaveTo(path string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.file = path
	t.save()
}

func (t *Tower) save() {
	if t.file == "" {
		return
	}
	sent := map[string][]string{}
	for id, tc := range t.chains {
		if recs := tc.c.sentRecs(); len(recs) > 0 {
			sent[id] = recs
		}
	}
	for id, te := range t.evm {
		if recs := te.c.out.recs(); len(recs) > 0 && id != usdID {
			sent[id] = recs
		}
	}
	data, err := json.MarshalIndent(towerSave{saveVersion, keyRec(t.key), t.wallets, t.adminToken, t.backups, t.accounts, sent}, "", " ")
	if err == nil && t.saveErr == "" && string(data) == string(t.lastSaved) {
		return
	}
	if err == nil {
		err = writeFile(t.file, data)
	}
	if err != nil {
		if msg := err.Error(); msg != t.saveErr {
			t.saveErr = msg
			fmt.Println("Couldn't save the watchtower's data:", msg)
		}
		return
	}
	t.lastSaved, t.saveErr = data, ""
}

// Load reads a saved watchtower. Call it after NewTower and AttachEVM.
func (t *Tower) Load(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var s towerSave
	if err := json.Unmarshal(data, &s); err != nil {
		return false, fmt.Errorf("%s is damaged: %v", path, err)
	}
	if s.Version != saveVersion {
		return false, fmt.Errorf("%s was saved by a different version", path)
	}
	k, err := s.Key.key()
	if err != nil {
		return false, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.key, t.addr = k, ethAddress(k)
	t.adminToken = s.AdminToken
	t.backups, t.accounts = s.Backups, s.Accounts
	dropEmpty(t.backups)
	dropEmpty(t.accounts)
	dropEmpty(s.Wallets)
	for id, tc := range t.chains {
		if err := tc.c.sentLoad(s.Sent[id]); err != nil {
			return false, fmt.Errorf("%s is damaged: %v", path, err)
		}
	}
	for id, te := range t.evm {
		te.c.sender = t.addr
		if id != usdID {
			te.c.sentLoad(s.Sent[id])
		}
	}
	t.wallets = map[string]*towerWallet{}
	for id, tw := range s.Wallets {
		if tw.UTXO == nil {
			tw.UTXO = map[string]*TowerUTXOVault{}
		}
		if tw.EVM == nil {
			tw.EVM = map[string]*TowerEVMVault{}
		}
		dropEmpty(tw.UTXO)
		dropEmpty(tw.EVM)
		for _, v := range tw.UTXO {
			v.Gens, v.Breaches = noEmpty(v.Gens), noEmpty(v.Breaches)
		}
		t.wallets[id] = tw
	}
	return true, nil
}

// dropEmpty and noEmpty leave out what's empty in a damaged file.
func dropEmpty[V any](m map[string]*V) {
	for k, v := range m {
		if v == nil {
			delete(m, k)
		}
	}
}

func noEmpty[V any](list []*V) (out []*V) {
	for _, v := range list {
		if v != nil {
			out = append(out, v)
		}
	}
	return out
}

// ------------------------------------------------------------------ the wallet's side

// towerClient has a shorter timeout than the exchange's: the wallet waits for
// the watchtower while it holds its lock.
var towerClient = &http.Client{Timeout: 10 * time.Second}

type wTowerRec struct{ URL, Token string }

// UseTower makes the wallet keep a separate watchtower up to date. It is
// saved, so later runs carry on with it until StopTower.
func (w *Wallet) UseTower(url string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.allHeld() { // at each exchange it's a wallet of its own to the watchtower
		e.useTower(url)
	}
	w.save()
}

func (w *Wallet) useTower(url string) {
	w.tower = strings.TrimRight(url, "/")
	if w.towerToken == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			panic(err)
		}
		w.towerToken = hex.EncodeToString(b)
	}
	w.towerSent, w.towerErr = "", ""
}

// StopTower tells the watchtower to forget this wallet, then stops using it.
// It refuses if the watchtower can't be told: it would keep a state that
// later trades replace.
func (w *Wallet) StopTower() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	defer w.save()
	for _, e := range w.allHeld() {
		if e.tower == "" {
			continue
		}
		if err := callAs("the watchtower", towerClient, e.tower, "/v1/tower/forget", TowerAuth{e.Account, e.towerToken}, nil); err != nil {
			return err
		}
		e.tower, e.towerToken, e.towerSent, e.towerErr, e.towerStat = "", "", "", "", nil
	}
	return nil
}

// TowerURL is the separate watchtower in use ("" for none).
func (w *Wallet) TowerURL() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tower
}

// userCopy is the user's copy of state s, signed by both.
func (v *wVault) userCopy(g *vgen, s *pstate) *wire.MsgTx {
	sp := v.def.statePath(g)
	return sp.both(s.utx, sp.sign(s.utx, v.key), s.exchSigU)
}

// penaltySweep takes the exchange's share of revoked state s with its secret.
// Its txid doesn't depend on the signature, so the wallet can recognise the
// watchtower's copy on the chain.
func (v *wVault) penaltySweep(s *pstate) *wire.MsgTx {
	return s.R.revPath(v.def, s.rAmt).sweepTx(s.rOut(), 0, v.key, v.def.userSweep, s.rSecret)
}

// maybeOff: the file is from the moment a trade was being agreed, and until
// the exchange has answered, that trade may have been called off since. The
// watchtower got that state before the file did, so there's nothing to add
// that couldn't be wrong.
func (v *wVault) maybeOff() bool { return v.wait != nil && !v.sure }

// towerUpdate is everything the watchtower needs. (w.mu held.)
func (w *Wallet) towerUpdate() TowerUpdate {
	u := TowerUpdate{Wallet: w.Account, Token: w.towerToken, Name: w.Name}
	if w.main != nil {
		u.Name = strings.TrimSpace(w.Name + " at " + w.about().Name)
	}
	for _, id := range sortedKeys(w.chains) {
		for _, v := range w.chains[id].vaults() {
			if len(v.states) == 0 {
				continue
			}
			tv := &TowerUTXOVault{Chain: id, VaultID: v.id, Done: v.closed == "settled" || v.closed == "claimed" || v.sweepKind != ""}
			for gi, g := range v.gens {
				var l *pstate
				for _, s := range v.states {
					if s.Gen == gi {
						l = s
					}
				}
				if l == nil || gi == len(v.gens)-1 && v.maybeOff() {
					continue
				}
				tg := &TowerGen{ExitTxid: g.exitTx.TxHash().String(), LatestIndex: l.Index, Agreed: l.Index + 1}
				if v.towerTry && gi == len(v.gens)-1 {
					tg.Agreed-- // only offered so far (towerBefore)
				}
				if v.towerOver && gi == len(v.gens)-1 {
					tg.LatestIndex++ // in place of an offered state the wallet is dropping (dropUTXO)
				}
				state := ""
				if l.UserSats > g.userDep && !l.revoked && l.exchSigU != nil {
					c := v.userCopy(g, l)
					tg.Latest, state = txHex(c), c.TxHash().String()
				}
				tg.Marks = v.towerMarks(tg.ExitTxid, tg.LatestIndex, state, tg.Agreed)
				tv.Gens = append(tv.Gens, tg)
			}
			// Splices the exchange may send at any time: what follows from their
			// new vault output, in case the wallet isn't running then.
			for _, c := range v.splices {
				tg := &TowerGen{ExitTxid: c.gen.exitTx.TxHash().String(), LatestIndex: c.st.Index}
				state := ""
				if c.st.UserSats > c.gen.userDep {
					u := v.userCopy(c.gen, c.st)
					tg.Latest, state = txHex(u), u.TxHash().String()
				}
				tg.Marks = v.towerMarks(tg.ExitTxid, tg.LatestIndex, state, 0)
				tv.Gens = append(tv.Gens, tg)
			}
			for _, s := range v.states {
				if s.revoked && s.rSecret != nil && s.rIdx >= 0 {
					tv.Breaches = append(tv.Breaches, &TowerBreach{Index: s.Index, StateTxid: s.etx.TxHash().String(), Sweep: txHex(v.penaltySweep(s))})
				}
			}
			u.UTXO = append(u.UTXO, tv)
		}
	}
	for _, id := range sortedKeys(w.evm) {
		we := w.evm[id]
		v := we.vault
		if v == nil || len(v.states) == 0 {
			continue
		}
		l := v.latest()
		u.EVM = append(u.EVM, &TowerEVMVault{Chain: id, VaultID: v.id.String(), Contract: we.cv(v).contract, PQ: v.pq != nil, Index: l.Index,
			UserSats: l.UserSats, UserSig: l.userSig, ExchSig: l.exchSig, Done: v.closed != ""})
	}
	return u
}

// towerPrint changes whenever the watchtower needs a new update. (w.mu held.)
func (w *Wallet) towerPrint() string {
	var b strings.Builder
	for _, id := range sortedKeys(w.chains) {
		for _, v := range w.chains[id].vaults() {
			revoked := 0
			for _, s := range v.states {
				if s.revoked {
					revoked++
				}
			}
			fmt.Fprintf(&b, "%s/%s/%d/%d/%d/%s/%s/%d/%v;", id, v.id, len(v.gens), len(v.states), revoked, v.closed, v.sweepKind, len(v.splices), v.maybeOff())
		}
	}
	for _, id := range sortedKeys(w.evm) {
		if v := w.evm[id].vault; v != nil {
			fmt.Fprintf(&b, "%s/%s/%d/%s;", id, v.key(), len(v.states), v.closed)
		}
	}
	return b.String()
}

// towerSend gives the watchtower anything new, and refreshes its status every
// 10 seconds. After a failure it waits 15 seconds before trying again, unless
// now is set. (w.mu held.)
func (w *Wallet) towerSend(now bool) error {
	if w.tower == "" {
		return nil
	}
	fp := w.towerPrint()
	if w.main != nil && fp == "" && w.towerStat == nil && !now {
		return nil // nothing at this exchange so far
	}
	wait := 10 * time.Second
	if w.towerErr != "" {
		wait = 15 * time.Second
	} else if fp != w.towerSent {
		wait = 0
	}
	if !now && time.Since(w.towerAt) < wait {
		return nil
	}
	var st TowerStatus
	var err error
	if !w.towerAsked && w.unsure() {
		// What it has before this wallet's file changes it: a file can be behind (wallet_catchup.go).
		err = callAs("the watchtower", towerClient, w.tower, "/v1/tower/status", TowerAuth{w.Account, w.towerToken}, &st)
		if err != nil && (!refused(err) || tooOften(err)) {
			w.towerAt, w.towerErr = time.Now(), err.Error()
			return err
		}
		w.towerKnew, w.towerAsked, st = w.ownWords(st.Newest), true, TowerStatus{}
	}
	// A full update (which also signs the wallet up) unless the watchtower already
	// has everything: then just its status. After any failure, a full update again.
	if fp == w.towerSent && w.towerStat != nil && w.towerErr == "" && !now {
		err = callAs("the watchtower", towerClient, w.tower, "/v1/tower/status", TowerAuth{w.Account, w.towerToken}, &st)
	} else {
		err = callAs("the watchtower", towerClient, w.tower, "/v1/tower/update", w.towerUpdate(), &st)
	}
	w.towerAt = time.Now()
	if err != nil {
		w.towerErr = err.Error()
		return err
	}
	w.towerSent, w.towerStat, w.towerErr = fp, &st, ""
	return nil
}

// towerBefore hands the watchtower state st (not yet in v.states) before the
// wallet gives up the previous state's secret. (w.mu held.)
func (w *Wallet) towerBefore(v *wVault, st *pstate) error {
	if w.tower == "" {
		return nil
	}
	v.states, v.towerOffer, v.towerTry = append(v.states, st), true, true
	defer func() { v.states, v.towerTry = v.states[:len(v.states)-1], false }()
	return w.towerSend(true)
}

// towerNote is a line for the page about the separate watchtower. (w.mu held.)
func (w *Wallet) towerNote(chain string) string {
	if w.tower == "" {
		return ""
	}
	at := "Separate watchtower at " + w.tower + ": "
	if w.towerErr != "" {
		if !strings.Contains(w.towerErr, "Couldn't reach") {
			return at + "it refused the last update (" + w.towerErr + "). Trades on Bitcoin and Litecoin wait until it takes one."
		}
		return at + "can't be reached right now. Trades on Bitcoin and Litecoin wait until it's back, so it never holds a state you've given up."
	}
	st := w.towerStat
	if st == nil {
		return at + "connecting…"
	}
	runs := false
	for _, c := range st.Chains {
		runs = runs || c == chain
	}
	name := strings.ToUpper(chain)
	if isEVM(chain) {
		name = evmName(chain)
	}
	if !runs {
		return at + "it isn't watching " + name + " (it was started without it)."
	}
	s := at + "nothing to watch for you right now"
	if st.Vaults > 0 {
		s = at + fmt.Sprintf("watching %s for you, with %s ready to send if needed", plural(st.Vaults, "vault"), plural(st.Ready, "transaction"))
		if st.Ready == 0 {
			s = at + fmt.Sprintf("watching %s for you (nothing it would need to send yet)", plural(st.Vaults, "vault"))
		}
	}
	if st.LastCheck == 0 {
		s += "; it hasn't looked at the chains yet."
	} else {
		ago := time.Since(time.Unix(st.LastCheck, 0)).Round(time.Second)
		if ago < 0 {
			ago = 0
		}
		s += fmt.Sprintf("; it last looked %s ago.", ago)
	}
	for _, c := range st.FeeLow {
		if c == chain {
			s += fmt.Sprintf(" It needs a little test %s for fees at %s.", evmTicker(chain), st.FeeAddr)
		}
	}
	if n := len(st.Events); n > 0 {
		e := st.Events[n-1]
		if i := strings.Index(e, "  "); i >= 0 {
			e = e[i+2:]
		}
		s += " Latest: " + e
	}
	return s
}

// plural is "1 vault" or "2 vaults".
func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

func evmTicker(chain string) string {
	if c, ok := evmByID(chain); ok {
		return c.Ticker
	}
	return "ETH"
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
