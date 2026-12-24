package main

// Proof of reserves (separate programs). Once an hour, if anything changed,
// the exchange writes down what it owes every account (its cash, and its
// side of each open vault in the vault's latest state) in a Merkle sum tree,
// shows the tree's root and totals on a public page (/reserves), lists the
// open vaults' coins on their chains, and records a digest of all that in a
// transaction from its own address on an EVM chain (Sepolia on the public
// test networks). Each wallet asks for its own entry and the path from it to
// the root, and checks by itself: the path, its cash, its vaults (against
// the states it signed), that its vaults' coins are in the list, and the
// record on the chain.
//
// What this shows: the totals the exchange admits to, that every wallet
// that checks is counted with the right amounts, and that the vaults' coins
// are on the chains. What it doesn't: a wallet that never checks could be
// left out unnoticed; the list of vault coins isn't proven to be vaults
// (each wallet only finds its own); test cash is a number the exchange
// keeps, with nothing on a chain behind it; and a path shows the totals of
// the other branches it passes. Our own design, not audited.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	reservesKeep    = 24                       // snapshots the exchange keeps
	reservesGasRoom = 100_000                  // units (0.001 of a coin) the exchange needs on the recording chain
	reservesTag     = "castlekeep-reserves-1:" // in front of the digest in the recording transaction
	reservesPath    = "/v1/reserves"
	reservesProof   = "/v1/reserves/proof"
)

var (
	reservesEvery = time.Hour   // how often the exchange looks for changes
	reservesLook  = time.Minute // how often a wallet looks for a new snapshot
)

// ReserveLeaf is one account's entry in a snapshot.
type ReserveLeaf struct {
	Salt    []byte // 32 random bytes, new in every snapshot, so the tree doesn't show who is in it
	Account string
	CashSeq int64 // how many times the account's cash had changed
	Cash    int64 // cents
	Vaults  []ReserveVault
}

// ReserveVault is the account's side of one open vault.
type ReserveVault struct {
	Chain, Vault string
	State        int   // the state's number
	User         int64 // the account's side in that state
}

// ReserveAsset is one open vault's coins on its chain.
type ReserveAsset struct {
	Chain    string
	Tx       string `json:",omitempty"` // Bitcoin, Litecoin: the vault's output
	Vout     uint32 `json:",omitempty"`
	Contract string `json:",omitempty"` // EVM: the contract and the vault's number on it
	ID       string `json:",omitempty"`
	Sats     int64
}

// ReserveStep is one step of the path from a leaf to the root: the other
// branch's hash and totals.
type ReserveStep struct {
	Hash []byte
	Sums []int64
	Left bool // the other branch is on the left
}

// ReserveAnchor is the transaction that records a snapshot's digest.
type ReserveAnchor struct {
	Chain    string
	From     string `json:",omitempty"`
	Tx       string `json:",omitempty"`
	Status   string // "waiting", "recorded", "failed" or "not sent"
	Note     string `json:",omitempty"`
	Explorer string `json:",omitempty"` // public networks: the block explorer
}

// ReservesSnap is what anyone may see of a snapshot.
type ReservesSnap struct {
	N        int
	Time     string   // RFC 3339, UTC
	Columns  []string // "cash", then the chains
	Root     string   // hex
	Sums     []int64  // per column: cents for cash, coin units (1e-8) for the chains
	Accounts int
	Assets   []ReserveAsset
	Digest   string         // hex: sha256 of everything above, recorded on a chain
	Anchor   *ReserveAnchor `json:",omitempty"`
}

type ReservesResp struct {
	On        bool
	Snaps     []ReservesSnap    // newest first
	Tickers   map[string]string // chain -> ticker
	Names     map[string]string // chain -> name
	Explorers map[string]string // chain -> block explorer (public networks)
}

type ReservesProofReq struct {
	Account string
	N       int // 0: the newest
}

type ReservesProofResp struct {
	N     int
	Found bool // false: the snapshot owes this account nothing
	Leaf  ReserveLeaf
	Path  []ReserveStep
}

// ------------------------------------------------------------------ the tree

func resInt(b []byte, v int64) []byte { return binary.BigEndian.AppendUint64(b, uint64(v)) }
func resStr(b []byte, s string) []byte {
	return append(binary.BigEndian.AppendUint32(b, uint32(len(s))), s...)
}

type resNode struct {
	hash []byte
	sums []int64
}

func resCol(cols []string, c string) int {
	for i, x := range cols {
		if x == c {
			return i
		}
	}
	return -1
}

// resLeaf is a leaf's hash and totals: its cash, then its side of the
// vaults on each chain.
func resLeaf(l ReserveLeaf, cols []string) (resNode, error) {
	if len(l.Salt) != 32 {
		return resNode{}, errors.New("an entry's salt isn't 32 bytes")
	}
	if l.Cash < 0 || l.CashSeq < 0 {
		return resNode{}, errors.New("an entry has a negative amount")
	}
	sums := make([]int64, len(cols))
	sums[0] = l.Cash
	b := append([]byte{0}, l.Salt...)
	b = resStr(b, l.Account)
	b = resInt(b, l.CashSeq)
	b = resInt(b, l.Cash)
	b = resInt(b, int64(len(l.Vaults)))
	for _, v := range l.Vaults {
		i := resCol(cols, v.Chain)
		if i < 1 || v.User < 0 || v.State < 0 || sums[i]+v.User < sums[i] {
			return resNode{}, errors.New("an entry has a vault on an unknown chain or a negative amount")
		}
		sums[i] += v.User
		b = resStr(b, v.Chain)
		b = resStr(b, v.Vault)
		b = resInt(b, int64(v.State))
		b = resInt(b, v.User)
	}
	h := sha256.Sum256(b)
	return resNode{h[:], sums}, nil
}

func resEmpty(n int) resNode {
	h := sha256.Sum256([]byte{2})
	return resNode{h[:], make([]int64, n)}
}

// resJoin is a parent: its hash covers both children's hashes and totals,
// and its totals are their sums. No total may be negative, so a branch
// can't hide what another owes.
func resJoin(l, r resNode) (resNode, error) {
	if len(l.hash) != 32 || len(r.hash) != 32 || len(l.sums) != len(r.sums) {
		return resNode{}, errors.New("a branch has the wrong size")
	}
	b := append([]byte{1}, l.hash...)
	for _, s := range l.sums {
		b = resInt(b, s)
	}
	b = append(b, r.hash...)
	for _, s := range r.sums {
		b = resInt(b, s)
	}
	sums := make([]int64, len(l.sums))
	for i := range sums {
		if l.sums[i] < 0 || r.sums[i] < 0 || l.sums[i]+r.sums[i] < l.sums[i] {
			return resNode{}, errors.New("a branch has a negative total")
		}
		sums[i] = l.sums[i] + r.sums[i]
	}
	h := sha256.Sum256(b)
	return resNode{h[:], sums}, nil
}

// resTree builds every level of the tree, leaves first, padded with empty
// leaves to a power of two.
func resTree(nodes []resNode, cols int) ([][]resNode, error) {
	size := 1
	for size < len(nodes) {
		size *= 2
	}
	level := append([]resNode{}, nodes...)
	for len(level) < size {
		level = append(level, resEmpty(cols))
	}
	levels := [][]resNode{level}
	for len(level) > 1 {
		next := make([]resNode, len(level)/2)
		for i := range next {
			n, err := resJoin(level[2*i], level[2*i+1])
			if err != nil {
				return nil, err
			}
			next[i] = n
		}
		levels = append(levels, next)
		level = next
	}
	return levels, nil
}

func resPathOf(levels [][]resNode, i int) []ReserveStep {
	var path []ReserveStep
	for _, level := range levels[:len(levels)-1] {
		sib := i ^ 1
		path = append(path, ReserveStep{Hash: level[sib].hash, Sums: level[sib].sums, Left: sib < i})
		i /= 2
	}
	return path
}

// resVerify climbs from a leaf along the path and compares with the root.
func resVerify(leaf resNode, path []ReserveStep, root resNode) error {
	if len(path) > 40 {
		return errors.New("the path is too long")
	}
	n := leaf
	for _, s := range path {
		var err error
		if s.Left {
			n, err = resJoin(resNode{s.Hash, s.Sums}, n)
		} else {
			n, err = resJoin(n, resNode{s.Hash, s.Sums})
		}
		if err != nil {
			return err
		}
	}
	if !bytes.Equal(n.hash, root.hash) || len(n.sums) != len(root.sums) {
		return errors.New("the path doesn't lead to the published root")
	}
	for i := range n.sums {
		if n.sums[i] != root.sums[i] {
			return errors.New("the path doesn't add up to the published totals")
		}
	}
	return nil
}

// root is the snapshot's published root as a node.
func (s ReservesSnap) root() (resNode, error) {
	h, err := hex.DecodeString(s.Root)
	if err != nil || len(h) != 32 || len(s.Sums) != len(s.Columns) || len(s.Columns) == 0 || s.Columns[0] != "cash" {
		return resNode{}, errors.New("the snapshot's root is malformed")
	}
	return resNode{h, s.Sums}, nil
}

// digest is the sha256 of everything the page shows about the snapshot
// except the record itself; this is what goes on the chain.
func (s ReservesSnap) digest() []byte {
	b := []byte(reservesTag)
	b = resInt(b, int64(s.N))
	b = resStr(b, s.Time)
	b = resInt(b, int64(len(s.Columns)))
	for _, c := range s.Columns {
		b = resStr(b, c)
	}
	b = resStr(b, s.Root)
	b = resInt(b, int64(len(s.Sums)))
	for _, v := range s.Sums {
		b = resInt(b, v)
	}
	b = resInt(b, int64(s.Accounts))
	b = resInt(b, int64(len(s.Assets)))
	for _, a := range s.Assets {
		b = resStr(b, a.Chain)
		b = resStr(b, a.Tx)
		b = resInt(b, int64(a.Vout))
		b = resStr(b, a.Contract)
		b = resStr(b, a.ID)
		b = resInt(b, a.Sats)
	}
	h := sha256.Sum256(b)
	return h[:]
}

// anchorData is the recording transaction's data: the tag, then the digest.
func anchorData(digest []byte) string {
	return "0x" + hex.EncodeToString(append([]byte(reservesTag), digest...))
}

func (a ReserveAsset) same(b ReserveAsset) bool {
	return a.Chain == b.Chain && a.Tx == b.Tx && a.Vout == b.Vout && strings.EqualFold(a.Contract, b.Contract) && a.ID == b.ID
}

// reserveOut is the newest generation of a Bitcoin or Litecoin vault whose
// output is still unspent, and its amount; nil when there's no deposit yet
// or an exit has started.
// (nil: none, it's in an exit or closed; an error: the node didn't answer.)
func reserveOut(c *chainConn, gens []*vgen) (*vgen, int64, error) {
	for i := len(gens) - 1; i >= 0; i-- {
		if a, ok := c.unspent(gens[i].vaultOut); ok {
			return gens[i], a, nil
		} else if !c.spent(gens[i].vaultOut) {
			return nil, 0, errors.New("the node isn't answering")
		}
	}
	return nil, 0, nil
}

// ------------------------------------------------------------------ exchange

type reservesCfg struct {
	On     bool   // a snapshot every hour when something changed
	Chain  string // where the digest is recorded ("": nowhere)
	set    bool   // the operator chose (or a saved file had) a setting
	snaps  []*resSnap
	last   time.Time                                      // the last look for changes
	looked time.Time                                      // the last look at waiting records
	err    string                                         // why the last look took no snapshot, if it couldn't
	cheat  func(map[string]*ReserveLeaf, *[]ReserveAsset) // tests only: the exchange lies
}

// resSnap is a snapshot with every entry, saved so wallets can ask later.
type resSnap struct {
	Pub    ReservesSnap
	Leaves []ReserveLeaf // in the tree's order
	Print  string        // what was counted, without the salts
}

type reservesRec struct {
	On    bool
	Chain string
	Snaps []*resSnap
}

type ReservesSetReq struct {
	On    *bool
	Chain *string
	Now   bool // take a snapshot now
}

// XReservesView is the admin page's view.
type XReservesView struct {
	On      bool
	Chain   string
	Chains  []string // the EVM chains it could record on
	Last    *ReservesSnap
	Count   int
	Next    string
	Problem string `json:",omitempty"`
}

// cashMove changes an account's cash and counts the change: a wallet checks
// its cash in a snapshot by this count.
func (x *Exchange) cashMove(acct string, delta int64) {
	x.cash[acct] += delta
	if x.cashSeq == nil {
		x.cashSeq = map[string]int64{}
	}
	x.cashSeq[acct]++
}

// DefaultReserves turns hourly snapshots on, recorded on the first EVM
// chain the exchange runs (Ethereum's test network if it runs it), unless
// the operator chose otherwise. NewExchange alone leaves them off (tests).
func (x *Exchange) DefaultReserves() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.reserves.set {
		x.reserves.On, x.reserves.Chain = true, x.reserveChainDefault()
	}
}

func (x *Exchange) reserveChainDefault() string {
	for _, c := range evmChains {
		if x.evm[c.ID] != nil {
			return c.ID
		}
	}
	return ""
}

// reserveColumns: cash, then every chain the exchange runs.
func (x *Exchange) reserveColumns() []string {
	var ids []string
	for id := range x.chains {
		ids = append(ids, id)
	}
	for id := range x.evm {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return chainOrder(ids[i]) < chainOrder(ids[j]) })
	return append([]string{"cash"}, ids...)
}

// reserveCount is what the exchange owes each account now, and the open
// vaults' coins (x.mu held). A vault counts while its coins are in it: from
// its deposit until an exit or settlement spends it.
// It fails if a chain can't be asked: a snapshot without that chain's vaults
// would look to their owners as if they had been left out.
func (x *Exchange) reserveCount() (map[string]*ReserveLeaf, []ReserveAsset, error) {
	leaves := map[string]*ReserveLeaf{}
	leaf := func(a string) *ReserveLeaf {
		if leaves[a] == nil {
			leaves[a] = &ReserveLeaf{Account: a, Cash: max(x.cash[a], 0), CashSeq: x.cashSeq[a]}
		}
		return leaves[a]
	}
	for a, c := range x.cash {
		if c != 0 {
			leaf(a)
		}
	}
	for a := range x.cashSeq {
		leaf(a)
	}
	var assets []ReserveAsset
	for _, v := range x.vaults {
		xc := x.chains[v.chain]
		if xc == nil || !v.opened || v.closed != "" || len(v.states) == 0 {
			continue
		}
		g, amt, err := reserveOut(xc.c, v.gens)
		if err != nil {
			return nil, nil, userErr("The %s node isn't answering, so the vaults there can't be counted. The exchange tries again soon.", xc.cfg.Info.Name)
		}
		if g == nil {
			continue
		}
		st := v.latest()
		l := leaf(v.account)
		l.Vaults = append(l.Vaults, ReserveVault{v.chain, v.id, st.Index, st.UserSats})
		assets = append(assets, ReserveAsset{Chain: v.chain, Tx: g.vaultOut.Hash.String(), Vout: g.vaultOut.Index, Sats: amt})
	}
	for id, xe := range x.evm {
		for key, v := range xe.vaults {
			if v.closed || len(v.states) == 0 || v.id == nil {
				continue
			}
			e := xe.cv(v)
			cv, err := e.readVaultID(v.id)
			if err != nil {
				return nil, nil, userErr("The %s node isn't answering, so the vaults there can't be counted. The exchange tries again soon.", evmName(id))
			}
			if cv.closed || cv.exitStart != 0 || cv.amount <= 0 {
				continue
			}
			st := v.latest()
			l := leaf(v.account)
			l.Vaults = append(l.Vaults, ReserveVault{id, key, st.Index, st.UserSats})
			assets = append(assets, ReserveAsset{Chain: id, Contract: e.contract, ID: key, Sats: cv.amount})
		}
	}
	for _, l := range leaves {
		sort.Slice(l.Vaults, func(i, j int) bool {
			a, b := l.Vaults[i], l.Vaults[j]
			return a.Chain < b.Chain || a.Chain == b.Chain && a.Vault < b.Vault
		})
	}
	sortAssets(assets)
	return leaves, assets, nil
}

func sortAssets(a []ReserveAsset) {
	sort.Slice(a, func(i, j int) bool {
		x, y := a[i], a[j]
		if chainOrder(x.Chain) != chainOrder(y.Chain) {
			return chainOrder(x.Chain) < chainOrder(y.Chain)
		}
		if x.Tx != y.Tx {
			return x.Tx < y.Tx
		}
		if x.Vout != y.Vout {
			return x.Vout < y.Vout
		}
		if x.Contract != y.Contract {
			return x.Contract < y.Contract
		}
		return x.ID < y.ID
	})
}

// reservesSnap takes a snapshot (x.mu held). Without force it takes none
// when nothing changed since the last one, or when no one is owed anything
// and there was never a snapshot.
func (x *Exchange) reservesSnap(now time.Time, force bool) (*resSnap, error) {
	leaves, assets, err := x.reserveCount()
	if err != nil {
		return nil, err
	}
	if x.reserves.cheat != nil {
		x.reserves.cheat(leaves, &assets)
	}
	cols := x.reserveColumns()
	var accts []string
	for a := range leaves {
		accts = append(accts, a)
	}
	sort.Strings(accts)
	var plain []ReserveLeaf
	for _, a := range accts {
		plain = append(plain, *leaves[a])
	}
	pb, _ := json.Marshal(struct {
		C []string
		L []ReserveLeaf
		A []ReserveAsset
	}{cols, plain, assets})
	ph := sha256.Sum256(pb)
	print := hex.EncodeToString(ph[:])
	snaps := x.reserves.snaps
	if !force && (len(snaps) > 0 && snaps[len(snaps)-1].Print == print || len(snaps) == 0 && len(leaves) == 0) {
		return nil, nil
	}

	type entry struct {
		l ReserveLeaf
		n resNode
	}
	var list []entry
	for _, l := range plain {
		l.Salt = make([]byte, 32)
		rand.Read(l.Salt)
		n, err := resLeaf(l, cols)
		if err != nil {
			return nil, err
		}
		list = append(list, entry{l, n})
	}
	sort.Slice(list, func(i, j int) bool { return bytes.Compare(list[i].n.hash, list[j].n.hash) < 0 })
	var nodes []resNode
	s := &resSnap{Print: print}
	for _, e := range list {
		nodes = append(nodes, e.n)
		s.Leaves = append(s.Leaves, e.l)
	}
	levels, err := resTree(nodes, len(cols))
	if err != nil {
		return nil, err
	}
	root := levels[len(levels)-1][0]
	n := 1
	if len(snaps) > 0 {
		n = snaps[len(snaps)-1].Pub.N + 1
	}
	s.Pub = ReservesSnap{N: n, Time: now.UTC().Format(time.RFC3339), Columns: cols, Root: hex.EncodeToString(root.hash),
		Sums: root.sums, Accounts: len(list), Assets: assets}
	if s.Pub.Assets == nil {
		s.Pub.Assets = []ReserveAsset{}
	}
	d := s.Pub.digest()
	s.Pub.Digest = hex.EncodeToString(d)
	s.Pub.Anchor = x.reserveRecord(d)
	x.reserves.snaps = append(snaps, s)
	if len(x.reserves.snaps) > reservesKeep {
		x.reserves.snaps = x.reserves.snaps[len(x.reserves.snaps)-reservesKeep:]
	}
	return s, nil
}

// reserveRecord sends a transaction from the exchange's address to itself
// carrying the digest (x.mu held).
func (x *Exchange) reserveRecord(digest []byte) *ReserveAnchor {
	id := x.reserves.Chain
	if id == "" {
		return nil
	}
	a := &ReserveAnchor{Chain: id, Status: "not sent"}
	xe := x.evm[id]
	if xe == nil {
		a.Note = "the exchange doesn't run that chain now"
		return a
	}
	a.From = xe.addr
	if xe.c.public {
		c, _ := evmByID(id)
		a.Explorer = c.Explorer
	}
	if xe.c.balance(xe.addr).Cmp(toWei(reservesGasRoom)) < 0 {
		a.Note = fmt.Sprintf("the exchange's address holds less than %s for the fee", fmtCoin(reservesGasRoom, xe.ticker))
		return a
	}
	tx := map[string]string{"from": xe.addr, "to": xe.addr, "data": anchorData(digest)}
	hash, err := xe.c.sendRaw(tx, &TxInfo{Label: "Proof of reserves"}, "Proof of reserves recorded", "Proof of reserves refused")
	if err != nil {
		a.Note = revertReason(err)
		return a
	}
	a.Tx, a.Status = hash, "waiting"
	return a
}

// reserveLook updates records still waiting for a block (x.mu held).
func (x *Exchange) reserveLook() {
	for _, s := range x.reserves.snaps {
		a := s.Pub.Anchor
		if a == nil || a.Status != "waiting" || x.evm[a.Chain] == nil {
			continue
		}
		switch c := x.evm[a.Chain].c; c.receipt(a.Tx) {
		case 0:
			c.lost(a.Tx)
		case 1:
			a.Status = "recorded"
		case -1:
			a.Status = "failed"
		}
	}
}

// reservesTick, from Tick: a snapshot once reservesEvery has passed since
// the last one, if anything changed (x.mu held).
func (x *Exchange) reservesTick(now time.Time) {
	r := &x.reserves
	if !r.On {
		return
	}
	if now.Sub(r.looked) >= 15*time.Second {
		r.looked = now
		x.reserveLook()
	}
	if n := len(r.snaps); n > 0 {
		if t, err := time.Parse(time.RFC3339, r.snaps[n-1].Pub.Time); err == nil && now.Sub(t) < reservesEvery {
			return
		}
	}
	// Before the first snapshot (no one owed anything yet), look every minute.
	every := reservesEvery
	if len(r.snaps) == 0 {
		every = min(every, time.Minute)
	}
	if !r.last.IsZero() && now.Sub(r.last) < every {
		return
	}
	r.last = now
	if _, err := x.reservesSnap(now, false); err != nil {
		if msg := err.Error(); msg != r.err {
			r.err = msg
			fmt.Println("Proof of reserves: couldn't take a snapshot:", msg)
		}
		if every > time.Minute {
			r.last = now.Add(time.Minute - every) // again in a minute
		}
		return
	}
	r.err = ""
}

// ReservesNow takes a snapshot now, even if nothing changed (admin page, tests).
func (x *Exchange) ReservesNow() (ReservesSnap, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	s, err := x.reservesSnap(time.Now(), true)
	if err != nil {
		return ReservesSnap{}, err
	}
	return s.Pub, nil
}

func (x *Exchange) reserveSnap(n int) *resSnap {
	snaps := x.reserves.snaps
	if n == 0 && len(snaps) > 0 {
		return snaps[len(snaps)-1]
	}
	for _, s := range snaps {
		if s.Pub.N == n {
			return s
		}
	}
	return nil
}

// Reserves is the public page's data.
func (x *Exchange) Reserves() ReservesResp {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.reserveLook()
	out := ReservesResp{On: x.reserves.On, Snaps: []ReservesSnap{}, Tickers: map[string]string{}, Names: map[string]string{}, Explorers: map[string]string{}}
	for i := len(x.reserves.snaps) - 1; i >= 0; i-- {
		p := x.reserves.snaps[i].Pub
		if p.Anchor != nil {
			a := *p.Anchor
			p.Anchor = &a
		}
		out.Snaps = append(out.Snaps, p)
	}
	for id, xc := range x.chains {
		out.Tickers[id], out.Names[id] = xc.cfg.Info.Ticker, xc.cfg.Info.Name
		if xc.cfg.Network == "signet" {
			out.Explorers[id] = signetExplorer
		}
	}
	for id, xe := range x.evm {
		out.Tickers[id], out.Names[id] = xe.ticker, evmName(id)
		if xe.c.public {
			c, _ := evmByID(id)
			out.Names[id], out.Explorers[id] = c.netName(), c.Explorer
		}
	}
	return out
}

// reservesProofFor gives an account its entry and the path to the root.
func (x *Exchange) reservesProofFor(r ReservesProofReq) (ReservesProofResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	s := x.reserveSnap(r.N)
	if s == nil {
		return ReservesProofResp{}, userErr("No snapshot %d.", r.N)
	}
	out := ReservesProofResp{N: s.Pub.N}
	var nodes []resNode
	at := -1
	for i, l := range s.Leaves {
		n, err := resLeaf(l, s.Pub.Columns)
		if err != nil {
			return ReservesProofResp{}, err
		}
		nodes = append(nodes, n)
		if l.Account == r.Account {
			at = i
		}
	}
	if at < 0 {
		return out, nil
	}
	levels, err := resTree(nodes, len(s.Pub.Columns))
	if err != nil {
		return ReservesProofResp{}, err
	}
	out.Found, out.Leaf, out.Path = true, s.Leaves[at], resPathOf(levels, at)
	return out, nil
}

// reservesSet changes the setting or takes a snapshot (admin page).
func (x *Exchange) reservesSet(r ReservesSetReq) (XReservesView, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if r.Chain != nil {
		if *r.Chain != "" && x.evm[*r.Chain] == nil {
			return XReservesView{}, userErr("The exchange doesn't run that chain.")
		}
		if x.evm[solID] != nil && *r.Chain == solID {
			return XReservesView{}, userErr("Snapshots can't be recorded on Solana. Pick one of the Ethereum-style networks.")
		}
		x.reserves.Chain = *r.Chain
	}
	if r.On != nil {
		x.reserves.On = *r.On
	}
	if r.On != nil || r.Chain != nil {
		x.reserves.set = true
	}
	if r.Now {
		if _, err := x.reservesSnap(time.Now(), true); err != nil {
			return XReservesView{}, userErr("Couldn't take a snapshot: %v", err)
		}
	}
	return x.reservesAdmin(), nil
}

// reservesAdmin is the admin page's view (x.mu held).
func (x *Exchange) reservesAdmin() XReservesView {
	r := x.reserves
	v := XReservesView{On: r.On, Chain: r.Chain, Count: len(r.snaps), Chains: []string{}}
	for _, c := range evmChains {
		if x.evm[c.ID] != nil {
			v.Chains = append(v.Chains, c.ID)
		}
	}
	if n := len(r.snaps); n > 0 {
		p := r.snaps[n-1].Pub
		v.Last = &p
		if t, err := time.Parse(time.RFC3339, p.Time); err == nil && r.On {
			v.Next = t.Add(reservesEvery).Local().Format("15:04") + ", if anything changed"
		}
	} else if r.On {
		v.Next = "as soon as someone has cash or a vault"
	}
	return v
}

func (x *Exchange) reservesRecord() *reservesRec {
	if !x.reserves.set && len(x.reserves.snaps) == 0 {
		return nil
	}
	r := &reservesRec{On: x.reserves.On, Chain: x.reserves.Chain}
	for _, s := range x.reserves.snaps {
		s := *s
		if a := s.Pub.Anchor; a != nil { // (the only part that still changes)
			now := *a
			s.Pub.Anchor = &now
		}
		r.Snaps = append(r.Snaps, &s)
	}
	return r
}

func (x *Exchange) reservesLoad(r *reservesRec) {
	if r == nil {
		return
	}
	x.reserves.On, x.reserves.Chain, x.reserves.snaps, x.reserves.set = r.On, r.Chain, r.Snaps, true
}

// reservesPage serves the public page.
func reservesPage(w http.ResponseWriter, r *http.Request) {
	b, _ := exchangeFS.ReadFile("web/reserves.html")
	servePage(w, string(b))
}

// ------------------------------------------------------------------ wallet

// ReservesCheck is a wallet's check of one snapshot.
type ReservesCheck struct {
	N       int
	Time    string // when the exchange took it
	Checked string // when the wallet checked it
	Items   []ReserveItem
	Bad     int
	Skipped int
	again   bool // something skipped may check out on another look (a record waiting for a block, say)
}

// ReserveItem is one line of the check.
type ReserveItem struct {
	What   string
	Result string // "ok", "bad" or "skip" (couldn't be checked this time)
	Note   string
}

// ReservesView is the page's view.
type ReservesView struct {
	On    bool   // the exchange keeps snapshots
	Page  string // the exchange's public page
	Check *ReservesCheck
	Err   string
}

type wReserves struct {
	at       time.Time
	err      string
	on       bool
	check    *ReservesCheck
	seenOpen map[string]int // chain/vault -> the newest snapshot when the wallet first saw it open
	cash     *resCashSeen   // what the exchange showed at the last check
}

type resCashSeen struct {
	seq, cents int64
	n          int // the newest snapshot then: any later one must count at least this
}

// resOwn is one of the wallet's open vaults, from its own records.
type resOwn struct {
	key, what string
	latest    int
	user      map[int]int64  // the wallet's side in each state it signed
	asset     ReserveAsset   // what the list of vault coins should show
	older     []ReserveAsset // or did, before the exchange added coins to the vault
}

// reservesOwn lists the wallet's vaults whose coins are in the vault (w.mu held).
func (w *Wallet) reservesOwn() []*resOwn {
	var out []*resOwn
	for id, wc := range w.chains {
		v := wc.vault
		if v == nil || v.closed != "" || len(v.states) == 0 || len(v.splices) > 0 { // (with splices: not sure which vault output it is)
			continue
		}
		g, amt, err := reserveOut(wc.c, v.gens)
		if g == nil || err != nil {
			continue
		}
		o := &resOwn{key: id + "/" + v.id, what: wc.cfg.Info.Name + " vault", latest: v.states[len(v.states)-1].Index, user: map[int]int64{},
			asset: ReserveAsset{Chain: id, Tx: g.vaultOut.Hash.String(), Vout: g.vaultOut.Index, Sats: amt}}
		for _, s := range v.states {
			o.user[s.Index] = s.UserSats
		}
		for _, b := range v.gens {
			if b.num < g.num {
				o.older = append(o.older, ReserveAsset{Chain: id, Tx: b.vaultOut.Hash.String(), Vout: b.vaultOut.Index, Sats: b.vaultAmt})
			}
		}
		out = append(out, o)
	}
	for id, we := range w.evm {
		v := we.vault
		if v == nil || v.closed != "" || len(v.states) == 0 || v.id == nil {
			continue
		}
		e := we.cv(v)
		cv, err := e.readVaultID(v.id)
		if err != nil || cv.closed || cv.exitStart != 0 || cv.amount <= 0 {
			continue
		}
		key := ethVaultKey(v.pq != nil, v.id)
		o := &resOwn{key: id + "/" + key, what: evmName(id) + " vault", latest: v.latest().Index, user: map[int]int64{},
			asset: ReserveAsset{Chain: id, Contract: e.contract, ID: key, Sats: cv.amount}}
		for _, s := range v.states {
			o.user[s.Index] = s.UserSats
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out
}

// reservesTick, from Tick: looks for a new snapshot every reservesLook, and
// checks it (or checks again one that had something it couldn't check).
func (w *Wallet) reservesTick(now time.Time) {
	if w.res == nil {
		w.res = &wReserves{seenOpen: map[string]int{}}
	}
	if reservesLook <= 0 || now.Sub(w.res.at) < reservesLook {
		return
	}
	w.checkReserves(false)
}

// CheckReserves checks the newest snapshot now ("Check now" on the page).
func (w *Wallet) CheckReserves() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.res == nil {
		w.res = &wReserves{seenOpen: map[string]int{}}
	}
	w.checkReserves(true)
}

// Reserves is the page's view.
func (w *Wallet) Reserves() ReservesView {
	w.mu.Lock()
	defer w.mu.Unlock()
	v := ReservesView{Page: strings.TrimRight(w.url(), "/") + "/reserves"}
	if w.res != nil {
		v.On, v.Check, v.Err = w.res.on, w.res.check, w.res.err
	}
	return v
}

func (w *Wallet) checkReserves(force bool) {
	r := w.res
	r.at = time.Now()
	var list ReservesResp
	if err := w.call(reservesPath, empty{}, &list); err != nil {
		r.err = "Couldn't ask the exchange: " + err.Error()
		return
	}
	r.err, r.on = "", list.On || len(list.Snaps) > 0
	if len(list.Snaps) == 0 {
		r.check = nil
		return
	}
	s := list.Snaps[0]
	own := w.reservesOwn()
	for _, o := range own {
		if _, ok := r.seenOpen[o.key]; !ok {
			r.seenOpen[o.key] = s.N
		}
	}
	if !force && r.check != nil && r.check.N == s.N && !r.check.again {
		return
	}
	c := &ReservesCheck{N: s.N, Time: s.Time, Checked: time.Now().UTC().Format(time.RFC3339)}
	// "later" is a skip worth another look at the same snapshot.
	add := func(what, result, note string, a ...any) {
		if result == "later" {
			result, c.again = "skip", true
		}
		c.Items = append(c.Items, ReserveItem{what, result, fmt.Sprintf(note, a...)})
		switch result {
		case "bad":
			c.Bad++
		case "skip":
			c.Skipped++
		}
	}
	defer func() {
		was := r.check
		r.check = c
		if c.Bad > 0 && (was == nil || was.N != c.N || was.Bad == 0) {
			fmt.Printf("Proof of reserves: snapshot #%d has %d problem(s) for this wallet:\n", c.N, c.Bad)
			for _, it := range c.Items {
				if it.Result == "bad" {
					fmt.Printf("  %s: %s\n", it.What, it.Note)
				}
			}
		}
	}()

	// The figures on the page, against their digest.
	if hex.EncodeToString(s.digest()) != s.Digest {
		add("The snapshot", "bad", "Its digest doesn't match its own figures.")
		return
	}
	root, err := s.root()
	if err != nil {
		add("The snapshot", "bad", "%v.", err)
		return
	}

	// This wallet's entry, and the path from it to the root.
	var p ReservesProofResp
	if err := w.call(reservesProof, ReservesProofReq{w.Account, s.N}, &p); err != nil {
		add("Your entry", "later", "Couldn't ask for it: %v", err)
		return
	}
	leaf := ReserveLeaf{}
	if p.Found {
		n, err := resLeaf(p.Leaf, s.Columns)
		if err == nil && p.Leaf.Account != w.Account {
			err = errors.New("it's for another account")
		}
		if err == nil {
			err = resVerify(n, p.Path, root)
		}
		if err != nil {
			add("Your entry", "bad", "It doesn't belong in the published tree: %v.", err)
			return
		}
		leaf = p.Leaf
		add("Your entry", "ok", "It's in the tree, and the path from it leads to the published root and totals (%s).", plural(s.Accounts, "account"))
	} else {
		add("Your entry", "ok", "The snapshot has none: it counts you as owed nothing.")
	}

	// Cash: what the exchange shows this wallet, against the snapshot.
	var cur CashResp
	if err := w.call("/v1/cashbalance", CashReq{w.Account}, &cur); err != nil {
		add("Cash", "later", "Couldn't ask for your cash: %v", err)
	} else {
		prev := r.cash
		r.cash = &resCashSeen{cur.Seq, cur.CashCents, s.N}
		switch {
		case leaf.CashSeq > cur.Seq:
			add("Cash", "bad", "The snapshot counts a change to your cash that the exchange hasn't shown you.")
		case leaf.CashSeq == cur.Seq && leaf.Cash == cur.CashCents:
			add("Cash", "ok", "%s counted, the same as the exchange shows you.", fmtUSD(leaf.Cash))
		case leaf.CashSeq == cur.Seq:
			add("Cash", "bad", "The snapshot counts %s, but the exchange shows you %s.", fmtUSD(leaf.Cash), fmtUSD(cur.CashCents))
		case prev != nil && prev.n < s.N && leaf.CashSeq < prev.seq:
			add("Cash", "bad", "The snapshot counts your cash as it was before %s, which the exchange showed you before the snapshot.", fmtUSD(prev.cents))
		case prev != nil && prev.n < s.N && leaf.CashSeq == prev.seq && leaf.Cash == prev.cents:
			add("Cash", "ok", "%s counted, as the exchange showed you before the snapshot.", fmtUSD(leaf.Cash))
		case prev != nil && prev.n < s.N && leaf.CashSeq == prev.seq:
			add("Cash", "bad", "The snapshot counts %s, but the exchange showed you %s before it.", fmtUSD(leaf.Cash), fmtUSD(prev.cents))
		default:
			add("Cash", "skip", "Your cash changed after the snapshot, so it's checked at the next one.")
		}
	}

	// Each open vault, against the states this wallet signed.
	listed := map[int]bool{}
	for _, o := range own {
		earlier := r.seenOpen[o.key] < s.N // open before this snapshot was taken
		var e *ReserveVault
		for i := range leaf.Vaults {
			if leaf.Vaults[i].Chain+"/"+leaf.Vaults[i].Vault == o.key {
				e = &leaf.Vaults[i]
			}
		}
		chain := o.asset.Chain
		tk := list.Tickers[chain]
		switch {
		case e == nil && earlier:
			add(o.what, "bad", "Not counted, though it was open before the snapshot.")
		case e == nil:
			add(o.what, "skip", "Opened after the snapshot; checked at the next one.")
		default:
			mine, ok := o.user[e.State]
			switch {
			case ok && mine == e.User:
				add(o.what, "ok", "Your side in state #%d, %s, counted as in the state you signed.", e.State, fmtCoin(mine, tk))
			case ok:
				add(o.what, "bad", "The snapshot counts %s for state #%d, but the state you signed gives you %s.", fmtCoin(e.User, tk), e.State, fmtCoin(mine, tk))
			case e.State > o.latest:
				add(o.what, "later", "The snapshot counts state #%d, which your wallet doesn't have yet.", e.State)
			default:
				add(o.what, "bad", "The snapshot counts state #%d, which your wallet never signed.", e.State)
			}
		}
		at, was := -1, int64(0)
		for i, a := range s.Assets {
			if a.same(o.asset) {
				at = i
			}
			for _, b := range o.older {
				if a.same(b) && a.Sats == b.Sats {
					was = a.Sats
				}
			}
		}
		if at >= 0 && s.Assets[at].Sats < o.asset.Sats {
			was = s.Assets[at].Sats
		}
		switch {
		case was > 0:
			add(o.what+"'s coins", "skip", "Listed with %s. The exchange has added coins since, so the vault holds %s now; checked at the next one.", fmtCoin(was, tk), fmtCoin(o.asset.Sats, tk))
		case at >= 0 && s.Assets[at].Sats == o.asset.Sats:
			listed[at] = true
			add(o.what+"'s coins", "ok", "%s on the chain, listed with the reserves.", fmtCoin(o.asset.Sats, tk))
		case at >= 0:
			add(o.what+"'s coins", "bad", "Listed with %s, but the chain shows %s.", fmtCoin(s.Assets[at].Sats, tk), fmtCoin(o.asset.Sats, tk))
		case earlier:
			add(o.what+"'s coins", "bad", "Not in the list of vault coins.")
		default:
			add(o.what+"'s coins", "skip", "Opened after the snapshot; checked at the next one.")
		}
	}

	// The vaults' coins must cover what the snapshot says users own of them.
	held := map[string]int64{}
	dup := false
	for i, a := range s.Assets {
		held[a.Chain] += a.Sats
		for _, b := range s.Assets[:i] {
			dup = dup || a.same(b)
		}
	}
	var short []string
	for i, col := range s.Columns[1:] {
		if held[col] < s.Sums[i+1] {
			short = append(short, list.Tickers[col])
		}
	}
	switch {
	case dup:
		add("Vault coins", "bad", "The list has a vault twice.")
	case len(short) > 0:
		add("Vault coins", "bad", "The vaults listed hold less than users' side of them on %s.", strings.Join(short, ", "))
	default:
		add("Vault coins", "ok", "On every chain the vaults listed hold at least users' side of them.")
	}

	// The record on the chain, looked up through this wallet's own node.
	w.reservesRecordCheck(s, list, add)
}

func (w *Wallet) reservesRecordCheck(s ReservesSnap, list ReservesResp, add func(what, result, note string, a ...any)) {
	a := s.Anchor
	if a == nil {
		add("Record on a chain", "skip", "The exchange doesn't record its snapshots on a chain.")
		return
	}
	name := list.Names[a.Chain]
	if name == "" {
		name = a.Chain
	}
	what := "Record on " + name
	if a.Tx == "" {
		add(what, "skip", "Not recorded: %s.", a.Note)
		return
	}
	we := w.evm[a.Chain]
	if we == nil {
		add(what, "skip", "This wallet doesn't use %s, so it can't look the record up.", name)
		return
	}
	if we.exchAddr == "" {
		var info EthInfoResp
		if err := w.call("/v1/eth/info", EthChainReq{a.Chain}, &info); err != nil || !evmAddrRe.MatchString(info.ExchAddr) {
			add(what, "later", "Couldn't learn the exchange's address on %s.", name)
			return
		}
		we.exchAddr = info.ExchAddr
	}
	raw, err := we.c.call("eth_getTransactionByHash", a.Tx)
	var tx struct {
		From, To, Input string
		BlockNumber     *string
	}
	if err != nil || json.Unmarshal(raw, &tx) != nil || tx.From == "" {
		add(what, "later", "The transaction isn't on %s yet.", name)
		return
	}
	switch {
	case !strings.EqualFold(tx.From, we.exchAddr) || !strings.EqualFold(tx.To, we.exchAddr):
		add(what, "bad", "The transaction isn't from the exchange's own address to itself.")
	case !strings.EqualFold(tx.Input, anchorData(mustHex(s.Digest))):
		add(what, "bad", "The transaction carries a different digest.")
	case tx.BlockNumber == nil:
		add(what, "later", "Sent from the exchange's address, waiting for a block.")
	default:
		add(what, "ok", "The digest is in block %d, sent from the exchange's address %s.", hexBig(*tx.BlockNumber).Int64(), shortHex(we.exchAddr))
	}
}

func mustHex(s string) []byte { b, _ := hex.DecodeString(s); return b }

func shortHex(s string) string {
	if len(s) > 14 {
		return s[:8] + "…" + s[len(s)-4:]
	}
	return s
}

// reservesAPI is /api/reserves for the page: GET reads the last check, POST
// checks now.
func reservesAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.CheckReserves()
		}
		writeJSON(rw, map[string]any{"reserves": w.Reserves()})
	}
}
