package exchange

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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

const (
	ReservesKeep    = 24      // snapshots the exchange keeps
	reservesGasRoom = 100_000 // units (0.001 of a coin) the exchange needs on the recording chain

)

var (
	ReservesEvery = time.Hour // how often the exchange looks for changes

)

// ------------------------------------------------------------------ exchange

type reservesCfg struct {
	On     bool   // a snapshot every hour when something changed
	Chain  string // where the digest is recorded ("": nowhere)
	set    bool   // the operator chose (or a saved file had) a setting
	Snaps  []*resSnap
	last   time.Time                                                  // the last look for changes
	looked time.Time                                                  // the last look at waiting records
	err    string                                                     // why the last look took no snapshot, if it couldn't
	Cheat  func(map[string]*rules.ReserveLeaf, *[]rules.ReserveAsset) // tests only: the exchange lies
}

// resSnap is a snapshot with every entry, saved so wallets can ask later.
type resSnap struct {
	Pub    rules.ReservesSnap
	Leaves []rules.ReserveLeaf // in the tree's order
	Print  string              // what was counted, without the salts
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
	Last    *rules.ReservesSnap
	Count   int
	Next    string
	Problem string `json:",omitempty"`
}

// cashMove changes an account's cash and counts the change: a wallet checks
// its cash in a snapshot by this count.
func (x *Exchange) cashMove(acct string, delta int64) {
	x.CashOf[acct] += delta
	if x.CashSeq == nil {
		x.CashSeq = map[string]int64{}
	}
	x.CashSeq[acct]++
}

// DefaultReserves turns hourly snapshots on, recorded on the first EVM
// chain the exchange runs (Ethereum's test network if it runs it), unless
// the operator chose otherwise. NewExchange alone leaves them off (tests).
func (x *Exchange) DefaultReserves() {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if !x.Snaps.set {
		x.Snaps.On, x.Snaps.Chain = true, x.reserveChainDefault()
	}
}

func (x *Exchange) reserveChainDefault() string {
	for _, c := range nodes.EVMChains {
		if x.EVM[c.ID] != nil {
			return c.ID
		}
	}
	return ""
}

// reserveColumns: cash, then every chain the exchange runs.
func (x *Exchange) reserveColumns() []string {
	return append([]string{"cash"}, x.coinIDs()...)
}

// reserveCount is what the exchange owes each account now, and the open
// vaults' coins (x.mu held). A vault counts while its coins are in it: from
// its deposit until an exit or settlement spends it.
// It fails if a chain can't be asked: a snapshot without that chain's vaults
// would look to their owners as if they had been left out.
func (x *Exchange) reserveCount() (map[string]*rules.ReserveLeaf, []rules.ReserveAsset, error) {
	leaves := map[string]*rules.ReserveLeaf{}
	leaf := func(a string) *rules.ReserveLeaf {
		if leaves[a] == nil {
			leaves[a] = &rules.ReserveLeaf{Account: a, Cash: max(x.CashOf[a], 0), CashSeq: x.CashSeq[a]}
		}
		return leaves[a]
	}
	for a, c := range x.CashOf {
		if c != 0 {
			leaf(a)
		}
	}
	for a := range x.CashSeq {
		leaf(a)
	}
	var assets []rules.ReserveAsset
	for _, v := range x.Vaults {
		xc := x.Chains[v.Chain]
		if xc == nil || !v.Opened || v.Closed != "" || len(v.States) == 0 {
			continue
		}
		g, amt, err := rules.ReserveOut(xc.C, v.Gens)
		if err != nil {
			return nil, nil, basics.UserErr("The %s node isn't answering, so the vaults there can't be counted. The exchange tries again soon.", xc.Cfg.Info.Name)
		}
		if g == nil {
			continue
		}
		st := v.Latest()
		l := leaf(v.Account)
		l.Vaults = append(l.Vaults, rules.ReserveVault{Chain: v.Chain, Vault: v.id, State: st.Index, User: st.UserSats})
		assets = append(assets, rules.ReserveAsset{Chain: v.Chain, Tx: g.VaultOut.Hash.String(), Vout: g.VaultOut.Index, Sats: amt})
	}
	for id, xe := range x.EVM {
		for key, v := range xe.Vaults {
			if v.Closed || len(v.States) == 0 || v.ID == nil {
				continue
			}
			e := xe.Cv(v)
			cv, err := e.ReadVaultID(v.ID)
			if err != nil {
				return nil, nil, basics.UserErr("The %s node isn't answering, so the vaults there can't be counted. The exchange tries again soon.", nodes.EVMName(id))
			}
			if cv.Closed || cv.ExitStart != 0 || cv.Amount <= 0 {
				continue
			}
			st := v.Latest()
			l := leaf(v.Account)
			l.Vaults = append(l.Vaults, rules.ReserveVault{Chain: id, Vault: key, State: st.Index, User: st.UserSats})
			assets = append(assets, rules.ReserveAsset{Chain: id, Contract: e.Contract, ID: key, Sats: cv.Amount})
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

func sortAssets(a []rules.ReserveAsset) {
	sort.Slice(a, func(i, j int) bool {
		x, y := a[i], a[j]
		if nodes.ChainOrder(x.Chain) != nodes.ChainOrder(y.Chain) {
			return nodes.ChainOrder(x.Chain) < nodes.ChainOrder(y.Chain)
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
	if x.Snaps.Cheat != nil {
		x.Snaps.Cheat(leaves, &assets)
	}
	cols := x.reserveColumns()
	var accts []string
	for a := range leaves {
		accts = append(accts, a)
	}
	sort.Strings(accts)
	var plain []rules.ReserveLeaf
	for _, a := range accts {
		plain = append(plain, *leaves[a])
	}
	pb, _ := json.Marshal(struct {
		C []string
		L []rules.ReserveLeaf
		A []rules.ReserveAsset
	}{cols, plain, assets})
	ph := sha256.Sum256(pb)
	print := hex.EncodeToString(ph[:])
	snaps := x.Snaps.Snaps
	if !force && (len(snaps) > 0 && snaps[len(snaps)-1].Print == print || len(snaps) == 0 && len(leaves) == 0) {
		return nil, nil
	}

	type entry struct {
		l rules.ReserveLeaf
		n rules.ResNode
	}
	var list []entry
	for _, l := range plain {
		l.Salt = basics.Random(32)
		n, err := rules.ResLeaf(l, cols)
		if err != nil {
			return nil, err
		}
		list = append(list, entry{l, n})
	}
	sort.Slice(list, func(i, j int) bool { return bytes.Compare(list[i].n.Hash, list[j].n.Hash) < 0 })
	var nodes []rules.ResNode
	s := &resSnap{Print: print}
	for _, e := range list {
		nodes = append(nodes, e.n)
		s.Leaves = append(s.Leaves, e.l)
	}
	levels, err := rules.ResTree(nodes, len(cols))
	if err != nil {
		return nil, err
	}
	root := levels[len(levels)-1][0]
	n := 1
	if len(snaps) > 0 {
		n = snaps[len(snaps)-1].Pub.N + 1
	}
	s.Pub = rules.ReservesSnap{N: n, Time: now.UTC().Format(time.RFC3339), Columns: cols, Root: hex.EncodeToString(root.Hash),
		Sums: root.Sums, Accounts: len(list), Assets: assets}
	if s.Pub.Assets == nil {
		s.Pub.Assets = []rules.ReserveAsset{}
	}
	d := s.Pub.CountDigest()
	s.Pub.Digest = hex.EncodeToString(d)
	s.Pub.Anchor = x.reserveRecord(d)
	x.Snaps.Snaps = append(snaps, s)
	if len(x.Snaps.Snaps) > ReservesKeep {
		x.Snaps.Snaps = x.Snaps.Snaps[len(x.Snaps.Snaps)-ReservesKeep:]
	}
	return s, nil
}

// reserveRecord sends a transaction from the exchange's address to itself
// carrying the digest (x.mu held).
func (x *Exchange) reserveRecord(digest []byte) *rules.ReserveAnchor {
	id := x.Snaps.Chain
	if id == "" {
		return nil
	}
	a := &rules.ReserveAnchor{Chain: id, Status: "not sent"}
	xe := x.EVM[id]
	if xe == nil {
		a.Note = "the exchange doesn't run that chain now"
		return a
	}
	a.From = xe.Addr
	if xe.C.Public {
		c, _ := nodes.EVMByID(id)
		a.Explorer = c.Explorer
	}
	if xe.C.Balance(xe.Addr).Cmp(nodes.ToWei(reservesGasRoom)) < 0 {
		a.Note = fmt.Sprintf("the exchange's address holds less than %s for the fee", basics.FmtCoin(reservesGasRoom, xe.Ticker))
		return a
	}
	tx := map[string]string{"from": xe.Addr, "to": xe.Addr, "data": rules.AnchorData(digest)}
	hash, err := xe.C.SendRaw(tx, &talk.TxInfo{Label: "Proof of reserves"}, "Proof of reserves recorded", "Proof of reserves refused")
	if err != nil {
		a.Note = nodes.RevertReason(err)
		return a
	}
	a.Tx, a.Status = hash, "waiting"
	return a
}

// reserveLook updates records still waiting for a block (x.mu held).
func (x *Exchange) reserveLook() {
	for _, s := range x.Snaps.Snaps {
		a := s.Pub.Anchor
		if a == nil || a.Status != "waiting" || x.EVM[a.Chain] == nil {
			continue
		}
		switch c := x.EVM[a.Chain].C; c.Receipt(a.Tx) {
		case 0:
			c.Lost(a.Tx)
		case 1:
			a.Status = "recorded"
		case -1:
			a.Status = "failed"
		}
	}
}

// reservesTick, from Tick: a snapshot once ReservesEvery has passed since
// the last one, if anything changed (x.mu held).
func (x *Exchange) reservesTick(now time.Time) {
	r := &x.Snaps
	if !r.On {
		return
	}
	if now.Sub(r.looked) >= 15*time.Second {
		r.looked = now
		x.reserveLook()
	}
	if n := len(r.Snaps); n > 0 {
		if t, err := time.Parse(time.RFC3339, r.Snaps[n-1].Pub.Time); err == nil && now.Sub(t) < ReservesEvery {
			return
		}
	}
	// Before the first snapshot (no one owed anything yet), look every minute.
	every := ReservesEvery
	if len(r.Snaps) == 0 {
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
func (x *Exchange) ReservesNow() (rules.ReservesSnap, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	s, err := x.reservesSnap(time.Now(), true)
	if err != nil {
		return rules.ReservesSnap{}, err
	}
	return s.Pub, nil
}

func (x *Exchange) reserveSnap(n int) *resSnap {
	snaps := x.Snaps.Snaps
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
func (x *Exchange) Reserves() rules.ReservesResp {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.reserveLook()
	out := rules.ReservesResp{On: x.Snaps.On, Snaps: []rules.ReservesSnap{}, Tickers: map[string]string{}, Names: map[string]string{}, Explorers: map[string]string{}}
	for i := len(x.Snaps.Snaps) - 1; i >= 0; i-- {
		p := x.Snaps.Snaps[i].Pub
		if p.Anchor != nil {
			a := *p.Anchor
			p.Anchor = &a
		}
		out.Snaps = append(out.Snaps, p)
	}
	for id, xc := range x.Chains {
		out.Tickers[id], out.Names[id] = xc.Cfg.Info.Ticker, xc.Cfg.Info.Name
		if xc.Cfg.Network == "signet" {
			out.Explorers[id] = nodes.SignetExplorer
		}
	}
	for id, xe := range x.EVM {
		out.Tickers[id], out.Names[id] = xe.Ticker, nodes.EVMName(id)
		if xe.C.Public {
			c, _ := nodes.EVMByID(id)
			out.Names[id], out.Explorers[id] = c.NetName(), c.Explorer
		}
	}
	return out
}

// ReservesProofFor gives an account its entry and the path to the root.
func (x *Exchange) ReservesProofFor(r rules.ReservesProofReq) (rules.ReservesProofResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	s := x.reserveSnap(r.N)
	if s == nil {
		return rules.ReservesProofResp{}, basics.UserErr("No snapshot %d.", r.N)
	}
	out := rules.ReservesProofResp{N: s.Pub.N}
	var nodes []rules.ResNode
	at := -1
	for i, l := range s.Leaves {
		n, err := rules.ResLeaf(l, s.Pub.Columns)
		if err != nil {
			return rules.ReservesProofResp{}, err
		}
		nodes = append(nodes, n)
		if l.Account == r.Account {
			at = i
		}
	}
	if at < 0 {
		return out, nil
	}
	levels, err := rules.ResTree(nodes, len(s.Pub.Columns))
	if err != nil {
		return rules.ReservesProofResp{}, err
	}
	out.Found, out.Leaf, out.Path = true, s.Leaves[at], rules.ResPathOf(levels, at)
	return out, nil
}

// ReservesSet changes the setting or takes a snapshot (admin page).
func (x *Exchange) ReservesSet(r ReservesSetReq) (XReservesView, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if r.Chain != nil {
		if *r.Chain != "" && x.EVM[*r.Chain] == nil {
			return XReservesView{}, basics.UserErr("The exchange doesn't run that chain.")
		}
		if nodes.IsSol(*r.Chain) {
			return XReservesView{}, basics.UserErr("Snapshots can't be recorded on Solana. Pick one of the Ethereum-style networks.")
		}
		x.Snaps.Chain = *r.Chain
	}
	if r.On != nil {
		x.Snaps.On = *r.On
	}
	if r.On != nil || r.Chain != nil {
		x.Snaps.set = true
	}
	if r.Now {
		if _, err := x.reservesSnap(time.Now(), true); err != nil {
			return XReservesView{}, basics.UserErr("Couldn't take a snapshot: %v", err)
		}
	}
	return x.reservesAdmin(), nil
}

// reservesAdmin is the admin page's view (x.mu held).
func (x *Exchange) reservesAdmin() XReservesView {
	r := x.Snaps
	v := XReservesView{On: r.On, Chain: r.Chain, Count: len(r.Snaps), Chains: []string{}}
	for _, c := range nodes.EVMChains {
		if x.EVM[c.ID] != nil {
			v.Chains = append(v.Chains, c.ID)
		}
	}
	if n := len(r.Snaps); n > 0 {
		p := r.Snaps[n-1].Pub
		v.Last = &p
		if t, err := time.Parse(time.RFC3339, p.Time); err == nil && r.On {
			v.Next = t.Add(ReservesEvery).Local().Format("15:04") + ", if anything changed"
		}
	} else if r.On {
		v.Next = "as soon as someone has cash or a vault"
	}
	return v
}

func (x *Exchange) reservesRecord() *reservesRec {
	if !x.Snaps.set && len(x.Snaps.Snaps) == 0 {
		return nil
	}
	r := &reservesRec{On: x.Snaps.On, Chain: x.Snaps.Chain}
	for _, s := range x.Snaps.Snaps {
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
	x.Snaps.On, x.Snaps.Chain, x.Snaps.Snaps, x.Snaps.set = r.On, r.Chain, r.Snaps, true
}
