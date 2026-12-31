package watchtower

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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/health"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/store"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// ------------------------------------------------------------------ the watchtower

type towerChain struct {
	id      string
	cfg     nodes.UTXOConfig
	C       *nodes.ChainConn
	checked int64 // the height it last looked at
	due     bool  // there was a new block: it looks this round
}

type TowerEVM struct {
	ID, ticker string
	C          *nodes.EthEngine
	Public     bool
	known      map[string]knownCode // contracts looked at (isVaults)

	// the round of looking at the vaults (nodes/look_ahead.go)
	looked   int64
	ahead    map[string]nodes.EthChainVault
	turn     nodes.Turns
	shortest int64 // the shortest exit window seen, in seconds
	direct   int   // new vaults read with the lock held, this round
}

// knownAs is the name of a contract in known.
func (te *TowerEVM) knownAs(addr string, pq bool) string {
	if te.C.Sol == nil { // (capitals matter there)
		addr = strings.ToLower(addr)
	}
	if pq {
		return "q" + addr
	}
	return addr
}

// IsVaults: addr has the code of the vault contract. Wallets name the
// contract their vault is on, and the watchtower believes no other one (nor
// pays gas for it). (t.mu held.)
func (te *TowerEVM) IsVaults(addr string, pq bool) bool {
	key, bin, old := te.knownAs(addr, pq), te.C.VaultBin(), nodes.CastleVaultOldBin // (either version: nodes/evm_versions.go)
	if te.C.Sol != nil || te.C.Dollars {
		old = ""
	}
	if pq {
		bin, old = nodes.CastleVaultPQBin, nodes.CastleVaultPQOldBin
	}
	k, ok := te.known[key]
	if ok && (k.yes || time.Since(k.at) < time.Hour) {
		return k.yes
	}
	yes := te.C.CodeIs(addr, bin) || old != "" && te.C.CodeIs(addr, old)
	if !yes {
		if err := te.C.CanRead(addr); err != nil {
			return false // the node isn't answering: ask again next time
		}
	}
	if te.known == nil || len(te.known) > 1000 {
		te.known = map[string]knownCode{}
	}
	te.known[key] = knownCode{yes, time.Now()}
	return yes
}

// Addr is the watchtower's fee address on this network (t.mu held).
func (te *TowerEVM) Addr(t *Tower) string { return te.C.AddrOf(t.key) }

type knownCode struct {
	yes bool
	at  time.Time
}

type TowerWallet struct {
	Name      string
	TokenHash string
	UTXO      map[string]*talk.TowerUTXOVault // by chain/vault
	EVM       map[string]*talk.TowerEVMVault
	Events    []string
	Print     string `json:",omitempty"` // the last update's

	touched bool // it may have changed since the last save
}

func (tw *TowerWallet) log(f string, a ...any) {
	tw.touched = true
	tw.Events = append(tw.Events, time.Now().Format("2006-01-02 15:04")+"  "+fmt.Sprintf(f, a...))
	if n := len(tw.Events); n > 200 {
		tw.Events = tw.Events[n-200:]
	}
}

// Tower is the watchtower program.
type Tower struct {
	kept   int       // roughly what all the wallets' signed transactions take,
	KeptAt time.Time // counted then (towerRoom)

	Mu        sync.Mutex
	Chains    map[string]*towerChain
	EVM       map[string]*TowerEVM
	key       *btcec.PrivateKey // its fee key on the EVM chains: it never holds user coins
	Addr      string
	Wallets   map[string]*TowerWallet // by wallet account
	LastCheck time.Time
	rounds    sync.Mutex        // Tick: one at a time
	failed    map[string]string // txid -> last refusal, so each is reported once

	file, SaveErr string
	saved         *TowerSave        // what's in the file and its changes
	Log           store.ChangeLog   // store/save_changes.go
	Daily         store.DailyCopies // daily copies of its file (store/save_daily.go)

	// shared mode (exchange/shared.go): its page lists every wallet, so it needs the admin token
	IsShared   bool
	AdminToken string      // saved
	guard      *door.Guard // limits (door/limits.go)
	Odd        door.OddLog // what it refused lately (door/odd.go)

	Tell    health.Teller     // messages to the operator (health/tell.go); the address saved
	beat    atomic.Int64      // when Tick last finished (Unix seconds)
	heights health.HeightBook // its nodes' newest blocks (exchange/health.go)

	Backups  map[string]*BackupRec  // encrypted wallet backups by id (wallet/backup.go); saved
	Accounts map[string]*AccountRec // browser wallets' accounts by lower-case username (wallet/accounts.go); saved
}

// TowerFeeMin is what the watchtower wants on an EVM chain to pay for a
// submission (about 100,000 gas; plenty on the test networks).
const TowerFeeMin = basics.Unit / 100

func NewTower(cfgs map[string]nodes.UTXOConfig, rpc map[string]string) (*Tower, error) {
	k, _ := btcec.NewPrivateKey()
	t := &Tower{Chains: map[string]*towerChain{}, EVM: map[string]*TowerEVM{}, key: k, Addr: nodes.EthAddress(k),
		Wallets: map[string]*TowerWallet{}, failed: map[string]string{}}
	for id, cfg := range cfgs {
		c, err := nodes.DialChain(rpc[id])
		if err != nil {
			return nil, err
		}
		t.Chains[id] = &towerChain{id: id, cfg: cfg, C: c, checked: -1}
	}
	return t, nil
}

// AttachEVM lets the watchtower submit states on an EVM chain. It returns
// its fee address there (the same on every EVM chain).
func (t *Tower) AttachEVM(chain string, ep nodes.EthEndpoint) string {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	ticker := "ETH"
	if c, ok := nodes.EVMByID(chain); ok {
		ticker = c.Ticker
	}
	te := &TowerEVM{ID: chain, ticker: ticker, C: nodes.LightFor(chain, ep), Public: ep.Public}
	te.C.Signer = func(a string) *btcec.PrivateKey {
		if strings.EqualFold(a, te.Addr(t)) {
			return t.key
		}
		return nil
	}
	te.C.Sender = te.Addr(t)
	t.EVM[chain] = te
	t.attachUSD(te, ep) // nodes/evm_dollars.go
	return te.C.Sender
}

// FeeAddress is where the watchtower's fees on the EVM chains come from.
func (t *Tower) FeeAddress() string {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	return t.Addr
}

func (t *Tower) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/v1/tower/update", func(w http.ResponseWriter, r *http.Request) {
		from := door.AddrOf(r)
		door.Handle(func(u talk.TowerUpdate) (talk.TowerStatus, error) { return t.UpdateFrom(from, u) })(w, r)
	})
	m.Handle("/v1/tower/status", door.Handle(t.Status))
	m.Handle("/v1/tower/forget", door.Handle(t.forget))
	m.Handle("/v1/tower/view", door.AdminOnly(t.adminOK, door.Handle(func(talk.Empty) (TowerView, error) { return t.View(), nil })))
	m.Handle("/v1/tower/account", door.AdminOnly(t.adminOK, door.Handle(t.AccountAdmin))) // wallet/accounts.go
	t.backupHandlers(m)
	t.accountHandlers(m)                                                             // wallet/accounts.go
	m.Handle("/v1/tower/newlink", door.AdminOnly(t.adminOK, door.Handle(t.newLink))) // door/odd.go
	m.Handle("/v1/tower/tell", door.AdminOnly(t.adminOK, door.Handle(t.tellSet)))    // health/tell.go
	return door.WatchOdd(&t.Odd, door.PerAddress(t.limits, m))
}

func TokenHash(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// wallet finds a wallet's record and checks its token. A wallet the
// watchtower hasn't seen is registered when register is set. (t.mu held.)
func (t *Tower) wallet(a talk.TowerAuth, register bool) (*TowerWallet, error) {
	if a.Wallet == "" || len(a.Wallet) > 64 || len(a.Token) < 32 || len(a.Token) > 128 {
		return nil, basics.UserErr("Bad wallet id or token.")
	}
	tw := t.Wallets[a.Wallet]
	if tw != nil {
		tw.touched = true
	}
	if tw == nil {
		if !register {
			return nil, nil
		}
		tw = &TowerWallet{TokenHash: TokenHash(a.Token), UTXO: map[string]*talk.TowerUTXOVault{}, EVM: map[string]*talk.TowerEVMVault{}}
		t.Wallets[a.Wallet] = tw
		tw.log("Started watching for this wallet")
		return tw, nil
	}
	if !basics.SameSecret(tw.TokenHash, TokenHash(a.Token)) {
		return nil, door.Odd(door.OddOther, "", basics.UserErr("Wrong token for this wallet: the watchtower only takes updates from the wallet that signed up with it."))
	}
	return tw, nil
}

func (t *Tower) Update(u talk.TowerUpdate) (talk.TowerStatus, error) { return t.UpdateFrom("", u) }

// UpdateFrom is update for a request from an address (for the limits on a
// shared watchtower; "" is this computer).
func (t *Tower) UpdateFrom(from string, u talk.TowerUpdate) (talk.TowerStatus, error) {
	// Check everything before changing anything.
	for _, v := range u.UTXO {
		if err := rules.CheckTowerUTXO(v); err != nil {
			return talk.TowerStatus{}, err
		}
	}
	for _, v := range u.EVM {
		if err := rules.CheckTowerEVM(v); err != nil {
			return talk.TowerStatus{}, err
		}
	}
	t.Mu.Lock()
	defer t.Mu.Unlock()
	known, err := t.wallet(talk.TowerAuth{Wallet: u.Wallet, Token: u.Token}, false)
	if err != nil {
		return talk.TowerStatus{}, err
	}
	if err := t.TowerRoom(known, u); err != nil {
		return talk.TowerStatus{}, err
	}
	if known == nil && t.IsShared && t.guard != nil {
		if err := t.guard.NewAddress(from, len(t.Wallets), "wallet"); err != nil {
			return talk.TowerStatus{}, err
		}
	}
	tw, err := t.wallet(talk.TowerAuth{Wallet: u.Wallet, Token: u.Token}, true)
	if err != nil {
		return talk.TowerStatus{}, err
	}
	if basics.ValidName(u.Name) {
		tw.Name = u.Name
	}
	if len(u.Print) <= 64 {
		tw.Print = u.Print
	}
	for _, v := range u.UTXO {
		rules.MergeTowerUTXO(tw.UTXO, v)
	}
	for _, v := range u.EVM {
		rules.MergeTowerEVM(tw.EVM, v)
	}
	t.Save()
	return t.statusFor(tw), nil
}

func (t *Tower) Status(a talk.TowerAuth) (talk.TowerStatus, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	tw, err := t.wallet(a, false)
	if err != nil {
		return talk.TowerStatus{}, err
	}
	if tw == nil {
		return talk.TowerStatus{}, basics.UserErr("This watchtower doesn't know that wallet yet.")
	}
	return t.statusFor(tw), nil
}

// forget drops everything the watchtower holds for a wallet (the wallet
// stops using it). Unknown wallets are fine: there is nothing to forget.
func (t *Tower) forget(a talk.TowerAuth) (talk.Empty, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	tw, err := t.wallet(a, false)
	if err != nil || tw == nil {
		return talk.Empty{}, err
	}
	delete(t.Wallets, a.Wallet)
	t.Save()
	return talk.Empty{}, nil
}

// Tick is the watchtower's look at the chains. Bitcoin and Litecoin vaults
// are checked once per new block; EVM vaults on every tick.
func (t *Tower) Tick() {
	t.rounds.Lock() // one at a time
	defer t.rounds.Unlock()
	use := t.lookAhead(time.Now())
	t.Mu.Lock()
	defer t.Mu.Unlock()
	use()
	ids := make([]string, 0, len(t.Wallets))
	for id := range t.Wallets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, tc := range t.Chains {
		tc.C.SendAgain()
		if !tc.due {
			continue
		}
		quiet := tc.C.Quiet.Load()
		for _, id := range ids {
			tw := t.Wallets[id]
			for _, v := range tw.UTXO {
				if v.Chain == tc.id && !v.Done {
					basics.CarryOn("the watchtower, at a vault on "+tc.id, func() { t.WatchUTXO(tw, tc, v) })
				}
			}
		}
		if tc.C.Quiet.Load() != quiet {
			tc.checked = -1 // the node missed a question: look again next time, not only at the next block
		}
		tc.C.Ahead = nil // from here on it asks the node itself
	}
	for _, te := range t.EVM {
		if !basics.IsUSD(te.ID) { // (dollars share Ethereum's transactions)
			te.C.SendAgain()
		}
		now := int64(-1)
		for _, id := range ids {
			tw := t.Wallets[id]
			for key, v := range tw.EVM {
				if v.Chain != te.ID || v.Done || v.Index < 0 {
					continue
				}
				cv, ok := te.ahead[id+"/"+key]
				if v.Seen && !ok {
					continue // another one's turn, or the node didn't answer
				}
				basics.CarryOn("the watchtower, at a vault on "+te.ID, func() { t.watchEVM(tw, te, v, cv, ok, &now) })
			}
		}
	}
	t.LastCheck = time.Now()
	t.Save()
	t.fold(time.Now())
	t.Daily.CopyDaily(t.file, time.Now(), func() ([]byte, error) { return json.Marshal(t.Record(true)) }, t.copyOpens)
	t.beat.Store(time.Now().Unix())
}

// copyOpens reads a copy of the watchtower's file as Load would, and compares
// it with what the watchtower knows now (t.mu held).
func (t *Tower) copyOpens(path string) error {
	data, err := store.ReadStored(path)
	if err != nil {
		return err
	}
	var s TowerSave
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s.Changes != "" || len(s.Wallets) != len(t.Wallets) || len(s.Backups) != len(t.Backups) || len(s.Accounts) != len(t.Accounts) {
		return fmt.Errorf("it holds %d wallets, %d backups and %d accounts instead of %d, %d and %d", len(s.Wallets), len(s.Backups), len(s.Accounts), len(t.Wallets), len(t.Backups), len(t.Accounts))
	}
	return nil
}

// sendOnce broadcasts tx and reports a refusal only the first time. (t.mu held.)
func (t *Tower) sendOnce(tw *TowerWallet, c *nodes.ChainConn, tx *wire.MsgTx, what string) bool {
	id := tx.TxHash().String()
	err := c.Send(tx)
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

func (t *Tower) WatchUTXO(tw *TowerWallet, tc *towerChain, v *talk.TowerUTXOVault) {
	c, name := tc.C, tc.cfg.Info.Name
	if name == "" {
		name = strings.ToUpper(tc.id)
	}
	// An old state published by the exchange: take its share with the
	// revocation secret before it can claim it after D2 blocks.
	for _, b := range v.Breaches {
		if b.Sent != "" {
			continue
		}
		if b.Exit != "" {
			exit, err := chainhash.NewHashFromStr(b.Exit)
			if err != nil {
				continue
			}
			if n, ok := c.Seen(*exit); !ok || n == 0 {
				continue // the state can't be there without it
			}
		}
		h, err := chainhash.NewHashFromStr(b.StateTxid)
		if err != nil {
			continue
		}
		if n, ok := c.Seen(*h); !ok || n == 0 {
			continue
		}
		tx, err := nodes.ParseTxHex(b.Sweep)
		if err != nil {
			continue
		}
		if _, ok := c.Unspent(tx.TxIn[0].PreviousOutPoint); !ok {
			continue // already swept (by the wallet itself, perhaps)
		}
		if t.sendOnce(tw, c, tx, fmt.Sprintf("the penalty sweep for old state #%d on %s", b.Index, name)) {
			b.Sent = tx.TxHash().String()
			tw.log("%s: the exchange published old state #%d of vault %s. Sent the penalty sweep that takes the exchange's share for you (%s).",
				name, b.Index, shortID(v.VaultID), shortID(b.Sent))
			t.Tell.Happened("An old state of a vault on " + name + " was published by the exchange, and the watchtower sent that wallet's penalty sweep.") // health/tell.go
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
		if n, ok := c.Seen(*h); !ok || n == 0 {
			continue
		}
		if _, ok := c.Unspent(wire.OutPoint{Hash: *h, Index: 0}); !ok {
			continue // a state was already published
		}
		tx, err := nodes.ParseTxHex(g.Latest)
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

// watchEVM looks at one vault. cv is what the contract said about it just now
// (if have; a new vault's contract is checked first), now the chain's time
// (-1: not asked yet).
func (t *Tower) watchEVM(tw *TowerWallet, te *TowerEVM, v *talk.TowerEVMVault, cv nodes.EthChainVault, have bool, now *int64) {
	id, ok := nodes.VaultNumber(v.Chain, v.VaultID)
	if at := te.contractOf(v, id, ok); at != "" {
		was := te.C.Contract
		te.C.Contract = at
		defer func() { te.C.Contract = was }() // it's this vault's, not the next one's
	}
	if te.C.Contract == "" || !ok || !te.IsVaults(te.C.Contract, v.PQ) {
		return
	}
	if !have {
		if te.direct++; te.direct > basics.PublicMost {
			return // the next round reads it without the lock
		}
		var err error
		if cv, err = te.C.ReadVaultID(id); err != nil {
			return
		}
	}
	v.Seen = true
	if cv.ExitDelay > 0 && (te.shortest == 0 || cv.ExitDelay < te.shortest) {
		te.shortest = cv.ExitDelay
	}
	v.Exiting = cv.ExitStart != 0
	name := nodes.EVMName(te.ID)
	if cv.Closed {
		v.Done, tw.touched = true, true
		return
	}
	if cv.ExitStart == 0 {
		return
	}
	if *now < 0 {
		*now = te.C.ChainTime()
	}
	if *now >= cv.ExitStart+cv.ExitDelay {
		return
	}
	if v.Pend != "" && te.C.Failed(v.Pend) {
		v.Pend, tw.touched = "", true // it didn't happen: submit again
	}
	if v.Pend != "" && te.C.Receipt(v.Pend) == 0 {
		return // its submission is waiting for a block
	}
	if !rules.Needs(cv, v.Index, v.UserSats, v.Least) {
		return
	}
	hash, err := te.C.Send(te.Addr(t), nil, te.C.SubmitFor(v.PQ, id, v.Index, v.UserSats, v.UserSig, v.ExchSig),
		&talk.TxInfo{Label: "Watchtower submits"}, "submitted", "refused")
	if err != nil {
		note := nodes.RevertReason(err)
		if nodes.FromWei(te.C.Balance(te.Addr(t))) < TowerFeeMin {
			note = fmt.Sprintf("it has too little test %s for fees at %s", te.ticker, te.Addr(t))
		}
		if note != v.Note {
			v.Note = note
			tw.log("%s: couldn't submit your newest state #%d of vault #%s: %s", name, v.Index, nodes.VaultName(id), note)
		}
		return
	}
	v.Pend, v.Note, tw.touched = hash, "", true
	what := "no state"
	if cv.HasBest {
		what = fmt.Sprintf("older state #%d", cv.BestNonce)
	}
	tw.log("%s: an exit of vault #%s is under way and the contract held %s, so it submitted your newest state #%d.", name, nodes.VaultName(id), what, v.Index)
}

func shortID(s string) string {
	if len(s) > 16 {
		return s[:8] + "…" + s[len(s)-6:]
	}
	return s
}

// statusFor is what a wallet sees about its watchtower. (t.mu held.)
func (t *Tower) statusFor(tw *TowerWallet) talk.TowerStatus {
	s := talk.TowerStatus{Print: tw.Print}
	if !t.LastCheck.IsZero() {
		s.LastCheck = t.LastCheck.Unix()
	}
	for id := range t.Chains {
		s.Chains = append(s.Chains, id)
	}
	for id := range t.EVM {
		s.Chains = append(s.Chains, id)
	}
	nodes.SortChains(s.Chains)
	for _, v := range tw.UTXO {
		if v.Done {
			continue
		}
		s.Vaults++
		for _, g := range v.Gens {
			if g.Latest != "" && g.Sent == "" {
				s.Ready++
			}
			n := talk.TowerNewest{Exit: g.ExitTxid, Index: g.LatestIndex, Agreed: g.Agreed, Marks: g.Marks}
			if tx, err := nodes.ParseTxHex(g.Latest); err == nil && g.Latest != "" {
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
		if te := t.EVM[v.Chain]; te != nil && nodes.FromWei(te.C.Balance(te.Addr(t))) < TowerFeeMin {
			s.FeeLow = append(s.FeeLow, v.Chain)
		}
	}
	if len(t.EVM) > 0 {
		s.FeeAddr = t.Addr
	}
	if te := t.EVM[basics.SolID]; te != nil {
		s.SolAddr = te.Addr(t)
	}
	s.Events = basics.LastOf(tw.Events, 20)
	return s
}

// ------------------------------------------------------------------ its page

type TowerView struct {
	FeeAddr   string
	SolAddr   string `json:",omitempty"` // its fee address on Solana
	Chains    []string
	LastCheck int64
	Wallets   []TowerWalletView
	Backups   int    // encrypted wallet backups it keeps (wallet/backup.go); it can't read them
	Accounts  int    // accounts (wallet/accounts.go); their wallets are among the backups
	Daily     string `json:",omitempty"` // its daily copies (store/save_daily.go)
	// AccountList: each account, for the operator (wallet/accounts.go).
	AccountList []TowerAccountView
	Shared      bool            // it has a secret link, which can be replaced (door/odd.go)
	Refused     []door.OddView  // what it refused lately
	Warnings    []string        // what looks wrong
	Tell        health.TellView // messages to the operator (health/tell.go)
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
	ws, told, odd := basics.WarnTexts(t.warnings(time.Now())), t.Tell.View(), t.Odd.View(door.OddShown)
	t.Mu.Lock()
	defer t.Mu.Unlock()
	out := TowerView{Backups: len(t.Backups), Accounts: len(t.Accounts), Daily: t.Daily.View(t.file), AccountList: t.AccountsView(),
		Shared: t.IsShared, Warnings: ws, Tell: told, Refused: odd}
	if len(t.EVM) > 0 {
		out.FeeAddr = t.Addr
	}
	if te := t.EVM[basics.SolID]; te != nil {
		out.SolAddr = te.Addr(t)
	}
	if !t.LastCheck.IsZero() {
		out.LastCheck = t.LastCheck.Unix()
	}
	for id := range t.Chains {
		out.Chains = append(out.Chains, id)
	}
	for id := range t.EVM {
		out.Chains = append(out.Chains, id)
	}
	nodes.SortChains(out.Chains)
	for acct, tw := range t.Wallets {
		wv := TowerWalletView{Name: tw.Name, Account: acct, Events: basics.LastOf(tw.Events, 15)}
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
				st = fmt.Sprintf("Watching, with %s ready to send if needed", basics.Plural(ready, "transaction"))
			}
			if sent > 0 {
				st += fmt.Sprintf("; sent %d", sent)
			}
			if v.Done {
				st = "Finished"
			}
			if _, ok := t.Chains[v.Chain]; !ok {
				st += " (this watchtower isn't running that chain)"
			}
			wv.Vaults = append(wv.Vaults, TowerVaultView{v.Chain, v.VaultID, st})
		}
		for _, v := range tw.EVM {
			st := fmt.Sprintf("Watching, with state #%d signed by both ready to submit if needed", v.Index)
			if v.Done {
				st = "Finished"
			}
			if _, ok := t.EVM[v.Chain]; !ok {
				st += " (this watchtower isn't running that chain)"
			}
			name := "#" + nodes.VaultLabel(v.Chain, v.VaultID)
			if v.PQ {
				name = "quantum-resistant #" + v.VaultID
			}
			wv.Vaults = append(wv.Vaults, TowerVaultView{v.Chain, name, st})
		}
		sort.Slice(wv.Vaults, func(i, j int) bool {
			a, b := wv.Vaults[i], wv.Vaults[j]
			if a.Chain != b.Chain {
				return nodes.ChainOrder(a.Chain) < nodes.ChainOrder(b.Chain)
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

type TowerSave struct {
	Version    int
	Key        basics.KeyHex // the fee key on the EVM chains
	Wallets    map[string]*TowerWallet
	AdminToken string                 `json:",omitempty"` // shared mode: for its page
	Tell       string                 `json:",omitempty"` // where messages to the operator go (health/tell.go)
	Backups    map[string]*BackupRec  `json:",omitempty"` // encrypted wallet backups (wallet/backup.go)
	Accounts   map[string]*AccountRec `json:",omitempty"` // accounts (wallet/accounts.go)
	Sent       map[string][]string    `json:",omitempty"` // by chain: transactions not in a block yet (nodes/btc_again.go)
	Changes    string                 `json:",omitempty"` // the changes file that goes with it (store/save_changes.go)
}

func (t *Tower) SaveTo(path string) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.file, t.Log = path, store.ChangeLog{}
	t.Save()
}

// Save writes what changed, if anything did (t.mu held; store/save_changes.go).
func (t *Tower) Save() {
	if t.file == "" || runtime.GOOS == "js" { // (a browser has a watchtower only for practice, app_rob.go)
		return
	}
	var err error
	if t.SaveErr == "" && t.Log.Goes(t.file) {
		if err = t.saveChanges(); err == nil {
			return
		}
	}
	t.saveAll(t.Record(true), err)
}

func (t *Tower) saveChanges() error {
	now := t.Record(false)
	cs, err := store.ChangesBetween(t.saved, now)
	if err != nil {
		return err
	}
	if len(cs) > 0 {
		if err := t.Log.Add(cs, nil); err != nil {
			return err
		}
	}
	t.saved = now
	if store.CheckSaves {
		if missed, err := store.ChangesBetween(now, t.Record(true)); err != nil || len(missed) > 0 {
			panic(fmt.Sprintf("the watchtower's save missed something: %v %+v", err, missed))
		}
	}
	return nil
}

func (t *Tower) saveAll(s *TowerSave, was error) {
	err := t.Log.Begin(t.file, func(id string) ([]byte, error) {
		s := *s
		s.Version, s.Changes = store.ChangesVersion, id
		return json.Marshal(s)
	})
	if err != nil {
		if was != nil {
			err = was
		}
		if msg := err.Error(); msg != t.SaveErr {
			t.SaveErr = msg
			fmt.Println("Couldn't save the watchtower's data:", msg)
		}
		return
	}
	t.saved, t.SaveErr = s, ""
}

// fold puts the changes into the file when it's time to (t.mu held).
func (t *Tower) fold(now time.Time) {
	if t.SaveErr != "" || !t.Log.Goes(t.file) || !t.Log.Due(now) {
		return
	}
	s := t.Record(true)
	if missed, _ := store.ChangesBetween(t.saved, s); len(missed) > 0 {
		fmt.Printf("A mistake in the program: %d changes weren't saved right away (%s). They are now.\n", len(missed), strings.Join(missed[0].P, "/"))
	}
	t.saveAll(s, nil)
}

// SaveAndStop leaves one complete file behind when the program stops. It
// keeps the watchtower locked, so nothing changes after it.
func (t *Tower) SaveAndStop() {
	t.Mu.Lock()
	if t.file == "" {
		return
	}
	data, err := json.Marshal(t.Record(true))
	if err == nil {
		err = store.WriteStored(t.file, data)
	}
	if err != nil {
		fmt.Println("Couldn't put the watchtower's data into one file:", err) // (the file and its changes are still there)
		return
	}
	os.Remove(store.ChangesFile(t.file))
}

// Record is everything the watchtower keeps, as it is now (t.mu held): its
// own copy, so what changes later shows. Wallets nobody touched since the
// last save keep the copy made then; all makes every copy again.
func (t *Tower) Record(all bool) *TowerSave {
	sent := map[string][]string{}
	for id, tc := range t.Chains {
		if recs := tc.C.SentRecs(); len(recs) > 0 {
			sent[id] = recs
		}
	}
	for id, te := range t.EVM {
		if recs := te.C.Out.Recs(); len(recs) > 0 && !basics.IsUSD(id) {
			sent[id] = recs
		}
	}
	s := &TowerSave{Version: store.SaveVersion, Key: basics.KeyRec(t.key), Wallets: make(map[string]*TowerWallet, len(t.Wallets)), AdminToken: t.AdminToken, Tell: t.Tell.Addr(),
		Backups: make(map[string]*BackupRec, len(t.Backups)), Accounts: make(map[string]*AccountRec, len(t.Accounts)), Sent: sent}
	for id, tw := range t.Wallets {
		if !all && !tw.touched && t.saved != nil && t.saved.Wallets[id] != nil {
			s.Wallets[id] = t.saved.Wallets[id]
			continue
		}
		s.Wallets[id] = tw.copy()
		if !all {
			tw.touched = false
		}
	}
	for id, b := range t.Backups {
		if !all && !b.touched && t.saved != nil {
			if was := t.saved.Backups[id]; was != nil && b.same(was) {
				s.Backups[id] = was
				continue
			}
		}
		if !all {
			b.touched = false
		}
		b := *b
		s.Backups[id] = &b
	}
	for id, a := range t.Accounts {
		// (Touched isn't enough: a sign-in saves on the way, and goes on.)
		if !all && !a.touched && t.saved != nil {
			if was := t.saved.Accounts[id]; was != nil && a.same(was) {
				s.Accounts[id] = was
				continue
			}
		}
		if !all {
			a.touched = false
		}
		a := *a
		s.Accounts[id] = &a
	}
	return s
}

func (tw *TowerWallet) copy() *TowerWallet {
	out := *tw
	out.UTXO, out.EVM = make(map[string]*talk.TowerUTXOVault, len(tw.UTXO)), make(map[string]*talk.TowerEVMVault, len(tw.EVM))
	for k, v := range tw.UTXO {
		v := *v
		v.Gens, v.Breaches = copies(v.Gens), copies(v.Breaches)
		out.UTXO[k] = &v
	}
	for k, v := range tw.EVM {
		v := *v
		out.EVM[k] = &v
	}
	return &out
}

func copies[T any](from []*T) []*T {
	all, out := make([]T, len(from)), make([]*T, len(from))
	for i, p := range from {
		all[i] = *p
		out[i] = &all[i]
	}
	return out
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
	var s TowerSave
	if err := json.Unmarshal(data, &s); err != nil {
		return false, fmt.Errorf("%s is damaged: %v", path, err)
	}
	if s.Version != store.SaveVersion && s.Version != store.ChangesVersion {
		return false, fmt.Errorf("%s was saved by a different version", path)
	}
	if err := store.ReadChanges(path, s.Changes, nil, func(cs []store.Change) error { return store.MakeChanges(&s, cs) }); err != nil {
		return false, err
	}
	k, err := s.Key.Key()
	if err != nil {
		return false, err
	}
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.key, t.Addr = k, nodes.EthAddress(k)
	t.AdminToken = s.AdminToken
	t.Tell.Load(s.Tell)
	t.Backups, t.Accounts = s.Backups, s.Accounts
	dropEmpty(t.Backups)
	dropEmpty(t.Accounts)
	dropEmpty(s.Wallets)
	for id, tc := range t.Chains {
		if err := tc.C.SentLoad(s.Sent[id]); err != nil {
			return false, fmt.Errorf("%s is damaged: %v", path, err)
		}
	}
	for id, te := range t.EVM {
		te.C.Sender = te.Addr(t)
		if !basics.IsUSD(id) {
			te.C.SentLoad(s.Sent[id])
		}
	}
	t.Wallets = map[string]*TowerWallet{}
	for id, tw := range s.Wallets {
		if tw.UTXO == nil {
			tw.UTXO = map[string]*talk.TowerUTXOVault{}
		}
		if tw.EVM == nil {
			tw.EVM = map[string]*talk.TowerEVMVault{}
		}
		dropEmpty(tw.UTXO)
		dropEmpty(tw.EVM)
		for _, v := range tw.UTXO {
			v.Gens, v.Breaches = noEmpty(v.Gens), noEmpty(v.Breaches)
		}
		t.Wallets[id] = tw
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
