package exchange

// Saving the exchange and the wallets to disk, so they carry on after a
// restart. Only the inputs are saved: keys, amounts, signatures, secrets and
// a few transactions. The scripts and transactions of every vault state are
// rebuilt from them on load, exactly as they were built the first time.
//
// The files hold private keys and revocation secrets in plain JSON. That is
// fine for test coins only. A trade that was half-done when a program stopped
// is saved too, and is finished when it starts again (wallet/finish.go). Only
// a splice the exchange hasn't sent yet is dropped, since its signing nonces
// are never saved. Test networks only. Not audited.

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/store"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/wire"
)

// ------------------------------------------------------------------ exchange

type xChainRec struct {
	Tag   string // which test chain (see ChainConn.tag)
	Key   basics.KeyHex
	Coins []nodes.UTXORec
	Price int64
	Mode  string
	Sent  []string `json:",omitempty"` // transactions not in a block yet (nodes/btc_again.go)
}

type xVaultRec struct {
	ID, Account, Chain string
	Key                basics.KeyHex
	Vault              rules.VaultRec
	Opened             bool
	SpliceTx           string
	SpliceFinished     bool
	SettleTx           string
	Settling           bool
	Published          int // index into States, or -1
	PublishedBy        string
	Closed, SweepKind  string
	Events             []string
	Pend               *xPendRec       `json:",omitempty"` // a trade waiting for the wallet's signature (wallet/finish.go)
	Dropped            []talk.StateRec `json:",omitempty"` // offers the wallet gave up on
	Regained           bool            `json:",omitempty"` // what it paid the exchange is among its coins again
	PutBack            bool            `json:",omitempty"` // exchange/put_back.go
}

type xEthRec struct {
	Key         basics.KeyHex
	Contract    string // the vaults below only make sense on this contract
	PQContract  string `json:",omitempty"` // and quantum-resistant vaults ("q" IDs) on this one
	OldContract string `json:",omitempty"` // vaults with a number below FirstVault are on these (nodes/evm_versions.go)
	OldPQ       string `json:",omitempty"`
	Ver         int    `json:",omitempty"` // ContractsVer
	Price       int64
	Mode        string
	Vaults      []xEthVaultRec
	PQPending   map[string][]rules.PQBookRec `json:",omitempty"` // books made for vaults not opened yet, by account
	Sent        []string                     `json:",omitempty"` // transactions not in a block yet (nodes/evm_again.go)
	Owners      map[string]string            `json:",omitempty"` // scanOwners (wallet/catchup.go)
	OwnersAt    map[string]int64             `json:",omitempty"`
}

type xEthVaultRec struct {
	ID, Account, User string
	PQ                *rules.PQSideRec `json:",omitempty"`
	States            []talk.EthStateRec
	FundTx            string
	FundAmt           int64
	Settling          bool
	ExchLast          int
	ExchPend          string
	Closed            bool
	Events            []string
	Pend              *xEthPendRec `json:",omitempty"` // a state waiting for the wallet's signature (wallet/finish.go)
	FundAsk           []byte       `json:",omitempty"` // the wallet's signature on the last buying capacity it asked for
	PutBack           bool         `json:",omitempty"` // exchange/put_back.go
}

type OrderRec struct {
	ID                    int
	Account, Chain, Vault string
	Side                  string
	Price, Sats, Left     int64
	Seq                   int
	Status                string
	Note                  string `json:",omitempty"`
	Trigger               int64  `json:",omitempty"` // a stop order (exchange/book.go)
	Above                 bool   `json:",omitempty"`
	Trail                 int64  `json:",omitempty"` // a trailing stop, with where it started
	T0                    int64  `json:",omitempty"`
	P0                    int64  `json:",omitempty"`
	Link                  int    `json:",omitempty"` // a linked order
	Until                 int64  `json:",omitempty"` // good until this time
	Ref                   string `json:",omitempty"` // the wallet's own name for it
	Now                   bool   `json:",omitempty"` // fill now or cancel
	Pay                   string `json:",omitempty"` // the dollar vault that pays for it
	Over                  int64  `json:",omitempty"` // since when it's finished (tidyBooks)
	Fee                   int64  `json:",omitempty"` // the rate it was placed with
	Cents                 bool   `json:",omitempty"` // the exchange keeps count of
	Rest                  int64  `json:",omitempty"` // parts of a cent carried over between its fills (exchange/fee.go)
	FeeRest               int64  `json:",omitempty"`
}

type legRec struct {
	Order       int
	Side        string
	Price, Sats int64
	Done        bool
	First       int   `json:",omitempty"` // the fill that has to be signed before it, counted from 1 (exchange/book_pairs.go)
	Paid        bool  `json:",omitempty"` // the dollars for it came out of the dollar vault
	Priced      bool  `json:",omitempty"` // what it moves, in cents
	Cost, Fee   int64 `json:",omitempty"`
}

type bookRec struct {
	Orders []OrderRec
	Legs   []legRec
	Trades []talk.BookTrade
	Seq    int
}

type XSave struct {
	Version    int
	Chains     map[string]xChainRec
	Vaults     []xVaultRec
	Cash       map[string]int64
	EVM        map[string]*xEthRec // eth, pol, base, bnb, avax
	Eth        *xEthRec            // files saved before the other EVM chains: Ethereum only
	EthVaults  []xEthVaultRec
	Books      map[string]bookRec
	OrderSeq   int
	Accounts   map[string]string    `json:",omitempty"` // shared mode: each account's key (exchange/shared.go)
	AdminToken string               `json:",omitempty"` // shared mode: the operator's token
	Tell       string               `json:",omitempty"` // where messages to the operator go (health/tell.go)
	Starter    *starterRec          `json:",omitempty"` // starter coins: the setting and what was given (exchange/starter.go)
	Firsts     []firstPay           `json:",omitempty"` // first coins sold lately (exchange/first.go)
	Fees       *FeeCfg              `json:",omitempty"` // the trading fee (exchange/fee.go)
	Maker      *makerRec            `json:",omitempty"` // the exchange's own quotes and moving prices (exchange/maker.go)
	CashSeq    map[string]int64     `json:",omitempty"` // how many times each account's cash changed (exchange/reserves.go)
	Reserves   *reservesRec         `json:",omitempty"` // proof of reserves setting and snapshots (exchange/reserves.go)
	PriceUnit  int64                `json:",omitempty"` // PerDollar; 0 = saved when prices were whole dollars (oldPrices)
	Prices     *FeedRec             `json:",omitempty"` // real-world prices or test prices (exchange/chart_prices.go)
	Stats      map[string]*dayStats `json:",omitempty"` // trades and active wallets per UTC day (exchange/health.go)
	ID, Name   string               `json:",omitempty"` // what it calls itself (exchange/list.go)
	Announce   *talk.Announcement   `json:",omitempty"` // the operator's message (exchange/announce.go)
	Contact    string               `json:",omitempty"` // who runs the server (exchange/announce.go)
	Changes    string               `json:",omitempty"` // the changes file that goes with it (store/save_changes.go)
	Copy       int64                `json:",omitempty"` // this file is a daily copy, made then (exchange/put_back.go)
	PutBack    int64                `json:",omitempty"` // the exchange was started from one made then
}

// SaveTo makes the exchange save itself to path after every change.
func (x *Exchange) SaveTo(path string) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.File, x.Log = path, store.ChangeLog{}
	x.Save()
}

// Save writes what changed, if anything did (x.mu held; store/save_changes.go).
func (x *Exchange) Save() {
	if x.File == "" || runtime.GOOS == "js" { // (a browser has an exchange only for practice, app_rob.go)
		return
	}
	asked := x.saveAsked.Load() // whoever asked before this has made their changes
	defer func() {
		if x.SaveErr == "" {
			x.saveDone = asked
		}
	}()
	var err error
	if x.SaveErr == "" && x.Log.Goes(x.File) {
		if err = x.saveChanges(); err == nil {
			return
		}
	}
	// (After an error it writes everything: that shows whether it's over.)
	x.saveAll(x.Parts(true), err)
}

func (x *Exchange) saveChanges() error {
	now := x.Parts(false)
	cs, err := store.ChangesBetween(x.saved, now)
	if err != nil {
		return err
	}
	if len(cs) > 0 {
		if err := x.Log.Add(cs, x.Seal); err != nil {
			return err
		}
	}
	x.saved = now
	if store.CheckSaves {
		if missed, err := store.ChangesBetween(now, x.Parts(true)); err != nil || len(missed) > 0 {
			panic(fmt.Sprintf("the exchange's save missed something: %v %+v", err, missed))
		}
	}
	return nil
}

// saveAll writes the whole file. was is what went wrong before it, if
// anything: only told if this goes wrong as well.
func (x *Exchange) saveAll(p *xParts, was error) {
	err := x.Log.Begin(x.File, func(id string) ([]byte, error) { return x.FileData(p, id) })
	if err != nil {
		if was != nil {
			err = was
		}
		if msg := err.Error(); msg != x.SaveErr {
			x.SaveErr = msg
			fmt.Println("Couldn't save the exchange's data:", msg)
		}
		return
	}
	x.saved, x.SaveErr = p, ""
}

// FileData is the whole file, naming the changes that go with it ("": none).
func (x *Exchange) FileData(p *xParts, changes string) ([]byte, error) {
	s := p.save()
	if changes != "" {
		s.Version, s.Changes = store.ChangesVersion, changes
	}
	data, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return store.SealIfSet(x.Seal, data)
}

// Fold puts the changes into the file when it's time to (x.mu held), and
// looks at everything while it does, in case a save missed something.
func (x *Exchange) Fold(now time.Time) {
	if x.SaveErr != "" || !x.Log.Goes(x.File) || !x.Log.Due(now) {
		return
	}
	p := x.Parts(true)
	if missed, _ := store.ChangesBetween(x.saved, p); len(missed) > 0 {
		fmt.Printf("A mistake in the program: %d changes weren't saved right away (%s). They are now.\n", len(missed), strings.Join(missed[0].P, "/"))
	}
	x.saveAll(p, nil)
}

// SaveAndStop leaves one complete file behind when the program stops. It
// keeps the exchange locked, so nothing changes after it.
func (x *Exchange) SaveAndStop() {
	x.Mu.Lock()
	if x.File == "" {
		return
	}
	data, err := x.FileData(x.Parts(true), "")
	if err == nil {
		err = store.WriteStored(x.File, data)
	}
	if err != nil {
		fmt.Println("Couldn't put the exchange's data into one file:", err) // (the file and its changes are still there)
		return
	}
	os.Remove(store.ChangesFile(x.File))
}

// xParts is the exchange's record with its long lists by name, so a save
// finds what changed quickly. The records behind the pointers are never
// changed: when something changes, they're made again.
func init() {
	store.CompareFast(map[string]*xVaultRec(nil))
	store.CompareFast(map[string]*xEthVaultRec(nil))
	store.CompareFast(map[int]*OrderRec(nil))
}

type xParts struct {
	Head   XSave
	Vaults map[string]*xVaultRec
	EVM    map[string]map[string]*xEthVaultRec
	Orders map[string]map[int]*OrderRec
}

// save puts the parts together as they are in the file.
func (p *xParts) save() XSave {
	s := p.Head
	s.Vaults, s.EthVaults = make([]xVaultRec, 0, len(p.Vaults)), []xEthVaultRec{}
	for _, v := range p.Vaults {
		s.Vaults = append(s.Vaults, *v)
	}
	basics.SortBy(s.Vaults, func(v xVaultRec) string { return v.ID })
	if s.EVM != nil {
		s.EVM = maps.Clone(s.EVM)
	}
	for id, vs := range p.EVM {
		if s.EVM[id] == nil {
			continue
		}
		er := *s.EVM[id]
		er.Vaults = nil
		for _, v := range vs {
			er.Vaults = append(er.Vaults, *v)
		}
		basics.SortBy(er.Vaults, func(v xEthVaultRec) string { return fmt.Sprintf("%021s", v.ID) })
		s.EVM[id] = &er
	}
	s.Books = maps.Clone(s.Books)
	for chain, os := range p.Orders {
		br := s.Books[chain]
		br.Orders = make([]OrderRec, 0, len(os))
		for _, o := range os {
			br.Orders = append(br.Orders, *o)
		}
		sort.Slice(br.Orders, func(i, j int) bool { return br.Orders[i].ID < br.Orders[j].ID })
		s.Books[chain] = br
	}
	return s
}

// hollow: a name in one of the lists has nothing behind it.
func (p *xParts) hollow() bool {
	for _, v := range p.Vaults {
		if v == nil {
			return true
		}
	}
	for _, vs := range p.EVM {
		for _, v := range vs {
			if v == nil {
				return true
			}
		}
	}
	for _, os := range p.Orders {
		for _, o := range os {
			if o == nil {
				return true
			}
		}
	}
	return false
}

// partsOf takes a file's record apart again.
func partsOf(s XSave) *xParts {
	p := &xParts{Head: s, Vaults: map[string]*xVaultRec{}, EVM: map[string]map[string]*xEthVaultRec{}, Orders: map[string]map[int]*OrderRec{}}
	for i := range s.Vaults {
		p.Vaults[s.Vaults[i].ID] = &s.Vaults[i]
	}
	p.Head.Vaults, p.Head.EthVaults = nil, nil
	for id, er := range s.EVM {
		if er == nil {
			continue
		}
		p.EVM[id] = map[string]*xEthVaultRec{}
		for i := range er.Vaults {
			p.EVM[id][er.Vaults[i].ID] = &er.Vaults[i]
		}
		er.Vaults = nil
	}
	if p.Head.Books == nil {
		p.Head.Books = map[string]bookRec{}
	}
	for chain, br := range s.Books {
		p.Orders[chain] = map[int]*OrderRec{}
		for i := range br.Orders {
			p.Orders[chain][br.Orders[i].ID] = &br.Orders[i]
		}
		br.Orders = nil
		p.Head.Books[chain] = br
	}
	return p
}

func (x *Exchange) Record() XSave { return x.Parts(true).save() }

// Parts is everything as it is now (x.mu held). Vaults nobody touched since
// their record was made keep it; all makes every record again.
func (x *Exchange) Parts(all bool) *xParts {
	s := XSave{Version: store.SaveVersion, Chains: map[string]xChainRec{}, Cash: maps.Clone(x.CashOf), Books: map[string]bookRec{}, OrderSeq: x.OrderSeq,
		PriceUnit: basics.PerDollar, PutBack: x.PutBackAt, Prices: x.feedRecord(), Stats: x.statsRecord(), ID: x.ID, Name: x.name, Announce: x.notice, Contact: x.contact}
	p := &xParts{Vaults: make(map[string]*xVaultRec, len(x.Vaults)), EVM: map[string]map[string]*xEthVaultRec{}, Orders: map[string]map[int]*OrderRec{}}
	if len(x.AcctKeys) > 0 {
		s.Accounts = maps.Clone(x.AcctKeys)
	}
	s.AdminToken, s.Tell = x.AdminToken, x.Tell.Addr()
	s.Starter, s.Firsts = x.StarterRecord(), x.Firsts
	s.Maker = x.makerRecord()
	if x.Fees.Set {
		f := x.Fees
		s.Fees = &f
	}
	s.CashSeq = maps.Clone(x.CashSeq)
	s.Reserves = x.reservesRecord()
	for id, xc := range x.Chains {
		s.Chains[id] = xChainRec{xc.C.Tag(), basics.KeyRec(xc.Key), nodes.UTXORecs(xc.Coins), xc.Price, xc.Mode, xc.C.SentRecs()}
	}
	for id, v := range x.Vaults {
		p.Vaults[id] = x.vaultRecord(v, all)
	}
	// Chains that aren't running this time go back into the file as they were
	// loaded, so their keys, coins and vaults are there when they run again.
	for id, cr := range x.kept.Chains {
		if _, ok := s.Chains[id]; !ok {
			s.Chains[id] = cr
		}
	}
	for i := range x.kept.Vaults {
		p.Vaults[x.kept.Vaults[i].ID] = &x.kept.Vaults[i]
	}
	for id, xe := range x.EVM {
		er := &xEthRec{Key: basics.KeyRec(xe.key), Contract: xe.C.Contract, PQContract: xe.Q.Contract, OldContract: nodes.OlderOf(xe.C), OldPQ: nodes.OlderOf(xe.Q), Ver: nodes.ContractsVer, Price: xe.Price, Mode: xe.Mode, Sent: xe.C.Out.Recs()}
		if basics.IsUSD(id) {
			er.Key, er.Sent = "", nil // Ethereum's
		}
		er.Owners, er.OwnersAt = xe.ownersSave()
		p.EVM[id] = make(map[string]*xEthVaultRec, len(xe.Vaults))
		for _, v := range xe.Vaults {
			r := x.ethVaultRecord(v, all)
			p.EVM[id][r.ID] = r
		}
		for acct, books := range xe.PQPending {
			if len(books) == 0 {
				continue
			}
			if er.PQPending == nil {
				er.PQPending = map[string][]rules.PQBookRec{}
			}
			for _, b := range books {
				er.PQPending[acct] = append(er.PQPending[acct], rules.PQBookRecOf(b))
			}
		}
		if s.EVM == nil {
			s.EVM = map[string]*xEthRec{}
		}
		s.EVM[id] = er
	}
	for id, er := range x.kept.EVM {
		if _, ok := s.EVM[id]; !ok {
			if s.EVM == nil {
				s.EVM = map[string]*xEthRec{}
			}
			s.EVM[id] = er
		}
	}
	for chain, b := range x.Books {
		br := bookRec{Trades: b.trades, Seq: b.Seq, Legs: make([]legRec, 0, len(b.Legs))}
		os := make(map[int]*OrderRec, len(b.Orders))
		for _, o := range b.Orders {
			if o.House {
				continue // the exchange's own quotes are made again from the setting
			}
			if r := (OrderRec{o.ID, o.Account, o.Chain, o.Vault, o.Side, o.Price, o.Sats, o.Left, o.Seq, o.Status, o.Note, o.Trigger, o.above, o.trail, o.t0, o.p0, o.link, o.until, o.ref, o.now, o.Pay, o.over, o.Fee, true, o.rest, o.feeRest}); o.rec == nil || *o.rec != r {
				o.rec = &r
			}
			os[o.ID] = o.rec
		}
		for _, l := range b.Legs {
			first := 0
			if l.Waits() {
				first = x.legNo(chain, l.first)
			}
			br.Legs = append(br.Legs, legRec{l.Order.ID, l.Side, l.Price, l.Sats, l.Done, first, l.paid, l.Priced, l.Costs, l.Fees})
		}
		s.Books[chain], p.Orders[chain] = br, os
	}
	p.Head = s
	return p
}

// vaultMark is what tells that a vault's record isn't up to date any more, in
// case it was changed without asking for it by name (which sets touched).
type vaultMark struct {
	states, gens, events, dropped        int
	opened, finished, settling, regained bool
	splice, settle                       *wire.MsgTx
	published                            *rules.Pstate
	by, closed, sweep, after             string
	pend                                 *XPending
	leg                                  int // the fill pend is for is saved by its place in a list that gets shorter
	last                                 [2]stateMark
}

type stateMark struct {
	s        *rules.Pstate
	revoked  bool
	sigs, us int
}

func (x *Exchange) vaultRecord(v *XVault, all bool) *xVaultRec {
	m := vaultMark{len(v.States), len(v.Gens), len(v.Events), len(v.Dropped), v.Opened, v.spliceFinished, v.Settling, v.Regained,
		v.SpliceTx, v.settleTx, v.Published, v.PublishedBy, v.Closed, v.SweepKind, "", v.Pend, 0, [2]stateMark{}}
	if v.Pend != nil {
		m.after, m.leg = v.Pend.after, x.legNo(v.Chain, v.Pend.leg)
	}
	for i := range m.last {
		if n := len(v.States) - 1 - i; n >= 0 {
			s := v.States[n]
			m.last[i] = stateMark{s, s.Revoked, len(s.UserSigE) + len(s.ExchSigU), len(s.USecret)}
		}
	}
	if !all && v.rec != nil && !v.touched && v.mark == m {
		return v.rec
	}
	r := &xVaultRec{ID: v.id, Account: v.Account, Chain: v.Chain, Key: basics.KeyRec(v.Key),
		Vault: rules.SaveVault(v.Def, v.Gens, v.States), Opened: v.Opened, SpliceTx: nodes.TxRec(v.SpliceTx), SpliceFinished: v.spliceFinished,
		SettleTx: nodes.TxRec(v.settleTx), Settling: v.Settling, Published: rules.StateIndex(v.States, v.Published), PublishedBy: v.PublishedBy,
		Closed: v.Closed, SweepKind: v.SweepKind, Events: v.Events, Pend: x.pendRecord(v), Dropped: droppedRecs(v.Dropped), Regained: v.Regained, PutBack: v.PutBack}
	if !all {
		v.rec, v.mark, v.touched = r, m, false
	}
	return r
}

type ethVaultMark struct {
	states, events, next, max int
	funded                    int64
	settling, closed          bool
	fund, sent, after         string
	last                      int
	pend                      *xEthPend
	leg                       int
	newest                    *rules.EthState
	sigs                      int
}

func (x *Exchange) ethVaultRecord(v *XEthVault, all bool) *xEthVaultRec {
	m := ethVaultMark{states: len(v.States), events: len(v.Events), funded: v.fundAmt, settling: v.Settling, closed: v.Closed,
		fund: v.FundTx, sent: v.ExchPend, last: v.ExchLast, pend: v.Pend}
	if v.PQ != nil {
		m.next, m.max = v.PQ.Book.Next, v.PQ.TheirMax
	}
	if v.Pend != nil {
		m.after, m.leg = v.Pend.after, x.legNo(v.Chain, v.Pend.leg)
	}
	if len(v.States) > 0 {
		m.newest = v.Latest()
		m.sigs = len(m.newest.UserSig) + len(m.newest.ExchSig)
	}
	if !all && v.rec != nil && !v.touched && v.mark == m {
		return v.rec
	}
	r := &xEthVaultRec{rules.EthVaultKey(v.PQ != nil, v.ID), v.Account, v.User, rules.PQSideRecOf(v.PQ), rules.EthStateRecs(v.States), v.FundTx, v.fundAmt,
		v.Settling, v.ExchLast, v.ExchPend, v.Closed, v.Events, x.ethPendRecord(v), v.FundAsk, v.PutBack}
	if !all {
		v.rec, v.mark, v.touched = r, m, false
	}
	return r
}

// Load reads a saved exchange. Call it after NewExchange and AttachEth and
// before serving anything. It reports whether there was a file to load.
func (x *Exchange) Load(path string) (bool, error) {
	data, key, err := store.ReadWhole(path, x.Seal)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var s XSave
	if err := json.Unmarshal(data, &s); err != nil {
		return false, fmt.Errorf("%s is damaged: %v", path, err)
	}
	if s.Version != store.SaveVersion && s.Version != store.ChangesVersion {
		return false, fmt.Errorf("%s was saved by a different version", path)
	}
	p := partsOf(s)
	if err := store.ReadChanges(path, s.Changes, key, func(cs []store.Change) error { return store.MakeChanges(p, cs) }); err != nil {
		return false, err
	}
	if p.hollow() {
		return false, fmt.Errorf("%s is damaged: something in it is empty", store.ChangesFile(path))
	}
	s = p.save()
	if s.PriceUnit == 0 {
		s.oldPrices()
	}
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if s.EVM == nil && s.Eth != nil {
		s.Eth.Vaults = s.EthVaults
		s.EVM = map[string]*xEthRec{"eth": s.Eth}
	}
	x.kept = XSave{Chains: map[string]xChainRec{}, EVM: map[string]*xEthRec{}}
	for id, cr := range s.Chains {
		if _, ok := x.Chains[id]; !ok {
			x.kept.Chains[id] = cr
		}
	}
	for _, vr := range s.Vaults {
		if _, ok := x.Chains[vr.Chain]; !ok {
			x.kept.Vaults = append(x.kept.Vaults, vr)
		}
	}
	for id, er := range s.EVM {
		if x.EVM[id] == nil {
			x.kept.EVM[id] = er
		}
	}
	nodes.NotRunning(path, x.kept.Chains, x.kept.EVM)
	for id, cr := range s.Chains {
		xc, ok := x.Chains[id]
		if !ok {
			continue
		}
		if err := nodes.SameChain(path, id, cr.Tag, xc.C); err != nil {
			return false, err
		}
		k, err := cr.Key.Key()
		if err != nil {
			return false, err
		}
		xc.Key, xc.Pay, xc.Coins, xc.Price, xc.Mode = k, rules.WalletScript(k), nodes.UTXOLoad(cr.Coins), cr.Price, cr.Mode
		if err := xc.C.SentLoad(cr.Sent); err != nil {
			return false, err
		}
		for _, tx := range xc.C.Sent {
			xc.MarkSpent(tx)
		}
	}
	var fills []func(map[string][]*FillLeg) // half-done trades for a fill, once the order books are loaded
	for _, vr := range s.Vaults {
		vr := vr
		if _, ok := x.Chains[vr.Chain]; !ok {
			continue
		}
		k, err := vr.Key.Key()
		if err != nil {
			return false, err
		}
		def, gens, states, err := vr.Vault.Load()
		if err != nil {
			return false, fmt.Errorf("vault %s: %v", vr.ID, err)
		}
		v := &XVault{id: vr.ID, VaultBase: VaultBase{Account: vr.Account, Chain: vr.Chain, Settling: vr.Settling, PutBack: vr.PutBack, Events: vr.Events},
			Key: k, Def: def, Gens: gens, States: states, Opened: vr.Opened, spliceFinished: vr.SpliceFinished,
			Published: rules.StateAt(states, vr.Published), PublishedBy: vr.PublishedBy, Closed: vr.Closed, SweepKind: vr.SweepKind, Regained: vr.Regained}
		if v.SpliceTx, err = nodes.TxLoad(vr.SpliceTx); err != nil {
			return false, err
		}
		if v.settleTx, err = nodes.TxLoad(vr.SettleTx); err != nil {
			return false, err
		}
		if err := v.loadOffers(vr.Pend, vr.Dropped); err != nil {
			return false, fmt.Errorf("vault %s: %v", vr.ID, err)
		}
		if vr.Pend != nil && vr.Pend.Leg > 0 {
			fills = append(fills, func(legs map[string][]*FillLeg) { v.Pend.leg = legAt(legs[v.Chain], vr.Pend.Leg) })
		}
		x.Vaults[v.id] = v
	}
	if s.Cash != nil {
		x.CashOf = s.Cash
	}
	for chain, er := range s.EVM {
		xe := x.EVM[chain]
		if xe == nil {
			continue
		}
		if er == nil {
			return false, fmt.Errorf("%s is damaged: its %s part is empty", path, nodes.EVMName(chain))
		}
		xe.Mode = er.Mode
		if !basics.IsUSD(chain) { // (dollars use Ethereum's key: usdKeys below)
			k, err := er.Key.Key()
			if err != nil {
				return false, err
			}
			xe.key, xe.Addr, xe.Price = k, xe.C.AddrOf(k), er.Price
			xe.C.SendsAs(xe.Addr)
			xe.Q.SendsAs(xe.Addr)
			xe.C.SentLoad(er.Sent)
		}
		on := nodes.SavedContracts(chain, er.Ver, er.Contract, er.PQContract, er.OldContract, er.OldPQ) // nodes/evm_versions.go
		on.Use(xe.C, xe.Q)                                                                              // (what the chains program forgot, the exchange tells it again)
		xe.ownersLoad(er.Owners, er.OwnersAt)
		left := 0
		for _, vr := range er.Vaults {
			pq, id, ok := rules.ParseEthVault(chain, vr.ID)
			if !ok || (pq && vr.PQ == nil) {
				continue
			}
			if !on.Still(xe.C, xe.Q, pq, id) {
				left++
				continue
			}
			v := &XEthVault{ID: id, VaultBase: VaultBase{Account: vr.Account, Chain: chain, Settling: vr.Settling, PutBack: vr.PutBack, Events: vr.Events},
				PQ: vr.PQ.Load(), User: vr.User, States: rules.EthStatesLoad(vr.States), FundTx: vr.FundTx, fundAmt: vr.FundAmt, FundAsk: vr.FundAsk,
				ExchLast: vr.ExchLast, ExchPend: vr.ExchPend, Closed: vr.Closed, Pend: vr.Pend.load()}
			if vr.Pend != nil && vr.Pend.Leg > 0 {
				chain, leg := chain, vr.Pend.Leg
				fills = append(fills, func(legs map[string][]*FillLeg) { v.Pend.leg = legAt(legs[chain], leg) })
			}
			xe.Vaults[vr.ID] = v
		}
		if left > 0 {
			fmt.Printf("The %s contract changed (a restarted test node, or a new version of the contract), so the vaults saved on the old one are left out.\n", nodes.EVMName(chain))
		}
		if on.Still(xe.C, xe.Q, true, big.NewInt(nodes.FirstVault)) || on.Still(xe.C, xe.Q, true, big.NewInt(0)) {
			xe.PQPending = map[string][]*rules.PQBook{}
			for acct, books := range er.PQPending {
				for _, b := range books {
					xe.PQPending[acct] = append(xe.PQPending[acct], b.Load())
				}
			}
		}
	}
	x.usdKeys()
	x.Books = map[string]*book{}
	legs := map[string][]*FillLeg{} // as they were numbered in the file
	for chain, br := range s.Books {
		b := &book{trades: br.Trades, Seq: br.Seq}
		byID := map[int]*BookOrder{}
		for _, o := range br.Orders {
			bo := &BookOrder{ID: o.ID, Account: o.Account, Chain: o.Chain, Vault: o.Vault, Side: o.Side,
				Price: o.Price, Sats: o.Sats, Left: o.Left, Seq: o.Seq, Status: o.Status, Note: o.Note, Trigger: o.Trigger, above: o.Above,
				trail: o.Trail, t0: o.T0, p0: o.P0, link: o.Link, until: o.Until, ref: o.Ref, now: o.Now, Pay: o.Pay, over: o.Over, Fee: o.Fee, rest: o.Rest, feeRest: o.FeeRest}
			if !o.Cents { // from before: it set aside sums that were rounded down, so that's what it comes to
				if bo.feeRest = 10_000 - 1; bo.Side == "buy" {
					bo.rest = basics.CentParts - 1
				}
			}
			byID[o.ID] = bo
			b.Orders = append(b.Orders, bo)
		}
		for _, l := range br.Legs {
			var leg *FillLeg
			if o := byID[l.Order]; o != nil {
				leg = &FillLeg{Order: o, Side: l.Side, Price: l.Price, Sats: l.Sats, Done: l.Done, paid: l.Paid, Priced: l.Priced, Costs: l.Cost, Fees: l.Fee}
				b.Legs = append(b.Legs, leg)
			}
			legs[chain] = append(legs[chain], leg)
		}
		for i, l := range br.Legs {
			if leg := legs[chain][i]; leg != nil && l.First != 0 {
				leg.at = time.Now() // its time starts again: nobody could sign while the program wasn't running
				if leg.first = legAt(legs[chain], l.First); leg.first == nil {
					leg.first = &FillLeg{gone: true}
				}
			}
		}
		x.Books[chain] = b
	}
	for _, set := range fills {
		set(legs)
	}
	x.OrderSeq = s.OrderSeq
	if s.ID != "" {
		x.ID, x.name = s.ID, s.Name
	}
	for a, k := range s.Accounts {
		x.AcctKeys[a] = k
	}
	if s.AdminToken != "" {
		x.AdminToken = s.AdminToken
	}
	x.starterLoad(s.Starter)
	x.Firsts = s.Firsts
	x.notice, x.contact = s.Announce, s.Contact
	x.Tell.Load(s.Tell)
	x.FeedLoad(s.Prices) // before the maker, so its quotes know which prices follow the real market
	x.LoadCandles(path)
	x.MakerLoad(s.Maker)
	if f := s.Fees; f != nil && min(f.Now, f.Book) >= 0 && max(f.Now, f.Book) <= rules.FeeMost {
		x.Fees = *f
	}
	if s.CashSeq != nil {
		x.CashSeq = s.CashSeq
	}
	x.stats = s.Stats
	x.reservesLoad(s.Reserves)
	if x.PutBackAt = s.PutBack; s.Copy != 0 {
		x.putBackFrom(s.Copy)
	}
	return true, nil
}

// oldPrices turns a file saved when prices were whole dollars into prices in
// millionths of a dollar (basics/price.go).
func (s *XSave) oldPrices() {
	for id, cr := range s.Chains {
		cr.Price *= basics.PerDollar
		s.Chains[id] = cr
	}
	for _, er := range s.EVM {
		if er != nil {
			er.Price *= basics.PerDollar
		}
	}
	if s.Eth != nil && s.EVM == nil {
		s.Eth.Price *= basics.PerDollar
	}
	for c, br := range s.Books {
		for i := range br.Orders {
			br.Orders[i].Price *= basics.PerDollar
		}
		for i := range br.Legs {
			br.Legs[i].Price *= basics.PerDollar
		}
		for i := range br.Trades {
			br.Trades[i].Price *= basics.PerDollar
		}
		s.Books[c] = br
	}
	s.PriceUnit = basics.PerDollar
}
