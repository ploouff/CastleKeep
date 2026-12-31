package main

// Saving the exchange and the wallets to disk, so they carry on after a
// restart. Only the inputs are saved: keys, amounts, signatures, secrets and
// a few transactions. The scripts and transactions of every vault state are
// rebuilt from them on load, exactly as they were built the first time.
//
// The files hold private keys and revocation secrets in plain JSON. That is
// fine for test coins only. A trade that was half-done when a program stopped
// is saved too, and is finished when it starts again (vault_finish.go). Only
// a splice the exchange hasn't sent yet is dropped, since its signing nonces
// are never saved. Test networks only. Not audited.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/wire"
)

const saveVersion = 1

// ------------------------------------------------------------------ shared records

type keyHex string

func keyRec(k *btcec.PrivateKey) keyHex {
	if k == nil {
		return ""
	}
	return keyHex(hex.EncodeToString(k.Serialize()))
}

func (h keyHex) key() (*btcec.PrivateKey, error) {
	b, err := hex.DecodeString(string(h))
	if err != nil || len(b) != 32 {
		return nil, errors.New("a saved key is damaged")
	}
	k, _ := btcec.PrivKeyFromBytes(b)
	return k, nil
}

func txRec(tx *wire.MsgTx) string {
	if tx == nil {
		return ""
	}
	return txHex(tx)
}

func txLoad(s string) (*wire.MsgTx, error) {
	if s == "" {
		return nil, nil
	}
	return parseTxHex(s)
}

type utxoRec struct {
	Op     wire.OutPoint
	Amt    int64
	Script []byte `json:",omitempty"` // the wallet address it pays (none: the wallet's first, Taproot, address)
}

func utxoRecs(us []utxo) []utxoRec {
	out := []utxoRec{}
	for _, u := range us {
		out = append(out, utxoRec{u.op, u.amt, u.script})
	}
	return out
}

func utxoLoad(rs []utxoRec) []utxo {
	var out []utxo
	for _, r := range rs {
		out = append(out, utxo{r.Op, r.Amt, r.Script})
	}
	return out
}

type defRec struct {
	User, Exch, UserPay, ExchPay []byte
	Delay, D2                    int64
	Anchors                      bool `json:",omitempty"`
	MuSig2                       bool `json:",omitempty"`
	NoDust                       bool `json:",omitempty"`
	// hidden-key vaults (vault_btc_hidden.go)
	Hidden                bool   `json:",omitempty"`
	UserChain, ExchChain  []byte `json:",omitempty"`
	UserAnchor, UserSweep []byte `json:",omitempty"`
}

type genRec struct {
	Out                                        wire.OutPoint
	Amt, UserDep, ExchDep                      int64
	ExitSigU, ExitSigX, RefundSigU, RefundSigX []byte
}

type stateRec struct {
	Index, Gen                                         int
	Label                                              string
	UserSats, ExchSats                                 int64
	RHash, UHash, UserSigE, ExchSigU, RSecret, USecret []byte
	Revoked                                            bool
}

// vaultRec is the part of a Bitcoin/Litecoin vault both sides keep.
type vaultRec struct {
	Def    defRec
	Gens   []genRec
	States []stateRec
}

func saveVault(d *vaultDef, gens []*vgen, states []*pstate) vaultRec {
	r := vaultRec{Def: defRec{User: d.user, Exch: d.exch, UserPay: d.userPay, ExchPay: d.exchPay, Delay: d.delay, D2: d.d2,
		Anchors: d.anchors, MuSig2: d.musig, NoDust: d.noDust}}
	if d.hidden {
		r.Def.Hidden, r.Def.UserChain, r.Def.ExchChain, r.Def.UserAnchor, r.Def.UserSweep = true, d.ucRaw, d.xcRaw, d.userAnchor, d.userSweep
	}
	for _, g := range gens {
		r.Gens = append(r.Gens, genRecOf(g))
	}
	for _, s := range states {
		r.States = append(r.States, stateRecOf(s))
	}
	return r
}

// wSaveVault is saveVault for the wallet's own file. A browser has room for
// about 5 MB in all, so the signatures on older states stay out: publishing a
// revoked state only loses coins, and punishing the exchange for one takes its
// secret, not these.
func wSaveVault(v *wVault) vaultRec {
	r := saveVault(v.def, v.gens, v.states)
	for i := 0; i < len(r.States)-4; i++ {
		if s := &r.States[i]; s.Revoked {
			s.UserSigE, s.ExchSigU = nil, nil
		}
	}
	return r
}

func stateRecOf(s *pstate) stateRec {
	return stateRec{s.Index, s.Gen, s.Label, s.UserSats, s.ExchSats,
		s.rHash, s.uHash, s.userSigE, s.exchSigU, s.rSecret, s.uSecret, s.revoked}
}

// loadState rebuilds one state of generation g.
func (d *vaultDef) loadState(g *vgen, sr stateRec) (*pstate, error) {
	s, err := d.buildState(g, sr.Index, sr.Gen, sr.Label, sr.UserSats, sr.ExchSats, sr.RHash, sr.UHash)
	if err != nil {
		return nil, err
	}
	s.userSigE, s.exchSigU, s.rSecret, s.uSecret, s.revoked = sr.UserSigE, sr.ExchSigU, sr.RSecret, sr.USecret, sr.Revoked
	return s, nil
}

func genRecOf(g *vgen) genRec {
	return genRec{g.vaultOut, g.vaultAmt, g.userDep, g.exchDep, g.exitSigU, g.exitSigX, g.refundSigU, g.refundSigX}
}

// loadGen rebuilds generation number i.
func (d *vaultDef) loadGen(i int, gr genRec) *vgen {
	g := d.buildGen(i, gr.Out, gr.Amt, gr.UserDep, gr.ExchDep)
	g.exitSigU, g.exitSigX, g.refundSigU, g.refundSigX = gr.ExitSigU, gr.ExitSigX, gr.RefundSigU, gr.RefundSigX
	return g
}

// load rebuilds the vault definition, its generations and states.
func (r vaultRec) load() (*vaultDef, []*vgen, []*pstate, error) {
	var d *vaultDef
	var err error
	if r.Def.Delay < 1 || r.Def.Delay > 65535 || r.Def.D2 < 1 || r.Def.D2 > 65535 { // blocks
		return nil, nil, nil, errors.New("a saved waiting time is damaged")
	}
	if r.Def.Hidden {
		d, err = newHiddenDef(r.Def.UserChain, r.Def.ExchChain, r.Def.UserPay, r.Def.UserAnchor, r.Def.UserSweep, r.Def.ExchPay, r.Def.Delay, r.Def.D2)
	} else {
		d, err = newVaultDef(r.Def.User, r.Def.Exch, r.Def.UserPay, r.Def.ExchPay, r.Def.Delay, r.Def.D2)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	d.noDust = r.Def.NoDust
	if !d.hidden {
		d.anchors = r.Def.Anchors
		if err := d.setMuSig2(r.Def.MuSig2); err != nil {
			return nil, nil, nil, err
		}
	}
	var gens []*vgen
	for i, gr := range r.Gens {
		if gr.UserDep < 0 || gr.ExchDep < 0 || gr.UserDep+gr.ExchDep <= 0 {
			return nil, nil, nil, errors.New("a saved deposit is damaged")
		}
		gens = append(gens, d.loadGen(i, gr))
	}
	var states []*pstate
	for _, sr := range r.States {
		if sr.Gen < 0 || sr.Gen >= len(gens) {
			return nil, nil, nil, errors.New("a saved state points at a missing generation")
		}
		s, err := d.loadState(gens[sr.Gen], sr)
		if err != nil {
			return nil, nil, nil, err
		}
		states = append(states, s)
	}
	return d, gens, states, nil
}

func stateIndex(states []*pstate, s *pstate) int {
	for i, x := range states {
		if x == s {
			return i
		}
	}
	return -1
}

func stateAt(states []*pstate, i int) *pstate {
	if i < 0 || i >= len(states) {
		return nil
	}
	return states[i]
}

type ethStateRec struct {
	Index              int
	Label              string
	UserSats, ExchSats int64
	Height             int64
	UserSig, ExchSig   []byte
}

func ethStateRecs(ss []*ethState) []ethStateRec {
	out := []ethStateRec{}
	for _, s := range ss {
		out = append(out, ethStateRecOf(s))
	}
	return out
}

// wEthStateRecs is ethStateRecs for the wallet's own file. It never uses an
// older state's signatures (the contract takes the newest), and on a
// quantum-resistant vault they'd be nearly 7 KB a trade, so only the last few
// states keep theirs.
func wEthStateRecs(ss []*ethState) []ethStateRec {
	out := ethStateRecs(ss)
	for i := 0; i < len(out)-4; i++ {
		out[i].UserSig, out[i].ExchSig = nil, nil
	}
	return out
}

func ethStateRecOf(s *ethState) ethStateRec {
	return ethStateRec{s.Index, s.Label, s.UserSats, s.ExchSats, s.Height, s.userSig, s.exchSig}
}

func ethStateLoad(r ethStateRec) *ethState {
	return &ethState{Index: r.Index, Label: r.Label, UserSats: r.UserSats, ExchSats: r.ExchSats, Height: r.Height, userSig: r.UserSig, exchSig: r.ExchSig}
}

func ethStatesLoad(rs []ethStateRec) []*ethState {
	var out []*ethState
	for _, r := range rs {
		out = append(out, ethStateLoad(r))
	}
	return out
}

// Saved files are read and written through these two. The browser wallet
// (app_browser_js.go) points them at the browser's own storage instead of a disk.
var (
	readStored  = os.ReadFile
	writeStored = writeDisk
	addStored   = addDisk // for the changes files (app_save_changes.go), which only the exchange and the watchtower have
)

// writeFile saves data at path (on the disk, or in the browser wallet's storage).
func writeFile(path string, data []byte) error { return writeStored(path, data) }

// writeDisk writes data next to path and then renames it into place, so a
// crash never leaves a half-written file.
func writeDisk(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// addDisk adds data to the end of the file at path. (It isn't made if it's
// missing: then something is wrong with it.)
func addDisk(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if e := f.Close(); err == nil {
		err = e
	}
	return err
}

// setAside renames an old save file (or folder) out of the way instead of
// deleting it, for -fresh.
func setAside(path string) (string, error) {
	if _, err := os.Stat(path); err != nil {
		return "", nil
	}
	to := path + ".old-" + time.Now().Format("20060102-150405")
	if err := os.Rename(path, to); err != nil {
		return "", err
	}
	if _, err := os.Stat(changesFile(path)); err == nil {
		return to, os.Rename(changesFile(path), changesFile(to))
	}
	return to, nil
}

// DataDir is where the separate programs keep their files by default.
func DataDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, "castlekeep-data")
	}
	return "castlekeep-data"
}

// ------------------------------------------------------------------ exchange

type xChainRec struct {
	Tag   string // which test chain (see chainConn.tag)
	Key   keyHex
	Coins []utxoRec
	Price int64
	Mode  string
	Sent  []string `json:",omitempty"` // transactions not in a block yet (chain_btc_again.go)
}

type xVaultRec struct {
	ID, Account, Chain string
	Key                keyHex
	Vault              vaultRec
	Opened             bool
	SpliceTx           string
	SpliceFinished     bool
	SettleTx           string
	Settling           bool
	Published          int // index into States, or -1
	PublishedBy        string
	Closed, SweepKind  string
	Events             []string
	Pend               *xPendRec  `json:",omitempty"` // a trade waiting for the wallet's signature (vault_finish.go)
	Dropped            []stateRec `json:",omitempty"` // offers the wallet gave up on
	Regained           bool       `json:",omitempty"` // what it paid the exchange is among its coins again
	PutBack            bool       `json:",omitempty"` // app_put_back.go
}

type xEthRec struct {
	Key         keyHex
	Contract    string // the vaults below only make sense on this contract
	PQContract  string `json:",omitempty"` // and quantum-resistant vaults ("q" IDs) on this one
	OldContract string `json:",omitempty"` // vaults with a number below firstVault are on these (chain_evm_versions.go)
	OldPQ       string `json:",omitempty"`
	Ver         int    `json:",omitempty"` // contractsVer
	Price       int64
	Mode        string
	Vaults      []xEthVaultRec
	PQPending   map[string][]pqBookRec `json:",omitempty"` // books made for vaults not opened yet, by account
	Sent        []string               `json:",omitempty"` // transactions not in a block yet (chain_evm_again.go)
	Owners      map[string]string      `json:",omitempty"` // scanOwners (wallet_catchup.go)
	OwnersAt    map[string]int64       `json:",omitempty"`
}

// pqBookRec is a book of one-time keys: its secret seed and the first page
// not used yet. (The tree is rebuilt from the seed.)
type pqBookRec struct {
	Seed []byte
	Next int
	Key  []byte
}

// pqSideRec is one side's part of a quantum-resistant vault.
type pqSideRec struct {
	Book     pqBookRec
	TheirKey []byte
	TheirMax int
}

func pqBookRecOf(b *pqBook) pqBookRec { return pqBookRec{b.seed, b.next, b.Key()} }

func (r pqBookRec) load() *pqBook {
	b := pqBookFrom(r.Seed, r.Next)
	if len(r.Key) == 32 {
		b.key = r.Key
	}
	return b
}

func pqSideRecOf(p *pqSide) *pqSideRec {
	if p == nil {
		return nil
	}
	return &pqSideRec{pqBookRecOf(p.book), p.theirKey, p.theirMax}
}

// load gives the side back. The wallet asks the exchange about its pages
// again before signing (synced false): the file may be an old backup.
func (r *pqSideRec) load() *pqSide {
	if r == nil {
		return nil
	}
	return &pqSide{book: r.Book.load(), theirKey: r.TheirKey, theirMax: r.TheirMax}
}

type xEthVaultRec struct {
	ID, Account, User string
	PQ                *pqSideRec `json:",omitempty"`
	States            []ethStateRec
	FundTx            string
	FundAmt           int64
	Settling          bool
	ExchLast          int
	ExchPend          string
	Closed            bool
	Events            []string
	Pend              *xEthPendRec `json:",omitempty"` // a state waiting for the wallet's signature (vault_finish.go)
	FundAsk           []byte       `json:",omitempty"` // the wallet's signature on the last buying capacity it asked for
	PutBack           bool         `json:",omitempty"` // app_put_back.go
}

type orderRec struct {
	ID                    int
	Account, Chain, Vault string
	Side                  string
	Price, Sats, Left     int64
	Seq                   int
	Status                string
	Note                  string `json:",omitempty"`
	Trigger               int64  `json:",omitempty"` // a stop order (exchange_book.go)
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
	Rest                  int64  `json:",omitempty"` // parts of a cent carried over between its fills (exchange_fee.go)
	FeeRest               int64  `json:",omitempty"`
}

type legRec struct {
	Order       int
	Side        string
	Price, Sats int64
	Done        bool
	First       int   `json:",omitempty"` // the fill that has to be signed before it, counted from 1 (exchange_book_pairs.go)
	Paid        bool  `json:",omitempty"` // the dollars for it came out of the dollar vault
	Priced      bool  `json:",omitempty"` // what it moves, in cents
	Cost, Fee   int64 `json:",omitempty"`
}

type bookRec struct {
	Orders []orderRec
	Legs   []legRec
	Trades []BookTrade
	Seq    int
}

type xSave struct {
	Version    int
	Chains     map[string]xChainRec
	Vaults     []xVaultRec
	Cash       map[string]int64
	EVM        map[string]*xEthRec // eth, pol, base, bnb, avax
	Eth        *xEthRec            // files saved before the other EVM chains: Ethereum only
	EthVaults  []xEthVaultRec
	Books      map[string]bookRec
	OrderSeq   int
	Accounts   map[string]string    `json:",omitempty"` // shared mode: each account's key (app_shared.go)
	AdminToken string               `json:",omitempty"` // shared mode: the operator's token
	Tell       string               `json:",omitempty"` // where messages to the operator go (app_tell.go)
	Starter    *starterRec          `json:",omitempty"` // starter coins: the setting and what was given (exchange_starter.go)
	Firsts     []firstPay           `json:",omitempty"` // first coins sold lately (exchange_first.go)
	Fees       *feeCfg              `json:",omitempty"` // the trading fee (exchange_fee.go)
	Maker      *makerRec            `json:",omitempty"` // the exchange's own quotes and moving prices (exchange_maker.go)
	CashSeq    map[string]int64     `json:",omitempty"` // how many times each account's cash changed (exchange_reserves.go)
	Reserves   *reservesRec         `json:",omitempty"` // proof of reserves setting and snapshots (exchange_reserves.go)
	PriceUnit  int64                `json:",omitempty"` // perDollar; 0 = saved when prices were whole dollars (oldPrices)
	Prices     *feedRec             `json:",omitempty"` // real-world prices or test prices (chart_prices.go)
	Stats      map[string]*dayStats `json:",omitempty"` // trades and active wallets per UTC day (exchange_health.go)
	ID, Name   string               `json:",omitempty"` // what it calls itself (exchange_list.go)
	Announce   *Announcement        `json:",omitempty"` // the operator's message (exchange_announce.go)
	Contact    string               `json:",omitempty"` // who runs the server (exchange_announce.go)
	Changes    string               `json:",omitempty"` // the changes file that goes with it (app_save_changes.go)
	Copy       int64                `json:",omitempty"` // this file is a daily copy, made then (app_put_back.go)
	PutBack    int64                `json:",omitempty"` // the exchange was started from one made then
}

// SaveTo makes the exchange save itself to path after every change.
func (x *Exchange) SaveTo(path string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.file, x.log = path, changeLog{}
	x.save()
}

// save writes what changed, if anything did (x.mu held; app_save_changes.go).
func (x *Exchange) save() {
	if x.file == "" || runtime.GOOS == "js" { // (a browser has an exchange only for practice, app_rob.go)
		return
	}
	asked := x.saveAsked.Load() // whoever asked before this has made their changes
	defer func() {
		if x.saveErr == "" {
			x.saveDone = asked
		}
	}()
	var err error
	if x.saveErr == "" && x.log.goes(x.file) {
		if err = x.saveChanges(); err == nil {
			return
		}
	}
	// (After an error it writes everything: that shows whether it's over.)
	x.saveAll(x.parts(true), err)
}

func (x *Exchange) saveChanges() error {
	now := x.parts(false)
	cs, err := changesBetween(x.saved, now)
	if err != nil {
		return err
	}
	if len(cs) > 0 {
		if err := x.log.add(cs, x.seal); err != nil {
			return err
		}
	}
	x.saved = now
	if checkSaves {
		if missed, err := changesBetween(now, x.parts(true)); err != nil || len(missed) > 0 {
			panic(fmt.Sprintf("the exchange's save missed something: %v %+v", err, missed))
		}
	}
	return nil
}

// saveAll writes the whole file. was is what went wrong before it, if
// anything: only told if this goes wrong as well.
func (x *Exchange) saveAll(p *xParts, was error) {
	err := x.log.begin(x.file, func(id string) ([]byte, error) { return x.fileData(p, id) })
	if err != nil {
		if was != nil {
			err = was
		}
		if msg := err.Error(); msg != x.saveErr {
			x.saveErr = msg
			fmt.Println("Couldn't save the exchange's data:", msg)
		}
		return
	}
	x.saved, x.saveErr = p, ""
}

// fileData is the whole file, naming the changes that go with it ("": none).
func (x *Exchange) fileData(p *xParts, changes string) ([]byte, error) {
	s := p.save()
	if changes != "" {
		s.Version, s.Changes = changesVersion, changes
	}
	data, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return sealIfSet(x.seal, data)
}

// fold puts the changes into the file when it's time to (x.mu held), and
// looks at everything while it does, in case a save missed something.
func (x *Exchange) fold(now time.Time) {
	if x.saveErr != "" || !x.log.goes(x.file) || !x.log.due(now) {
		return
	}
	p := x.parts(true)
	if missed, _ := changesBetween(x.saved, p); len(missed) > 0 {
		fmt.Printf("A mistake in the program: %d changes weren't saved right away (%s). They are now.\n", len(missed), strings.Join(missed[0].P, "/"))
	}
	x.saveAll(p, nil)
}

// SaveAndStop leaves one complete file behind when the program stops. It
// keeps the exchange locked, so nothing changes after it.
func (x *Exchange) SaveAndStop() {
	x.mu.Lock()
	if x.file == "" {
		return
	}
	data, err := x.fileData(x.parts(true), "")
	if err == nil {
		err = writeStored(x.file, data)
	}
	if err != nil {
		fmt.Println("Couldn't put the exchange's data into one file:", err) // (the file and its changes are still there)
		return
	}
	os.Remove(changesFile(x.file))
}

// xParts is the exchange's record with its long lists by name, so a save
// finds what changed quickly. The records behind the pointers are never
// changed: when something changes, they're made again.
func init() {
	compareFast(map[string]*xVaultRec(nil))
	compareFast(map[string]*xEthVaultRec(nil))
	compareFast(map[int]*orderRec(nil))
}

type xParts struct {
	Head   xSave
	Vaults map[string]*xVaultRec
	EVM    map[string]map[string]*xEthVaultRec
	Orders map[string]map[int]*orderRec
}

// save puts the parts together as they are in the file.
func (p *xParts) save() xSave {
	s := p.Head
	s.Vaults, s.EthVaults = make([]xVaultRec, 0, len(p.Vaults)), []xEthVaultRec{}
	for _, v := range p.Vaults {
		s.Vaults = append(s.Vaults, *v)
	}
	sortBy(s.Vaults, func(v xVaultRec) string { return v.ID })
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
		sortBy(er.Vaults, func(v xEthVaultRec) string { return fmt.Sprintf("%021s", v.ID) })
		s.EVM[id] = &er
	}
	s.Books = maps.Clone(s.Books)
	for chain, os := range p.Orders {
		br := s.Books[chain]
		br.Orders = make([]orderRec, 0, len(os))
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
func partsOf(s xSave) *xParts {
	p := &xParts{Head: s, Vaults: map[string]*xVaultRec{}, EVM: map[string]map[string]*xEthVaultRec{}, Orders: map[string]map[int]*orderRec{}}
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
		p.Orders[chain] = map[int]*orderRec{}
		for i := range br.Orders {
			p.Orders[chain][br.Orders[i].ID] = &br.Orders[i]
		}
		br.Orders = nil
		p.Head.Books[chain] = br
	}
	return p
}

func (x *Exchange) record() xSave { return x.parts(true).save() }

// parts is everything as it is now (x.mu held). Vaults nobody touched since
// their record was made keep it; all makes every record again.
func (x *Exchange) parts(all bool) *xParts {
	s := xSave{Version: saveVersion, Chains: map[string]xChainRec{}, Cash: maps.Clone(x.cash), Books: map[string]bookRec{}, OrderSeq: x.orderSeq,
		PriceUnit: perDollar, PutBack: x.putBackAt, Prices: x.feedRecord(), Stats: x.statsRecord(), ID: x.id, Name: x.name, Announce: x.notice, Contact: x.contact}
	p := &xParts{Vaults: make(map[string]*xVaultRec, len(x.vaults)), EVM: map[string]map[string]*xEthVaultRec{}, Orders: map[string]map[int]*orderRec{}}
	if len(x.acctKeys) > 0 {
		s.Accounts = maps.Clone(x.acctKeys)
	}
	s.AdminToken, s.Tell = x.adminToken, x.tell.addr()
	s.Starter, s.Firsts = x.starterRecord(), x.firsts
	s.Maker = x.makerRecord()
	if x.fees.Set {
		f := x.fees
		s.Fees = &f
	}
	s.CashSeq = maps.Clone(x.cashSeq)
	s.Reserves = x.reservesRecord()
	for id, xc := range x.chains {
		s.Chains[id] = xChainRec{xc.c.tag(), keyRec(xc.key), utxoRecs(xc.coins), xc.price, xc.mode, xc.c.sentRecs()}
	}
	for id, v := range x.vaults {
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
	for id, xe := range x.evm {
		er := &xEthRec{Key: keyRec(xe.key), Contract: xe.c.contract, PQContract: xe.q.contract, OldContract: olderOf(xe.c), OldPQ: olderOf(xe.q), Ver: contractsVer, Price: xe.price, Mode: xe.mode, Sent: xe.c.out.recs()}
		if isUSD(id) {
			er.Key, er.Sent = "", nil // Ethereum's
		}
		er.Owners, er.OwnersAt = xe.ownersSave()
		p.EVM[id] = make(map[string]*xEthVaultRec, len(xe.vaults))
		for _, v := range xe.vaults {
			r := x.ethVaultRecord(v, all)
			p.EVM[id][r.ID] = r
		}
		for acct, books := range xe.pqPending {
			if len(books) == 0 {
				continue
			}
			if er.PQPending == nil {
				er.PQPending = map[string][]pqBookRec{}
			}
			for _, b := range books {
				er.PQPending[acct] = append(er.PQPending[acct], pqBookRecOf(b))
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
	for chain, b := range x.books {
		br := bookRec{Trades: b.trades, Seq: b.seq, Legs: make([]legRec, 0, len(b.legs))}
		os := make(map[int]*orderRec, len(b.orders))
		for _, o := range b.orders {
			if o.house {
				continue // the exchange's own quotes are made again from the setting
			}
			if r := (orderRec{o.id, o.account, o.chain, o.vault, o.side, o.price, o.sats, o.left, o.seq, o.status, o.note, o.trigger, o.above, o.trail, o.t0, o.p0, o.link, o.until, o.ref, o.now, o.pay, o.over, o.fee, true, o.rest, o.feeRest}); o.rec == nil || *o.rec != r {
				o.rec = &r
			}
			os[o.id] = o.rec
		}
		for _, l := range b.legs {
			first := 0
			if l.waits() {
				first = x.legNo(chain, l.first)
			}
			br.Legs = append(br.Legs, legRec{l.order.id, l.side, l.price, l.sats, l.done, first, l.paid, l.priced, l.costs, l.fees})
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
	published                            *pstate
	by, closed, sweep, after             string
	pend                                 *xPending
	leg                                  int // the fill pend is for is saved by its place in a list that gets shorter
	last                                 [2]stateMark
}

type stateMark struct {
	s        *pstate
	revoked  bool
	sigs, us int
}

func (x *Exchange) vaultRecord(v *xVault, all bool) *xVaultRec {
	m := vaultMark{len(v.states), len(v.gens), len(v.events), len(v.dropped), v.opened, v.spliceFinished, v.settling, v.regained,
		v.spliceTx, v.settleTx, v.published, v.publishedBy, v.closed, v.sweepKind, "", v.pend, 0, [2]stateMark{}}
	if v.pend != nil {
		m.after, m.leg = v.pend.after, x.legNo(v.chain, v.pend.leg)
	}
	for i := range m.last {
		if n := len(v.states) - 1 - i; n >= 0 {
			s := v.states[n]
			m.last[i] = stateMark{s, s.revoked, len(s.userSigE) + len(s.exchSigU), len(s.uSecret)}
		}
	}
	if !all && v.rec != nil && !v.touched && v.mark == m {
		return v.rec
	}
	r := &xVaultRec{ID: v.id, Account: v.account, Chain: v.chain, Key: keyRec(v.key),
		Vault: saveVault(v.def, v.gens, v.states), Opened: v.opened, SpliceTx: txRec(v.spliceTx), SpliceFinished: v.spliceFinished,
		SettleTx: txRec(v.settleTx), Settling: v.settling, Published: stateIndex(v.states, v.published), PublishedBy: v.publishedBy,
		Closed: v.closed, SweepKind: v.sweepKind, Events: v.events, Pend: x.pendRecord(v), Dropped: droppedRecs(v.dropped), Regained: v.regained, PutBack: v.putBack}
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
	newest                    *ethState
	sigs                      int
}

func (x *Exchange) ethVaultRecord(v *xEthVault, all bool) *xEthVaultRec {
	m := ethVaultMark{states: len(v.states), events: len(v.events), funded: v.fundAmt, settling: v.settling, closed: v.closed,
		fund: v.fundTx, sent: v.exchPend, last: v.exchLast, pend: v.pend}
	if v.pq != nil {
		m.next, m.max = v.pq.book.next, v.pq.theirMax
	}
	if v.pend != nil {
		m.after, m.leg = v.pend.after, x.legNo(v.chain, v.pend.leg)
	}
	if len(v.states) > 0 {
		m.newest = v.latest()
		m.sigs = len(m.newest.userSig) + len(m.newest.exchSig)
	}
	if !all && v.rec != nil && !v.touched && v.mark == m {
		return v.rec
	}
	r := &xEthVaultRec{ethVaultKey(v.pq != nil, v.id), v.account, v.user, pqSideRecOf(v.pq), ethStateRecs(v.states), v.fundTx, v.fundAmt,
		v.settling, v.exchLast, v.exchPend, v.closed, v.events, x.ethPendRecord(v), v.fundAsk, v.putBack}
	if !all {
		v.rec, v.mark, v.touched = r, m, false
	}
	return r
}

// Load reads a saved exchange. Call it after NewExchange and AttachEth and
// before serving anything. It reports whether there was a file to load.
func (x *Exchange) Load(path string) (bool, error) {
	data, key, err := readWhole(path, x.seal)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var s xSave
	if err := json.Unmarshal(data, &s); err != nil {
		return false, fmt.Errorf("%s is damaged: %v", path, err)
	}
	if s.Version != saveVersion && s.Version != changesVersion {
		return false, fmt.Errorf("%s was saved by a different version", path)
	}
	p := partsOf(s)
	if err := readChanges(path, s.Changes, key, func(cs []change) error { return makeChanges(p, cs) }); err != nil {
		return false, err
	}
	if p.hollow() {
		return false, fmt.Errorf("%s is damaged: something in it is empty", changesFile(path))
	}
	s = p.save()
	if s.PriceUnit == 0 {
		s.oldPrices()
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if s.EVM == nil && s.Eth != nil {
		s.Eth.Vaults = s.EthVaults
		s.EVM = map[string]*xEthRec{"eth": s.Eth}
	}
	x.kept = xSave{Chains: map[string]xChainRec{}, EVM: map[string]*xEthRec{}}
	for id, cr := range s.Chains {
		if _, ok := x.chains[id]; !ok {
			x.kept.Chains[id] = cr
		}
	}
	for _, vr := range s.Vaults {
		if _, ok := x.chains[vr.Chain]; !ok {
			x.kept.Vaults = append(x.kept.Vaults, vr)
		}
	}
	for id, er := range s.EVM {
		if x.evm[id] == nil {
			x.kept.EVM[id] = er
		}
	}
	notRunning(path, x.kept.Chains, x.kept.EVM)
	for id, cr := range s.Chains {
		xc, ok := x.chains[id]
		if !ok {
			continue
		}
		if err := sameChain(path, id, cr.Tag, xc.c); err != nil {
			return false, err
		}
		k, err := cr.Key.key()
		if err != nil {
			return false, err
		}
		xc.key, xc.pay, xc.coins, xc.price, xc.mode = k, walletScript(k), utxoLoad(cr.Coins), cr.Price, cr.Mode
		if err := xc.c.sentLoad(cr.Sent); err != nil {
			return false, err
		}
		for _, tx := range xc.c.sent {
			xc.markSpent(tx)
		}
	}
	var fills []func(map[string][]*fillLeg) // half-done trades for a fill, once the order books are loaded
	for _, vr := range s.Vaults {
		vr := vr
		if _, ok := x.chains[vr.Chain]; !ok {
			continue
		}
		k, err := vr.Key.key()
		if err != nil {
			return false, err
		}
		def, gens, states, err := vr.Vault.load()
		if err != nil {
			return false, fmt.Errorf("vault %s: %v", vr.ID, err)
		}
		v := &xVault{id: vr.ID, vaultBase: vaultBase{account: vr.Account, chain: vr.Chain, settling: vr.Settling, putBack: vr.PutBack, events: vr.Events},
			key: k, def: def, gens: gens, states: states, opened: vr.Opened, spliceFinished: vr.SpliceFinished,
			published: stateAt(states, vr.Published), publishedBy: vr.PublishedBy, closed: vr.Closed, sweepKind: vr.SweepKind, regained: vr.Regained}
		if v.spliceTx, err = txLoad(vr.SpliceTx); err != nil {
			return false, err
		}
		if v.settleTx, err = txLoad(vr.SettleTx); err != nil {
			return false, err
		}
		if err := v.loadOffers(vr.Pend, vr.Dropped); err != nil {
			return false, fmt.Errorf("vault %s: %v", vr.ID, err)
		}
		if vr.Pend != nil && vr.Pend.Leg > 0 {
			fills = append(fills, func(legs map[string][]*fillLeg) { v.pend.leg = legAt(legs[v.chain], vr.Pend.Leg) })
		}
		x.vaults[v.id] = v
	}
	if s.Cash != nil {
		x.cash = s.Cash
	}
	for chain, er := range s.EVM {
		xe := x.evm[chain]
		if xe == nil {
			continue
		}
		if er == nil {
			return false, fmt.Errorf("%s is damaged: its %s part is empty", path, evmName(chain))
		}
		xe.mode = er.Mode
		if !isUSD(chain) { // (dollars use Ethereum's key: usdKeys below)
			k, err := er.Key.key()
			if err != nil {
				return false, err
			}
			xe.key, xe.addr, xe.price = k, xe.c.addrOf(k), er.Price
			xe.c.sendsAs(xe.addr)
			xe.q.sendsAs(xe.addr)
			xe.c.sentLoad(er.Sent)
		}
		on := savedContracts(chain, er.Ver, er.Contract, er.PQContract, er.OldContract, er.OldPQ) // chain_evm_versions.go
		on.use(xe.c, xe.q)                                                                        // (what the chains program forgot, the exchange tells it again)
		xe.ownersLoad(er.Owners, er.OwnersAt)
		left := 0
		for _, vr := range er.Vaults {
			pq, id, ok := parseEthVault(chain, vr.ID)
			if !ok || (pq && vr.PQ == nil) {
				continue
			}
			if !on.still(xe.c, xe.q, pq, id) {
				left++
				continue
			}
			v := &xEthVault{id: id, vaultBase: vaultBase{account: vr.Account, chain: chain, settling: vr.Settling, putBack: vr.PutBack, events: vr.Events},
				pq: vr.PQ.load(), user: vr.User, states: ethStatesLoad(vr.States), fundTx: vr.FundTx, fundAmt: vr.FundAmt, fundAsk: vr.FundAsk,
				exchLast: vr.ExchLast, exchPend: vr.ExchPend, closed: vr.Closed, pend: vr.Pend.load()}
			if vr.Pend != nil && vr.Pend.Leg > 0 {
				chain, leg := chain, vr.Pend.Leg
				fills = append(fills, func(legs map[string][]*fillLeg) { v.pend.leg = legAt(legs[chain], leg) })
			}
			xe.vaults[vr.ID] = v
		}
		if left > 0 {
			fmt.Printf("The %s contract changed (a restarted test node, or a new version of the contract), so the vaults saved on the old one are left out.\n", evmName(chain))
		}
		if on.still(xe.c, xe.q, true, big.NewInt(firstVault)) || on.still(xe.c, xe.q, true, big.NewInt(0)) {
			xe.pqPending = map[string][]*pqBook{}
			for acct, books := range er.PQPending {
				for _, b := range books {
					xe.pqPending[acct] = append(xe.pqPending[acct], b.load())
				}
			}
		}
	}
	x.usdKeys()
	x.books = map[string]*book{}
	legs := map[string][]*fillLeg{} // as they were numbered in the file
	for chain, br := range s.Books {
		b := &book{trades: br.Trades, seq: br.Seq}
		byID := map[int]*bookOrder{}
		for _, o := range br.Orders {
			bo := &bookOrder{id: o.ID, account: o.Account, chain: o.Chain, vault: o.Vault, side: o.Side,
				price: o.Price, sats: o.Sats, left: o.Left, seq: o.Seq, status: o.Status, note: o.Note, trigger: o.Trigger, above: o.Above,
				trail: o.Trail, t0: o.T0, p0: o.P0, link: o.Link, until: o.Until, ref: o.Ref, now: o.Now, pay: o.Pay, over: o.Over, fee: o.Fee, rest: o.Rest, feeRest: o.FeeRest}
			if !o.Cents { // from before: it set aside sums that were rounded down, so that's what it comes to
				if bo.feeRest = 10_000 - 1; bo.side == "buy" {
					bo.rest = centParts - 1
				}
			}
			byID[o.ID] = bo
			b.orders = append(b.orders, bo)
		}
		for _, l := range br.Legs {
			var leg *fillLeg
			if o := byID[l.Order]; o != nil {
				leg = &fillLeg{order: o, side: l.Side, price: l.Price, sats: l.Sats, done: l.Done, paid: l.Paid, priced: l.Priced, costs: l.Cost, fees: l.Fee}
				b.legs = append(b.legs, leg)
			}
			legs[chain] = append(legs[chain], leg)
		}
		for i, l := range br.Legs {
			if leg := legs[chain][i]; leg != nil && l.First != 0 {
				leg.at = time.Now() // its time starts again: nobody could sign while the program wasn't running
				if leg.first = legAt(legs[chain], l.First); leg.first == nil {
					leg.first = &fillLeg{gone: true}
				}
			}
		}
		x.books[chain] = b
	}
	for _, set := range fills {
		set(legs)
	}
	x.orderSeq = s.OrderSeq
	if s.ID != "" {
		x.id, x.name = s.ID, s.Name
	}
	for a, k := range s.Accounts {
		x.acctKeys[a] = k
	}
	if s.AdminToken != "" {
		x.adminToken = s.AdminToken
	}
	x.starterLoad(s.Starter)
	x.firsts = s.Firsts
	x.notice, x.contact = s.Announce, s.Contact
	x.tell.load(s.Tell)
	x.feedLoad(s.Prices) // before the maker, so its quotes know which prices follow the real market
	x.loadCandles(path)
	x.makerLoad(s.Maker)
	if f := s.Fees; f != nil && min(f.Now, f.Book) >= 0 && max(f.Now, f.Book) <= feeMost {
		x.fees = *f
	}
	if s.CashSeq != nil {
		x.cashSeq = s.CashSeq
	}
	x.stats = s.Stats
	x.reservesLoad(s.Reserves)
	if x.putBackAt = s.PutBack; s.Copy != 0 {
		x.putBackFrom(s.Copy)
	}
	return true, nil
}

// ------------------------------------------------------------------ wallet

type wVaultRec struct {
	ID             string
	Key            keyHex
	Vault          vaultRec
	Fund           string
	SpliceTx       string
	SpliceFinished bool
	ExchFault      string
	ExitSent       bool
	Taken          int `json:",omitempty"` // the last state it took over from the exchange, plus 1 (wallet_catchup.go)
	SettleTx       string
	CloseTx        string
	Published      int
	PublishedBy    string
	Closed         string
	SweepKind      string
	Events         []string
	Next           []byte       `json:",omitempty"` // unfinished steps (vault_finish.go)
	Wait           *tradeNote   `json:",omitempty"`
	Splices        []wSpliceRec `json:",omitempty"`
	Settling       bool         `json:",omitempty"`
	Told           string       `json:",omitempty"` // wallet_lookout.go
}

func (v *wVault) record() *wVaultRec {
	return &wVaultRec{ID: v.id, Key: keyRec(v.key), Vault: wSaveVault(v), Fund: txRec(v.fund),
		SpliceTx: txRec(v.spliceTx), SpliceFinished: v.spliceFinished, ExchFault: v.exchFault, ExitSent: v.exitSent,
		SettleTx: txRec(v.settleTx), CloseTx: txRec(v.closeTx), Published: stateIndex(v.states, v.published),
		PublishedBy: v.publishedBy, Closed: v.closed, SweepKind: v.sweepKind, Events: v.Events,
		Next: v.next, Wait: v.wait, Splices: spliceRecs(v.splices), Taken: v.taken, Settling: v.settling, Told: v.told}
}

func (vr *wVaultRec) load() (*wVault, error) {
	vk, err := vr.Key.key()
	if err != nil {
		return nil, err
	}
	def, gens, states, err := vr.Vault.load()
	if err != nil {
		return nil, err
	}
	if len(gens) == 0 || len(states) == 0 {
		return nil, errors.New("its saved states are missing")
	}
	v := &wVault{id: vr.ID, key: vk, def: def, gens: gens, states: states, spliceFinished: vr.SpliceFinished,
		heldBase: heldBase{looks: looks{taken: vr.Taken, copied: len(vr.Next) > 0}, exchFault: vr.ExchFault, offered: len(vr.Next) > 0,
			settling: vr.Settling, closed: vr.Closed, told: vr.Told, Events: vr.Events},
		exitSent: vr.ExitSent, published: stateAt(states, vr.Published), publishedBy: vr.PublishedBy, sweepKind: vr.SweepKind,
		next: vr.Next, towerOffer: len(vr.Next) > 0, towerHigh: len(vr.Next) > 0, wait: vr.Wait.late()}
	if err := v.loadSplices(vr.Splices); err != nil {
		return nil, err
	}
	for _, p := range []struct {
		s  string
		tx **wire.MsgTx
	}{{vr.Fund, &v.fund}, {vr.SpliceTx, &v.spliceTx}, {vr.SettleTx, &v.settleTx}, {vr.CloseTx, &v.closeTx}} {
		if *p.tx, err = txLoad(p.s); err != nil {
			return nil, err
		}
	}
	return v, nil
}

type wChainRec struct {
	Tag   string
	Key   keyHex
	Coins []utxoRec
	Vault *wVaultRec
	// new addresses, one per use (wallet_addresses.go); files saved before have none
	Seed  []byte       `json:",omitempty"`
	Next  uint32       `json:",omitempty"`
	Recv  *int         `json:",omitempty"`
	Shown []uint32     `json:",omitempty"`
	Sent  []string     `json:",omitempty"` // transactions not in a block yet (chain_btc_again.go)
	Old   []*wVaultRec `json:",omitempty"` // earlier vaults (vault_btc_earlier.go)
}

type wEthVaultRec struct {
	ID              string     // "q" and the number for a quantum-resistant vault
	PQ              *pqSideRec `json:",omitempty"`
	States          []ethStateRec
	OpenTx, ExitTx  string
	CloseTx, Closed string
	CapPending      bool
	CapSats         int64
	UserLast        int
	UserPend        string
	ExchFault       string
	Events          []string
	Wait            *ethWait `json:",omitempty"` // unfinished steps (vault_finish.go)
	CapUnsure       bool     `json:",omitempty"`
	OpenRaw         string   `json:",omitempty"` // read from older files: the deposit as it was signed (now in Sent)
	Settling        bool     `json:",omitempty"`
	Unproven        bool     `json:",omitempty"` // some older states came from the exchange, unchecked
	CapFor          int      `json:",omitempty"` // the state that CapSats was asked for with (0: a file from before this was kept)
	Told            string   `json:",omitempty"` // wallet_lookout.go
}

type wEthRec struct {
	Key         keyHex
	Contract    string
	PQContract  string `json:",omitempty"`
	OldContract string `json:",omitempty"` // chain_evm_versions.go
	OldPQ       string `json:",omitempty"`
	Ver         int    `json:",omitempty"`
	ExchAddr    string
	Vault       *wEthVaultRec
	Sent        []string `json:",omitempty"` // transactions not in a block yet (chain_evm_again.go)
	Books       int64    `json:",omitempty"` // the last quantum-resistant vault's number (bookNumber)
}

type wSave struct {
	Version       int
	Account, Name string
	WT            bool
	Chains        map[string]wChainRec
	EVM           map[string]*wEthRec // eth, pol, base, bnb, avax
	Eth           *wEthRec            // files saved before the other EVM chains: Ethereum only
	Orders        []wOrder
	Swap          *wSwap              `json:",omitempty"` // unfinished steps (vault_finish.go)
	Asked         []wAsked            `json:",omitempty"`
	Tower         *wTowerRec          `json:",omitempty"` // a separate watchtower in use (watchtower.go)
	Towers        []wTowerRec         `json:",omitempty"` // and others beside it (wallet_watchers.go)
	AcctKey       keyHex              `json:",omitempty"` // signs requests to the exchange (app_shared.go)
	Server        string              `json:",omitempty"` // a shared server it uses (-server, app_server.go)
	Backup        *wBackupRec         `json:",omitempty"` // an encrypted backup on the watchtower (watchtower_backup.go)
	PriceUnit     int64               `json:",omitempty"` // perDollar; 0 = saved when prices were whole dollars
	Trades        []wTrade            `json:",omitempty"` // read only: older files kept the last trades for the chart here; now in History
	History       []hEntry            `json:",omitempty"` // wallet_history.go
	HistoryOld    map[string]hTotal   `json:",omitempty"`
	Values        []hValue            `json:",omitempty"`
	Alerts        []wAlert            `json:",omitempty"` // price alerts (wallet_alerts.go)
	AlertsDone    []wAlertDone        `json:",omitempty"`
	Favourites    []string            `json:",omitempty"` // favourite coins in Markets (chart_markets.go)
	PaidByName    bool                `json:",omitempty"` // friends can pay it by username (wallet_friends.go)
	Friends       map[string]*wFriend `json:",omitempty"` // who it paid by username
	NotesGot      int64               `json:",omitempty"` // the last note about a payment (wallet_requests.go)
	NotesWait     []PayNote           `json:",omitempty"`
	Buys          map[string]*wBuy    `json:",omitempty"` // one-step buys (wallet_buy.go)
	Regular       []*wRegular         `json:",omitempty"` // wallet_regular.go
	IntoVault     int64               `json:",omitempty"` // older files: IntoVaults on Ethereum
	IntoVaults    map[string]int64    `json:",omitempty"` // cash on its way to the dollar vaults (moveInTick)
	Exch          *AboutResp          `json:",omitempty"` // the exchange's own name (wallet_exchanges.go)
	Cash          *int64              `json:",omitempty"` // the cash there, when it last answered
	Exchanges     []wExchRec          `json:",omitempty"` // the wallet at the other exchanges
	Picked        string              `json:",omitempty"` // the exchange the page shows
	AutoBest      bool                `json:",omitempty"` // pick the best price
}

// wExchRec is the wallet at another exchange than the first: what's in Wallet
// is about that exchange only (the coins and their keys are above it).
type wExchRec struct {
	Key, At string
	Wallet  wSave
}

// SaveTo makes the wallet save itself to path after every change.
func (w *Wallet) SaveTo(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file != path {
		w.lastSaved = nil // a new place gets the whole file, even if nothing changed
	}
	w.file = path
	w.save()
}

// Save writes the wallet's file if anything changed.
func (w *Wallet) Save() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.save()
}

// fileData is the wallet's file: easy to read, except in a browser, where
// there's little room.
func (w *Wallet) fileData() ([]byte, error) {
	if runtime.GOOS == "js" {
		return json.Marshal(w.record())
	}
	return json.MarshalIndent(w.record(), "", " ")
}

func (w *Wallet) save() {
	w = w.first() // one file for all the exchanges
	if w.file == "" {
		return
	}
	data, err := w.fileData()
	if err == nil && w.saveErr == "" && bytes.Equal(data, w.lastSaved) { // (after an error it writes again: that shows whether it's over)
		return
	}
	if b := w.backup; err == nil && b != nil && b.num != b.known.Load() {
		// Only together with another change: a copy sent isn't one itself.
		b.num = b.known.Load()
		data, err = w.fileData()
	}
	if err == nil {
		var out []byte
		if out, err = w.sealed(data); err == nil { // a password or a PIN (wallet_pin.go)
			err = writeFile(w.file, out)
		}
	}
	if err != nil {
		if msg := err.Error(); msg != w.saveErr {
			w.saveErr = msg
			fmt.Println("Couldn't save the wallet's data:", msg)
		}
		return
	}
	w.lastSaved, w.saveErr = data, ""
	w.backupSaved(data)
}

func (w *Wallet) record() wSave {
	s := wSave{Version: saveVersion, Account: w.Account, Name: w.Name, WT: w.WT, Chains: map[string]wChainRec{}, Orders: []wOrder{},
		PriceUnit: perDollar, History: w.hist, HistoryOld: w.histOld, Values: w.values, Alerts: w.alerts, AlertsDone: w.alertsDone,
		Favourites: w.favs, PaidByName: w.paid.on, Friends: w.friends, NotesGot: w.paid.got, NotesWait: w.paid.wait, Swap: w.swap, Asked: w.asked, Buys: w.buys, Regular: w.regular, IntoVaults: w.intoVault,
		Exch: w.exch.Load(), Cash: w.cashSeen, Picked: w.picked, AutoBest: w.autoBest}
	for _, o := range w.others {
		s.Exchanges = append(s.Exchanges, wExchRec{o.key, o.at, o.record()})
	}
	if w.tower != "" {
		s.Tower = &wTowerRec{w.tower, w.towerToken}
	}
	for _, m := range w.more {
		s.Towers = append(s.Towers, wTowerRec{m.URL, m.Token})
	}
	s.AcctKey = keyRec(w.acctKey)
	s.Server = w.server
	if w.backup != nil {
		s.Backup = w.backup.record()
	}
	for id, wc := range w.chains {
		if w.main != nil && wc.vault == nil && len(wc.old) == 0 {
			continue
		}
		cr := wChainRec{Tag: wc.c.tag()}
		if w.main == nil {
			recv := wc.hd.recv
			cr = wChainRec{Tag: wc.c.tag(), Key: keyRec(wc.key), Coins: utxoRecs(wc.coins), Seed: wc.hd.seed, Next: wc.hd.next, Recv: &recv, Shown: wc.hd.shown, Sent: wc.c.sentRecs()}
		}
		if v := wc.vault; v != nil {
			cr.Vault = v.record()
		}
		for _, v := range wc.old {
			cr.Old = append(cr.Old, v.record())
		}
		s.Chains[id] = cr
	}
	for id, we := range w.evm {
		er := &wEthRec{Key: keyRec(we.key), Contract: we.c.contract, PQContract: we.q.contract, OldContract: olderOf(we.c), OldPQ: olderOf(we.q), Ver: contractsVer, ExchAddr: we.exchAddr, Books: we.books}
		if w.main != nil {
			if we.exchAddr == "" {
				continue
			}
			er.Key = ""
		} else if isUSD(id) {
			er.Key = "" // Ethereum's
		} else {
			er.Sent = we.c.out.recs()
		}
		if v := we.vault; v != nil {
			er.Vault = &wEthVaultRec{v.key(), pqSideRecOf(v.pq), wEthStateRecs(v.states), v.openTx, v.exitTx, v.closeTx, v.closed,
				v.capPending, v.capSats, v.userLast, v.userPend, v.exchFault, v.Events, v.wait, v.capUnsure, "", v.settling, v.unproven, v.capFor, v.told}
		}
		if s.EVM == nil {
			s.EVM = map[string]*wEthRec{}
		}
		s.EVM[id] = er
	}
	// Chains that aren't running this time go back into the file as they were.
	for id, cr := range w.kept.Chains {
		if _, ok := s.Chains[id]; !ok {
			s.Chains[id] = cr
		}
	}
	for id, er := range w.kept.EVM {
		if _, ok := s.EVM[id]; !ok {
			if s.EVM == nil {
				s.EVM = map[string]*wEthRec{}
			}
			s.EVM[id] = er
		}
	}
	for _, o := range w.orders {
		s.Orders = append(s.Orders, *o)
	}
	sortBy(s.Orders, func(o wOrder) string { return fmt.Sprintf("%09d", o.ID) })
	return s
}

// Load reads a saved wallet. Call it after NewWallet and AttachEth, before
// using the wallet. It reports whether there was a file to load.
func (w *Wallet) Load(path string) (bool, error) {
	data, err := readSaved(path, w.seal)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var s wSave
	if err := json.Unmarshal(data, &s); err != nil {
		return false, fmt.Errorf("%s is damaged: %v", path, err)
	}
	if s.Version != saveVersion {
		return false, fmt.Errorf("%s was saved by a different version", path)
	}
	if s.PriceUnit == 0 { // saved when prices were whole dollars
		for i := range s.Orders {
			s.Orders[i].Price *= perDollar
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.loadFrom(path, s); err != nil {
		return false, err
	}
	for _, r := range s.Exchanges {
		a := AboutResp{}
		if r.Wallet.Exch != nil {
			a = *r.Wallet.Exch
		}
		o := w.addExchange(r.At, a)
		o.key = r.Key
		if err := o.loadFrom(path, r.Wallet); err != nil {
			return false, fmt.Errorf("at the exchange %s: %v", o.about().Name, err)
		}
	}
	return true, nil
}

// loadFrom fills in the wallet at one exchange. The coins, their keys and
// what isn't about one exchange are the first one's (w.mu held).
func (w *Wallet) loadFrom(path string, s wSave) error {
	first := w.main == nil
	w.Account, w.Name, w.WT = s.Account, s.Name, s.WT
	if s.Exch != nil {
		w.exch.Store(s.Exch)
	}
	w.cashSeen, w.picked, w.autoBest = s.Cash, s.Picked, s.AutoBest
	w.server = s.Server
	w.backup = s.Backup.load()
	if s.Tower != nil {
		w.tower, w.towerToken = s.Tower.URL, s.Tower.Token
	}
	w.more = nil
	for _, m := range s.Towers {
		w.more = append(w.more, &wMore{URL: m.URL, Token: m.Token})
	}
	if s.AcctKey != "" {
		k, err := s.AcctKey.key()
		if err != nil {
			return err
		}
		w.acctKey = k
	}
	if s.EVM == nil && s.Eth != nil {
		s.EVM = map[string]*wEthRec{"eth": s.Eth}
	}
	w.kept = wSave{Chains: map[string]wChainRec{}, EVM: map[string]*wEthRec{}}
	for id, cr := range s.Chains {
		if _, ok := w.chains[id]; !ok {
			w.kept.Chains[id] = cr
		}
	}
	for id, er := range s.EVM {
		if w.evm[id] == nil {
			w.kept.EVM[id] = er
		}
	}
	if first {
		notRunning(path, w.kept.Chains, w.kept.EVM)
	}
	for id, cr := range s.Chains {
		wc, ok := w.chains[id]
		if !ok {
			continue
		}
		if err := sameChain(path, id, cr.Tag, wc.c); err != nil {
			return err
		}
		if first {
			k, err := cr.Key.key()
			if err != nil {
				return err
			}
			recv := -1
			if cr.Recv != nil {
				recv = *cr.Recv
			}
			hd, err := newHDWallet(cr.Seed, cr.Next, recv, cr.Shown) // a file without a seed gets a new one
			if err != nil {
				return err
			}
			wc.key, wc.pay, wc.hd, wc.coins, wc.spent = k, walletScript(k), hd, utxoLoad(cr.Coins), nil
			if err := wc.c.sentLoad(cr.Sent); err != nil {
				return err
			}
			for _, tx := range wc.c.sent {
				wc.markSpent(tx)
			}
		}
		wc.vault, wc.old, wc.seek = nil, nil, seek{seeking: true}
		for _, vr := range append(cr.Old[:len(cr.Old):len(cr.Old)], cr.Vault) {
			if vr == nil {
				continue
			}
			v, err := vr.load()
			if err != nil {
				return fmt.Errorf("your %s vault: %v", id, err)
			}
			if vr == cr.Vault {
				wc.vault = v
			} else {
				wc.old = append(wc.old, v)
			}
		}
	}
	for chain, er := range s.EVM {
		we := w.evm[chain]
		if we == nil {
			continue
		}
		if er == nil {
			return fmt.Errorf("%s is damaged: its %s part is empty", path, evmName(chain))
		}
		if first && !isUSD(chain) { // (dollars use Ethereum's key: usdKeys below)
			k, err := er.Key.key()
			if err != nil {
				return err
			}
			we.key, we.addr = k, we.c.addrOf(k)
			we.c.sendsAs(we.addr)
			we.q.sendsAs(we.addr)
			we.c.sentLoad(er.Sent)
		}
		we.exchAddr, we.books, we.vault, we.seek = er.ExchAddr, er.Books, nil, seek{seeking: true}
		on := savedContracts(chain, er.Ver, er.Contract, er.PQContract, er.OldContract, er.OldPQ) // chain_evm_versions.go
		on.use(we.c, we.q)
		if vr := er.Vault; vr != nil {
			pq, id, ok := parseEthVault(chain, vr.ID)
			if pq {
				ok = ok && vr.PQ != nil
			}
			if ok && on.still(we.c, we.q, pq, id) {
				we.vault = &wEthVault{id: id, pq: vr.PQ.load(), states: ethStatesLoad(vr.States), openTx: vr.OpenTx, exitTx: vr.ExitTx, closeTx: vr.CloseTx,
					heldBase:   heldBase{exchFault: vr.ExchFault, offered: true, settling: vr.Settling, closed: vr.Closed, told: vr.Told, Events: vr.Events},
					capPending: vr.CapPending, capSats: vr.CapSats, capUnsure: vr.CapUnsure, capFor: vr.CapFor,
					userLast: vr.UserLast, userPend: vr.UserPend, wait: vr.Wait, unproven: vr.Unproven}
				if v := we.vault; v.capPending && v.capFor == 0 {
					v.capFor = len(v.states) // (saved before CapFor)
				}
				we.c.out.keep(readSent(vr.OpenRaw)) // (files saved before Sent)
				if vr.Wait != nil {
					vr.Wait.Note.late()
				}
			} else if ok {
				fmt.Printf("The %s contract changed (a restarted test node, or a new version of the contract), so your vault saved on the old one is left out.\n", evmName(chain))
			}
		}
	}
	w.usdKeys()
	w.swap, w.asked = s.Swap, s.Asked
	if w.swap != nil {
		w.swap.Late = true
	}
	w.orders = map[int]*wOrder{}
	for _, o := range s.Orders {
		o := o
		w.orders[o.ID] = &o
	}
	w.hist, w.histOld, w.values = s.History, s.HistoryOld, s.Values
	w.alerts, w.alertsDone = s.Alerts, s.AlertsDone
	w.paid.on, w.friends = s.PaidByName, s.Friends
	w.paid.got, w.paid.wait = s.NotesGot, s.NotesWait
	w.favs, w.buys, w.intoVault, w.regular = s.Favourites, s.Buys, s.IntoVaults, s.Regular
	if s.IntoVault > 0 && w.intoVault == nil {
		w.intoVault = map[string]int64{usdID: s.IntoVault}
	}
	if len(w.hist) == 0 {
		w.hist = oldTrades(s.Trades)
	}
	return nil
}

// notRunning says which saved chains aren't running this time. Their saved
// data stays in the file unchanged (see kept), ready for when they run again.
func notRunning[U, E any](path string, utxo map[string]U, evm map[string]E) {
	var names []string
	for id := range utxo {
		names = append(names, strings.ToUpper(id))
	}
	for id := range evm {
		names = append(names, evmName(id))
	}
	if len(names) == 0 {
		return
	}
	sort.Strings(names)
	fmt.Printf("Not running this time: %s. Their saved keys, coins and vaults stay in %s for when they run again.\n",
		strings.Join(names, ", "), filepath.Base(path))
}

// sortBy sorts a slice by a string key, so saved files keep a stable order.
func sortBy[T any](s []T, key func(T) string) {
	sort.Slice(s, func(i, j int) bool { return key(s[i]) < key(s[j]) })
}

// ------------------------------------------------------------------ chains

// minerRec is what a kept test chain needs besides the node's own data: the
// key its blocks are mined to, and the next coinbase the faucet may spend.
type minerRec struct {
	Key    keyHex
	NextCB int64
}

// loadMiner reads the kept chain's mining key, or saves a new one (e.dir set).
func (e *UTXOEngine) loadMiner() error {
	path := filepath.Join(e.dir, "miner.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return writeFile(path, e.minerJSON())
	}
	if err != nil {
		return err
	}
	var r minerRec
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("%s is damaged: %v", path, err)
	}
	k, err := r.Key.key()
	if err != nil {
		return err
	}
	e.miner, e.minerPk, e.nextCB = k, walletScript(k), r.NextCB
	return nil
}

func (e *UTXOEngine) minerJSON() []byte {
	b, _ := json.MarshalIndent(minerRec{keyRec(e.miner), e.nextCB}, "", " ")
	return b
}

// saveMiner records which coinbase the faucet spends next (kept chains only).
func (e *UTXOEngine) saveMiner() {
	if e.cfg.DataDir != "" {
		if err := writeFile(filepath.Join(e.dir, "miner.json"), e.minerJSON()); err != nil {
			fmt.Println("Couldn't save the test chain's faucet position:", err)
		}
	}
}

// sameChain refuses a saved file made on a different test chain (for example
// after the chains program was started with -fresh).
func sameChain(path, chain, saved string, c *chainConn) error {
	now := c.tag()
	switch {
	case saved == "" || now == "" || saved == now:
		return nil
	case saved == signetBlock1:
		return fmt.Errorf("%s was made on Bitcoin's signet (the public test networks), and the chains running now are the private test chains. "+
			"Start the chains with -network testnets to use it, or start this program with another -data folder", path)
	case now == signetBlock1:
		return fmt.Errorf("%s was made on the private test chains, and the chains running now are the public test networks. "+
			"Start the chains without -network to use it, or start this program with another -data folder", path)
	}
	return fmt.Errorf("%s was saved on a different %s test chain (the chains were started fresh). "+
		"Start this program with -fresh as well, or start the chains without -fresh", path, strings.ToUpper(chain))
}

// ------------------------------------------------------------------ which network

// The exchange, wallets and watchtower keep their files for the public test
// networks (chains run with -network signet or testnets) in a folder of their
// own, so switching between those and the private test chains doesn't mix
// them up. The chains program has its own folders already (chains, chains-signet).
const publicFolder = "testnets"

// signetBlock1 is the hash of block 1 on Bitcoin's signet: the Bitcoin tag
// (chainConn.tag) of a file made on the public test networks.
const signetBlock1 = "00000086d6b2636cb2a392d45edc4ec544a10024d30141c9adf4bfd9de533b53"

// onPublic says whether the chains program runs the public test networks.
func onPublic(cfgs map[string]UTXOConfig, eps map[string]*EthEndpoint) bool {
	for _, c := range cfgs {
		if c.Network == "signet" {
			return true
		}
	}
	for _, ep := range eps {
		if ep != nil && ep.Public {
			return true
		}
	}
	return false
}

// netFile is where a program keeps its file: in data for the private test
// chains, in data\testnets for the public test networks. A file made on the
// public test networks before they had their own folder is still in data
// itself: it is moved to data\testnets first (moved, never deleted), unless
// there is a file there already.
func netFile(data, name string, public bool) string {
	old, to := filepath.Join(data, name), filepath.Join(data, publicFolder, name)
	if madeOnPublic(old) {
		if _, err := os.Stat(to); err != nil {
			if err := os.MkdirAll(filepath.Dir(to), 0o700); err == nil && os.Rename(old, to) == nil {
				if _, err := os.Stat(changesFile(old)); err == nil {
					if err := os.Rename(changesFile(old), changesFile(to)); err != nil {
						fmt.Println("Couldn't move", changesFile(old), "with it:", err)
					}
				}
				if public {
					fmt.Println("Moved", old, "to", to, "(files for the public test networks now have a folder of their own).")
				} else {
					fmt.Println(old, "was made on the public test networks, so it was moved to", to,
						"(it's used again when the chains run with -network testnets). A new one starts for the private test chains.")
				}
			}
		}
	}
	if public {
		return to
	}
	return old
}

// madeOnPublic: was the file at path made on Bitcoin's signet? (A file with
// a password can't be read here: it stays where it is.)
func madeOnPublic(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var f struct {
		Chains map[string]struct{ Tag string }
	}
	return json.Unmarshal(data, &f) == nil && f.Chains["btc"].Tag == signetBlock1
}

// The chains program remembers the CastleVault contract it deployed, with a
// hash of the compiled code, and only reuses it for the same code.
type contractRec struct {
	Contract, Code string
	PQ, PQCode     string `json:",omitempty"` // CastleVaultPQ (chain_evm_quantum.go)
	USD, USDCode   string `json:",omitempty"` // CastleVaultUSD (chain_evm_dollars.go)
	Old, OldPQ     string `json:",omitempty"` // the versions before the first two (chain_evm_versions.go)
}

func codeHash() string { return binHash(castleVaultBin) }

func binHash(bin string) string {
	return hex.EncodeToString(hash32([]byte(strings.TrimSpace(bin))))[:16]
}

func readContractRec(path string) contractRec {
	var r contractRec
	if data, err := os.ReadFile(path); err == nil {
		json.Unmarshal(data, &r)
	}
	return r
}

func keptContract(path string) string {
	if r := readContractRec(path); r.Code == codeHash() {
		return r.Contract
	}
	return ""
}

func keptPQContract(path string) string {
	if r := readContractRec(path); r.PQCode == binHash(castleVaultPQBin) {
		return r.PQ
	}
	return ""
}

func keptUSDContract(path string) string {
	if r := readContractRec(path); r.USDCode == binHash(castleVaultUSDBin) {
		return r.USD
	}
	return ""
}

// saveContract remembers the contracts' addresses (all but the first may be "").
func saveContract(path string, at evmContracts) error {
	r := contractRec{Contract: at.Main, Code: codeHash(), Old: at.Old, OldPQ: at.OldPQ}
	if at.PQ != "" {
		r.PQ, r.PQCode = at.PQ, binHash(castleVaultPQBin)
	}
	if at.USD != "" {
		r.USD, r.USDCode = at.USD, binHash(castleVaultUSDBin)
	}
	b, _ := json.MarshalIndent(r, "", " ")
	return writeFile(path, b)
}

// ------------------------------------------------------------------ program start

// startFile loads a program's saved file (after moving it aside for -fresh).
// It stops the program with a plain message if the file can't be used.
func startFile(path string, fresh bool, load func(string) (bool, error)) bool {
	if fresh {
		if old, err := setAside(path); err != nil {
			fmt.Println("Couldn't move the old file aside:", err)
			os.Exit(1)
		} else if old != "" {
			fmt.Println("Started fresh. The old file is now", old)
		}
	}
	loaded, err := load(path)
	if err != nil {
		fmt.Println("Couldn't load the saved data:", err)
		os.Exit(1)
	}
	if loaded {
		fmt.Println("Carrying on from", path)
	}
	return loaded
}

func validName(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return len(s) <= 32
}

func walletFile(name string) string {
	if name == "" {
		return "wallet.json"
	}
	return "wallet-" + strings.ToLower(name) + ".json"
}

// keepChain makes a test chain last between runs: it lives in dir, on a fixed
// RPC port. (btcd and ltcd wipe a regtest chain every time they start, so
// the engine saves each block it mines and feeds them back in on the next
// start; see replayBlocks.)
func keepChain(cfg *UTXOConfig, dir string, port int) {
	cfg.DataDir, cfg.RPCPort = dir, port
}

// keepBlocks appends every block mined since the last call to blocks.txt
// (kept chains only), one block per line as hex.
func (e *UTXOEngine) keepBlocks() error {
	if e.cfg.DataDir == "" || e.signet() {
		return nil
	}
	tip, err := e.rpc.GetBlockCount()
	if err != nil || tip <= e.kept {
		return err
	}
	f, err := os.OpenFile(filepath.Join(e.dir, "blocks.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	for h := e.kept + 1; h <= tip; h++ {
		hash, err := e.rpc.GetBlockHash(h)
		if err != nil {
			return err
		}
		// Raw block as hex: btcd wants verbosity 0, older nodes the word false.
		raw, err := e.rpc.RawRequest("getblock", []json.RawMessage{jsonStr(hash.String()), json.RawMessage("0")})
		if err != nil {
			raw, err = e.rpc.RawRequest("getblock", []json.RawMessage{jsonStr(hash.String()), json.RawMessage("false")})
		}
		if err != nil {
			return err
		}
		var hexBlock string
		if err := json.Unmarshal(raw, &hexBlock); err != nil {
			return err
		}
		if _, err := f.WriteString(hexBlock + "\n"); err != nil {
			return err
		}
		e.kept = h
	}
	return nil
}

// replayBlocks feeds the kept blocks back into the node, which starts every
// run with an empty regtest chain. The node checks each block again.
func (e *UTXOEngine) replayBlocks() error {
	data, err := os.ReadFile(filepath.Join(e.dir, "blocks.txt"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.Fields(string(data))
	for i, b := range lines {
		if i%50 == 0 {
			e.mu.Lock()
			e.progress = fmt.Sprintf("Loading the kept test chain… block %d of %d", i, len(lines))
			e.mu.Unlock()
		}
		raw, err := e.rpc.RawRequest("submitblock", []json.RawMessage{jsonStr(b)})
		if err != nil {
			return fmt.Errorf("the kept %s chain didn't load at block %d: %v", e.cfg.Info.Name, i+1, err)
		}
		if s := strings.Trim(string(raw), `"`); s != "null" && s != "" {
			return fmt.Errorf("the kept %s chain didn't load at block %d: %s", e.cfg.Info.Name, i+1, s)
		}
	}
	e.kept = int64(len(lines))
	return nil
}

func jsonStr(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// oldPrices turns a file saved when prices were whole dollars into prices in
// millionths of a dollar (base_price.go).
func (s *xSave) oldPrices() {
	for id, cr := range s.Chains {
		cr.Price *= perDollar
		s.Chains[id] = cr
	}
	for _, er := range s.EVM {
		if er != nil {
			er.Price *= perDollar
		}
	}
	if s.Eth != nil && s.EVM == nil {
		s.Eth.Price *= perDollar
	}
	for c, br := range s.Books {
		for i := range br.Orders {
			br.Orders[i].Price *= perDollar
		}
		for i := range br.Legs {
			br.Legs[i].Price *= perDollar
		}
		for i := range br.Trades {
			br.Trades[i].Price *= perDollar
		}
		s.Books[c] = br
	}
	s.PriceUnit = perDollar
}
