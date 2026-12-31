package wallet

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

var ReservesLook = time.Minute // how often a wallet looks for a new snapshot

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
	Check    *ReservesCheck
	SeenOpen map[string]int // chain/vault -> the newest snapshot when the wallet first saw it open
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
	user      map[int]int64        // the wallet's side in each state it signed
	asset     rules.ReserveAsset   // what the list of vault coins should show
	older     []rules.ReserveAsset // or did, before the exchange added coins to the vault
}

// reservesOwn lists the wallet's vaults whose coins are in the vault (w.mu held).
func (w *Wallet) reservesOwn() []*resOwn {
	var out []*resOwn
	for id, wc := range w.Chains {
		v := wc.Vault
		if v == nil || v.Closed != "" || len(v.States) == 0 || len(v.Splices) > 0 { // (with splices: not sure which vault output it is)
			continue
		}
		g, amt, err := rules.ReserveOut(wc.C, v.Gens)
		if g == nil || err != nil {
			continue
		}
		o := &resOwn{key: id + "/" + v.ID, what: wc.Cfg.Info.Name + " vault", latest: v.States[len(v.States)-1].Index, user: map[int]int64{},
			asset: rules.ReserveAsset{Chain: id, Tx: g.VaultOut.Hash.String(), Vout: g.VaultOut.Index, Sats: amt}}
		for _, s := range v.States {
			o.user[s.Index] = s.UserSats
		}
		for _, b := range v.Gens {
			if b.Num < g.Num {
				o.older = append(o.older, rules.ReserveAsset{Chain: id, Tx: b.VaultOut.Hash.String(), Vout: b.VaultOut.Index, Sats: b.VaultAmt})
			}
		}
		out = append(out, o)
	}
	for id, we := range w.EVM {
		v := we.Vault
		if v == nil || v.Closed != "" || len(v.States) == 0 || v.ID == nil {
			continue
		}
		e := we.Cv(v)
		cv, err := e.ReadVaultID(v.ID)
		if err != nil || cv.Closed || cv.ExitStart != 0 || cv.Amount <= 0 {
			continue
		}
		key := rules.EthVaultKey(v.PQ != nil, v.ID)
		o := &resOwn{key: id + "/" + key, what: nodes.EVMName(id) + " vault", latest: v.Latest().Index, user: map[int]int64{},
			asset: rules.ReserveAsset{Chain: id, Contract: e.Contract, ID: key, Sats: cv.Amount}}
		for _, s := range v.States {
			o.user[s.Index] = s.UserSats
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out
}

// reservesTick, from Tick: looks for a new snapshot every ReservesLook, and
// checks it (or checks again one that had something it couldn't check).
func (w *Wallet) reservesTick(now time.Time) {
	if w.Res == nil {
		w.Res = &wReserves{SeenOpen: map[string]int{}}
	}
	if ReservesLook <= 0 || now.Sub(w.Res.at) < ReservesLook {
		return
	}
	w.checkReserves(false)
}

// CheckReserves checks the newest snapshot now ("Check now" on the page).
func (w *Wallet) CheckReserves() {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if w.Res == nil {
		w.Res = &wReserves{SeenOpen: map[string]int{}}
	}
	w.checkReserves(true)
}

// Reserves is the page's view.
func (w *Wallet) Reserves() ReservesView {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	v := ReservesView{Page: strings.TrimRight(w.URL(), "/") + "/reserves"}
	if w.Res != nil {
		v.On, v.Check, v.Err = w.Res.on, w.Res.Check, w.Res.err
	}
	return v
}

func (w *Wallet) checkReserves(force bool) {
	r := w.Res
	r.at = time.Now()
	var list rules.ReservesResp
	if err := w.Call(talk.ReservesPath, talk.Empty{}, &list); err != nil {
		r.err = "Couldn't ask the exchange: " + err.Error()
		return
	}
	r.err, r.on = "", list.On || len(list.Snaps) > 0
	if len(list.Snaps) == 0 {
		r.Check = nil
		return
	}
	s := list.Snaps[0]
	own := w.reservesOwn()
	for _, o := range own {
		if _, ok := r.SeenOpen[o.key]; !ok {
			r.SeenOpen[o.key] = s.N
		}
	}
	if !force && r.Check != nil && r.Check.N == s.N && !r.Check.again {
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
		was := r.Check
		r.Check = c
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
	if hex.EncodeToString(s.CountDigest()) != s.Digest {
		add("The snapshot", "bad", "Its digest doesn't match its own figures.")
		return
	}
	root, err := s.CountRoot()
	if err != nil {
		add("The snapshot", "bad", "%v.", err)
		return
	}

	// This wallet's entry, and the path from it to the root.
	var p rules.ReservesProofResp
	if err := w.Call(talk.ReservesProof, rules.ReservesProofReq{Account: w.Account, N: s.N}, &p); err != nil {
		add("Your entry", "later", "Couldn't ask for it: %v", err)
		return
	}
	leaf := rules.ReserveLeaf{}
	if p.Found {
		n, err := rules.ResLeaf(p.Leaf, s.Columns)
		if err == nil && p.Leaf.Account != w.Account {
			err = errors.New("it's for another account")
		}
		if err == nil {
			err = rules.ResVerify(n, p.Path, root)
		}
		if err != nil {
			add("Your entry", "bad", "It doesn't belong in the published tree: %v.", err)
			return
		}
		leaf = p.Leaf
		add("Your entry", "ok", "It's in the tree, and the path from it leads to the published root and totals (%s).", basics.Plural(s.Accounts, "account"))
	} else {
		add("Your entry", "ok", "The snapshot has none: it counts you as owed nothing.")
	}

	// Cash: what the exchange shows this wallet, against the snapshot.
	var cur talk.CashResp
	if err := w.Call("/v1/cashbalance", talk.CashReq{Account: w.Account}, &cur); err != nil {
		add("Cash", "later", "Couldn't ask for your cash: %v", err)
	} else {
		prev := r.cash
		r.cash = &resCashSeen{cur.Seq, cur.CashCents, s.N}
		switch {
		case leaf.CashSeq > cur.Seq:
			add("Cash", "bad", "The snapshot counts a change to your cash that the exchange hasn't shown you.")
		case leaf.CashSeq == cur.Seq && leaf.Cash == cur.CashCents:
			add("Cash", "ok", "%s counted, the same as the exchange shows you.", basics.FmtUSD(leaf.Cash))
		case leaf.CashSeq == cur.Seq:
			add("Cash", "bad", "The snapshot counts %s, but the exchange shows you %s.", basics.FmtUSD(leaf.Cash), basics.FmtUSD(cur.CashCents))
		case prev != nil && prev.n < s.N && leaf.CashSeq < prev.seq:
			add("Cash", "bad", "The snapshot counts your cash as it was before %s, which the exchange showed you before the snapshot.", basics.FmtUSD(prev.cents))
		case prev != nil && prev.n < s.N && leaf.CashSeq == prev.seq && leaf.Cash == prev.cents:
			add("Cash", "ok", "%s counted, as the exchange showed you before the snapshot.", basics.FmtUSD(leaf.Cash))
		case prev != nil && prev.n < s.N && leaf.CashSeq == prev.seq:
			add("Cash", "bad", "The snapshot counts %s, but the exchange showed you %s before it.", basics.FmtUSD(leaf.Cash), basics.FmtUSD(prev.cents))
		default:
			add("Cash", "skip", "Your cash changed after the snapshot, so it's checked at the next one.")
		}
	}

	// Each open vault, against the states this wallet signed.
	listed := map[int]bool{}
	for _, o := range own {
		earlier := r.SeenOpen[o.key] < s.N // open before this snapshot was taken
		var e *rules.ReserveVault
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
				add(o.what, "ok", "Your side in state #%d, %s, counted as in the state you signed.", e.State, basics.FmtCoin(mine, tk))
			case ok:
				add(o.what, "bad", "The snapshot counts %s for state #%d, but the state you signed gives you %s.", basics.FmtCoin(e.User, tk), e.State, basics.FmtCoin(mine, tk))
			case e.State > o.latest:
				add(o.what, "later", "The snapshot counts state #%d, which your wallet doesn't have yet.", e.State)
			default:
				add(o.what, "bad", "The snapshot counts state #%d, which your wallet never signed.", e.State)
			}
		}
		at, was := -1, int64(0)
		for i, a := range s.Assets {
			if a.Same(o.asset) {
				at = i
			}
			for _, b := range o.older {
				if a.Same(b) && a.Sats == b.Sats {
					was = a.Sats
				}
			}
		}
		if at >= 0 && s.Assets[at].Sats < o.asset.Sats {
			was = s.Assets[at].Sats
		}
		switch {
		case was > 0:
			add(o.what+"'s coins", "skip", "Listed with %s. The exchange has added coins since, so the vault holds %s now; checked at the next one.", basics.FmtCoin(was, tk), basics.FmtCoin(o.asset.Sats, tk))
		case at >= 0 && s.Assets[at].Sats == o.asset.Sats:
			listed[at] = true
			add(o.what+"'s coins", "ok", "%s on the chain, listed with the reserves.", basics.FmtCoin(o.asset.Sats, tk))
		case at >= 0:
			add(o.what+"'s coins", "bad", "Listed with %s, but the chain shows %s.", basics.FmtCoin(s.Assets[at].Sats, tk), basics.FmtCoin(o.asset.Sats, tk))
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
			dup = dup || a.Same(b)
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

func (w *Wallet) reservesRecordCheck(s rules.ReservesSnap, list rules.ReservesResp, add func(what, result, note string, a ...any)) {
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
	we := w.EVM[a.Chain]
	if we == nil {
		add(what, "skip", "This wallet doesn't use %s, so it can't look the record up.", name)
		return
	}
	if we.exchAddr == "" {
		var info talk.EthInfoResp
		if err := w.Call("/v1/eth/info", talk.EthChainReq{Chain: a.Chain}, &info); err != nil || !basics.IsEVMAddr(info.ExchAddr) {
			add(what, "later", "Couldn't learn the exchange's address on %s.", name)
			return
		}
		we.exchAddr = info.ExchAddr
	}
	raw, err := we.C.Call("eth_getTransactionByHash", a.Tx)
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
	case !strings.EqualFold(tx.Input, rules.AnchorData(basics.MustHex(s.Digest))):
		add(what, "bad", "The transaction carries a different digest.")
	case tx.BlockNumber == nil:
		add(what, "later", "Sent from the exchange's address, waiting for a block.")
	default:
		add(what, "ok", "The digest is in block %d, sent from the exchange's address %s.", nodes.HexBig(*tx.BlockNumber).Int64(), basics.ShortHex(we.exchAddr))
	}
}

// ReservesAPI is /api/reserves for the page: GET reads the last check, POST
// checks now.
func ReservesAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.CheckReserves()
		}
		door.WriteJSON(rw, map[string]any{"reserves": w.Reserves()})
	}
}
