package wallet

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/store"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/wire"
)

// wSaveVault is SaveVault for the wallet's own file. A browser has room for
// about 5 MB in all, so the signatures on older states stay out: publishing a
// revoked state only loses coins, and punishing the exchange for one takes its
// secret, not these.
func wSaveVault(v *WVault) rules.VaultRec {
	r := rules.SaveVault(v.Def, v.Gens, v.States)
	for i := 0; i < len(r.States)-4; i++ {
		if s := &r.States[i]; s.Revoked {
			s.UserSigE, s.ExchSigU = nil, nil
		}
	}
	return r
}

type wVaultRec struct {
	ID             string
	Key            basics.KeyHex
	Vault          rules.VaultRec
	Fund           string
	SpliceTx       string
	SpliceFinished bool
	ExchFault      string
	ExitSent       bool
	Taken          int `json:",omitempty"` // the last state it took over from the exchange, plus 1 (wallet/catchup.go)
	SettleTx       string
	CloseTx        string
	Published      int
	PublishedBy    string
	Closed         string
	SweepKind      string
	Events         []string
	Next           []byte       `json:",omitempty"` // unfinished steps (wallet/finish.go)
	Wait           *TradeNote   `json:",omitempty"`
	Splices        []wSpliceRec `json:",omitempty"`
	Settling       bool         `json:",omitempty"`
	Told           string       `json:",omitempty"` // wallet/lookout.go
}

func (v *WVault) record() *wVaultRec {
	return &wVaultRec{ID: v.ID, Key: basics.KeyRec(v.Key), Vault: wSaveVault(v), Fund: nodes.TxRec(v.Fund),
		SpliceTx: nodes.TxRec(v.SpliceTx), SpliceFinished: v.SpliceFinished, ExchFault: v.ExchFault, ExitSent: v.ExitSent,
		SettleTx: nodes.TxRec(v.SettleTx), CloseTx: nodes.TxRec(v.CloseTx), Published: rules.StateIndex(v.States, v.Published),
		PublishedBy: v.PublishedBy, Closed: v.Closed, SweepKind: v.SweepKind, Events: v.Events,
		Next: v.Next, Wait: v.Wait, Splices: spliceRecs(v.Splices), Taken: v.taken, Settling: v.Settling, Told: v.told}
}

func (vr *wVaultRec) load() (*WVault, error) {
	vk, err := vr.Key.Key()
	if err != nil {
		return nil, err
	}
	def, gens, states, err := vr.Vault.Load()
	if err != nil {
		return nil, err
	}
	if len(gens) == 0 || len(states) == 0 {
		return nil, errors.New("its saved states are missing")
	}
	v := &WVault{ID: vr.ID, Key: vk, Def: def, Gens: gens, States: states, SpliceFinished: vr.SpliceFinished,
		heldBase: heldBase{Looks: Looks{taken: vr.Taken, copied: len(vr.Next) > 0}, ExchFault: vr.ExchFault, Offered: len(vr.Next) > 0,
			Settling: vr.Settling, Closed: vr.Closed, told: vr.Told, Events: vr.Events},
		ExitSent: vr.ExitSent, Published: rules.StateAt(states, vr.Published), PublishedBy: vr.PublishedBy, SweepKind: vr.SweepKind,
		Next: vr.Next, towerOffer: len(vr.Next) > 0, towerHigh: len(vr.Next) > 0, Wait: vr.Wait.late()}
	if err := v.loadSplices(vr.Splices); err != nil {
		return nil, err
	}
	for _, p := range []struct {
		s  string
		tx **wire.MsgTx
	}{{vr.Fund, &v.Fund}, {vr.SpliceTx, &v.SpliceTx}, {vr.SettleTx, &v.SettleTx}, {vr.CloseTx, &v.CloseTx}} {
		if *p.tx, err = nodes.TxLoad(p.s); err != nil {
			return nil, err
		}
	}
	return v, nil
}

type wChainRec struct {
	Tag   string
	Key   basics.KeyHex
	Coins []nodes.UTXORec
	Vault *wVaultRec
	// new addresses, one per use (nodes/addresses.go); files saved before have none
	Seed  []byte       `json:",omitempty"`
	Next  uint32       `json:",omitempty"`
	Recv  *int         `json:",omitempty"`
	Shown []uint32     `json:",omitempty"`
	Sent  []string     `json:",omitempty"` // transactions not in a block yet (nodes/btc_again.go)
	Old   []*wVaultRec `json:",omitempty"` // earlier vaults (wallet/btc_earlier.go)
}

type wEthVaultRec struct {
	ID              string           // "q" and the number for a quantum-resistant vault
	PQ              *rules.PQSideRec `json:",omitempty"`
	States          []talk.EthStateRec
	OpenTx, ExitTx  string
	CloseTx, Closed string
	CapPending      bool
	CapSats         int64
	UserLast        int
	UserPend        string
	ExchFault       string
	Events          []string
	Wait            *EthWait `json:",omitempty"` // unfinished steps (wallet/finish.go)
	CapUnsure       bool     `json:",omitempty"`
	OpenRaw         string   `json:",omitempty"` // read from older files: the deposit as it was signed (now in Sent)
	Settling        bool     `json:",omitempty"`
	Unproven        bool     `json:",omitempty"` // some older states came from the exchange, unchecked
	CapFor          int      `json:",omitempty"` // the state that CapSats was asked for with (0: a file from before this was kept)
	Told            string   `json:",omitempty"` // wallet/lookout.go
}

type wEthRec struct {
	Key         basics.KeyHex
	Contract    string
	PQContract  string `json:",omitempty"`
	OldContract string `json:",omitempty"` // nodes/evm_versions.go
	OldPQ       string `json:",omitempty"`
	Ver         int    `json:",omitempty"`
	ExchAddr    string
	Vault       *wEthVaultRec
	Sent        []string `json:",omitempty"` // transactions not in a block yet (nodes/evm_again.go)
	Books       int64    `json:",omitempty"` // the last quantum-resistant vault's number (bookNumber)
}

type WSave struct {
	Version       int
	Account, Name string
	WT            bool
	Chains        map[string]wChainRec
	EVM           map[string]*wEthRec // eth, pol, base, bnb, avax
	Eth           *wEthRec            // files saved before the other EVM chains: Ethereum only
	Orders        []wOrder
	Swap          *wSwap              `json:",omitempty"` // unfinished steps (wallet/finish.go)
	Asked         []wAsked            `json:",omitempty"`
	Tower         *wTowerRec          `json:",omitempty"` // a separate watchtower in use (watchtower/watchtower.go)
	Towers        []wTowerRec         `json:",omitempty"` // and others beside it (wallet/watchers.go)
	AcctKey       basics.KeyHex       `json:",omitempty"` // signs requests to the exchange (exchange/shared.go)
	Server        string              `json:",omitempty"` // a shared server it uses (-server, wallet/server.go)
	Backup        *WBackupRec         `json:",omitempty"` // an encrypted backup on the watchtower (wallet/backup.go)
	PriceUnit     int64               `json:",omitempty"` // PerDollar; 0 = saved when prices were whole dollars
	Trades        []talk.WTrade       `json:",omitempty"` // read only: older files kept the last trades for the chart here; now in History
	History       []HEntry            `json:",omitempty"` // wallet/history.go
	HistoryOld    map[string]hTotal   `json:",omitempty"`
	Values        []hValue            `json:",omitempty"`
	Alerts        []WAlert            `json:",omitempty"` // price alerts (wallet/alerts.go)
	AlertsDone    []wAlertDone        `json:",omitempty"`
	Favourites    []string            `json:",omitempty"` // favourite coins in Markets (wallet/chart_markets.go)
	PaidByName    bool                `json:",omitempty"` // friends can pay it by username (wallet/friends.go)
	Friends       map[string]*wFriend `json:",omitempty"` // who it paid by username
	NotesGot      int64               `json:",omitempty"` // the last note about a payment (wallet/requests.go)
	NotesWait     []talk.PayNote      `json:",omitempty"`
	Buys          map[string]*WBuy    `json:",omitempty"` // one-step buys (wallet/buy.go)
	Regular       []*WRegular         `json:",omitempty"` // wallet/regular.go
	IntoVault     int64               `json:",omitempty"` // older files: IntoVaults on Ethereum
	IntoVaults    map[string]int64    `json:",omitempty"` // cash on its way to the dollar vaults (moveInTick)
	Exch          *talk.AboutResp     `json:",omitempty"` // the exchange's own name (wallet/exchanges.go)
	Cash          *int64              `json:",omitempty"` // the cash there, when it last answered
	Exchanges     []wExchRec          `json:",omitempty"` // the wallet at the other exchanges
	Picked        string              `json:",omitempty"` // the exchange the page shows
	AutoBest      bool                `json:",omitempty"` // pick the best price
}

// wExchRec is the wallet at another exchange than the first: what's in Wallet
// is about that exchange only (the coins and their keys are above it).
type wExchRec struct {
	Key, At string
	Wallet  WSave
}

// SaveTo makes the wallet save itself to path after every change.
func (w *Wallet) SaveTo(path string) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if w.File != path {
		w.LastSaved = nil // a new place gets the whole file, even if nothing changed
	}
	w.File = path
	w.Keep()
}

// Save writes the wallet's file if anything changed.
func (w *Wallet) Save() {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	w.Keep()
}

// FileData is the wallet's file: easy to read, except in a browser, where
// there's little room.
func (w *Wallet) FileData() ([]byte, error) {
	if runtime.GOOS == "js" {
		return json.Marshal(w.Record())
	}
	return json.MarshalIndent(w.Record(), "", " ")
}

func (w *Wallet) Keep() {
	w = w.First() // one file for all the exchanges
	if w.File == "" {
		return
	}
	data, err := w.FileData()
	if err == nil && w.SaveErr == "" && bytes.Equal(data, w.LastSaved) { // (after an error it writes again: that shows whether it's over)
		return
	}
	if b := w.KeptCopy; err == nil && b != nil && b.num != b.known.Load() {
		// Only together with another change: a copy sent isn't one itself.
		b.num = b.known.Load()
		data, err = w.FileData()
	}
	if err == nil {
		var out []byte
		if out, err = w.sealed(data); err == nil { // a password or a PIN (wallet/pin.go)
			err = store.WriteFile(w.File, out)
		}
	}
	if err != nil {
		if msg := err.Error(); msg != w.SaveErr {
			w.SaveErr = msg
			fmt.Println("Couldn't save the wallet's data:", msg)
		}
		return
	}
	w.LastSaved, w.SaveErr = data, ""
	w.backupSaved(data)
}

func (w *Wallet) Record() WSave {
	s := WSave{Version: store.SaveVersion, Account: w.Account, Name: w.Name, WT: w.WT, Chains: map[string]wChainRec{}, Orders: []wOrder{},
		PriceUnit: basics.PerDollar, History: w.Hist, HistoryOld: w.histOld, Values: w.Values, Alerts: w.alerts, AlertsDone: w.alertsDone,
		Favourites: w.Favs, PaidByName: w.Paid.On, Friends: w.friends, NotesGot: w.Paid.Got, NotesWait: w.Paid.Wait, Swap: w.SwapOpen, Asked: w.Asked, Buys: w.Buys, Regular: w.Regular, IntoVaults: w.IntoVault,
		Exch: w.exch.Load(), Cash: w.cashSeen, Picked: w.Picked, AutoBest: w.AutoBest}
	for _, o := range w.others {
		s.Exchanges = append(s.Exchanges, wExchRec{o.Key, o.at, o.Record()})
	}
	if w.Tower != "" {
		s.Tower = &wTowerRec{w.Tower, w.TowerToken}
	}
	for _, m := range w.More {
		s.Towers = append(s.Towers, wTowerRec{m.URL, m.Token})
	}
	s.AcctKey = basics.KeyRec(w.AcctKey)
	s.Server = w.Server
	if w.KeptCopy != nil {
		s.Backup = w.KeptCopy.Record()
	}
	for id, wc := range w.Chains {
		if w.main != nil && wc.Vault == nil && len(wc.Old) == 0 {
			continue
		}
		cr := wChainRec{Tag: wc.C.Tag()}
		if w.main == nil {
			recv := wc.HD.Recv
			cr = wChainRec{Tag: wc.C.Tag(), Key: basics.KeyRec(wc.Key), Coins: nodes.UTXORecs(wc.Coins), Seed: wc.HD.Seed, Next: wc.HD.Next, Recv: &recv, Shown: wc.HD.Shown, Sent: wc.C.SentRecs()}
		}
		if v := wc.Vault; v != nil {
			cr.Vault = v.record()
		}
		for _, v := range wc.Old {
			cr.Old = append(cr.Old, v.record())
		}
		s.Chains[id] = cr
	}
	for id, we := range w.EVM {
		er := &wEthRec{Key: basics.KeyRec(we.Key), Contract: we.C.Contract, PQContract: we.Q.Contract, OldContract: nodes.OlderOf(we.C), OldPQ: nodes.OlderOf(we.Q), Ver: nodes.ContractsVer, ExchAddr: we.exchAddr, Books: we.books}
		if w.main != nil {
			if we.exchAddr == "" {
				continue
			}
			er.Key = ""
		} else if basics.IsUSD(id) {
			er.Key = "" // Ethereum's
		} else {
			er.Sent = we.C.Out.Recs()
		}
		if v := we.Vault; v != nil {
			er.Vault = &wEthVaultRec{v.Key(), rules.PQSideRecOf(v.PQ), rules.WEthStateRecs(v.States), v.OpenTx, v.ExitTx, v.CloseTx, v.Closed,
				v.CapPending, v.CapSats, v.UserLast, v.UserPend, v.ExchFault, v.Events, v.Wait, v.CapUnsure, "", v.Settling, v.unproven, v.CapFor, v.told}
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
	for _, o := range w.Placed {
		s.Orders = append(s.Orders, *o)
	}
	basics.SortBy(s.Orders, func(o wOrder) string { return fmt.Sprintf("%09d", o.ID) })
	return s
}

// Load reads a saved wallet. Call it after NewWallet and AttachEth, before
// using the wallet. It reports whether there was a file to load.
func (w *Wallet) Load(path string) (bool, error) {
	data, err := store.ReadSaved(path, w.Seal)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var s WSave
	if err := json.Unmarshal(data, &s); err != nil {
		return false, fmt.Errorf("%s is damaged: %v", path, err)
	}
	if s.Version != store.SaveVersion {
		return false, fmt.Errorf("%s was saved by a different version", path)
	}
	if s.PriceUnit == 0 { // saved when prices were whole dollars
		for i := range s.Orders {
			s.Orders[i].Price *= basics.PerDollar
		}
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if err := w.loadFrom(path, s); err != nil {
		return false, err
	}
	for _, r := range s.Exchanges {
		a := talk.AboutResp{}
		if r.Wallet.Exch != nil {
			a = *r.Wallet.Exch
		}
		o := w.addExchange(r.At, a)
		o.Key = r.Key
		if err := o.loadFrom(path, r.Wallet); err != nil {
			return false, fmt.Errorf("at the exchange %s: %v", o.About().Name, err)
		}
	}
	return true, nil
}

// loadFrom fills in the wallet at one exchange. The coins, their keys and
// what isn't about one exchange are the first one's (w.mu held).
func (w *Wallet) loadFrom(path string, s WSave) error {
	first := w.main == nil
	w.Account, w.Name, w.WT = s.Account, s.Name, s.WT
	if s.Exch != nil {
		w.exch.Store(s.Exch)
	}
	w.cashSeen, w.Picked, w.AutoBest = s.Cash, s.Picked, s.AutoBest
	w.Server = s.Server
	w.KeptCopy = s.Backup.load()
	if s.Tower != nil {
		w.Tower, w.TowerToken = s.Tower.URL, s.Tower.Token
	}
	w.More = nil
	for _, m := range s.Towers {
		w.More = append(w.More, &wMore{URL: m.URL, Token: m.Token})
	}
	if s.AcctKey != "" {
		k, err := s.AcctKey.Key()
		if err != nil {
			return err
		}
		w.AcctKey = k
	}
	if s.EVM == nil && s.Eth != nil {
		s.EVM = map[string]*wEthRec{"eth": s.Eth}
	}
	w.kept = WSave{Chains: map[string]wChainRec{}, EVM: map[string]*wEthRec{}}
	for id, cr := range s.Chains {
		if _, ok := w.Chains[id]; !ok {
			w.kept.Chains[id] = cr
		}
	}
	for id, er := range s.EVM {
		if w.EVM[id] == nil {
			w.kept.EVM[id] = er
		}
	}
	if first {
		nodes.NotRunning(path, w.kept.Chains, w.kept.EVM)
	}
	for id, cr := range s.Chains {
		wc, ok := w.Chains[id]
		if !ok {
			continue
		}
		if err := nodes.SameChain(path, id, cr.Tag, wc.C); err != nil {
			return err
		}
		if first {
			k, err := cr.Key.Key()
			if err != nil {
				return err
			}
			recv := -1
			if cr.Recv != nil {
				recv = *cr.Recv
			}
			hd, err := nodes.NewHDWallet(cr.Seed, cr.Next, recv, cr.Shown) // a file without a seed gets a new one
			if err != nil {
				return err
			}
			wc.Key, wc.Pay, wc.HD, wc.Coins, wc.Spent = k, rules.WalletScript(k), hd, nodes.UTXOLoad(cr.Coins), nil
			if err := wc.C.SentLoad(cr.Sent); err != nil {
				return err
			}
			for _, tx := range wc.C.Sent {
				wc.MarkSpent(tx)
			}
		}
		wc.Vault, wc.Old, wc.Seek = nil, nil, Seek{Seeking: true}
		for _, vr := range append(cr.Old[:len(cr.Old):len(cr.Old)], cr.Vault) {
			if vr == nil {
				continue
			}
			v, err := vr.load()
			if err != nil {
				return fmt.Errorf("your %s vault: %v", id, err)
			}
			if vr == cr.Vault {
				wc.Vault = v
			} else {
				wc.Old = append(wc.Old, v)
			}
		}
	}
	for chain, er := range s.EVM {
		we := w.EVM[chain]
		if we == nil {
			continue
		}
		if er == nil {
			return fmt.Errorf("%s is damaged: its %s part is empty", path, nodes.EVMName(chain))
		}
		if first && !basics.IsUSD(chain) { // (dollars use Ethereum's key: usdKeys below)
			k, err := er.Key.Key()
			if err != nil {
				return err
			}
			we.Key, we.Addr = k, we.C.AddrOf(k)
			we.C.SendsAs(we.Addr)
			we.Q.SendsAs(we.Addr)
			we.C.SentLoad(er.Sent)
		}
		we.exchAddr, we.books, we.Vault, we.Seek = er.ExchAddr, er.Books, nil, Seek{Seeking: true}
		on := nodes.SavedContracts(chain, er.Ver, er.Contract, er.PQContract, er.OldContract, er.OldPQ) // nodes/evm_versions.go
		on.Use(we.C, we.Q)
		if vr := er.Vault; vr != nil {
			pq, id, ok := rules.ParseEthVault(chain, vr.ID)
			if pq {
				ok = ok && vr.PQ != nil
			}
			if ok && on.Still(we.C, we.Q, pq, id) {
				we.Vault = &WEthVault{ID: id, PQ: vr.PQ.Load(), States: rules.EthStatesLoad(vr.States), OpenTx: vr.OpenTx, ExitTx: vr.ExitTx, CloseTx: vr.CloseTx,
					heldBase:   heldBase{ExchFault: vr.ExchFault, Offered: true, Settling: vr.Settling, Closed: vr.Closed, told: vr.Told, Events: vr.Events},
					CapPending: vr.CapPending, CapSats: vr.CapSats, CapUnsure: vr.CapUnsure, CapFor: vr.CapFor,
					UserLast: vr.UserLast, UserPend: vr.UserPend, Wait: vr.Wait, unproven: vr.Unproven}
				if v := we.Vault; v.CapPending && v.CapFor == 0 {
					v.CapFor = len(v.States) // (saved before CapFor)
				}
				we.C.Out.Keep(nodes.ReadSent(vr.OpenRaw)) // (files saved before Sent)
				if vr.Wait != nil {
					vr.Wait.Note.late()
				}
			} else if ok {
				fmt.Printf("The %s contract changed (a restarted test node, or a new version of the contract), so your vault saved on the old one is left out.\n", nodes.EVMName(chain))
			}
		}
	}
	w.usdKeys()
	w.SwapOpen, w.Asked = s.Swap, s.Asked
	if w.SwapOpen != nil {
		w.SwapOpen.Late = true
	}
	w.Placed = map[int]*wOrder{}
	for _, o := range s.Orders {
		o := o
		w.Placed[o.ID] = &o
	}
	w.Hist, w.histOld, w.Values = s.History, s.HistoryOld, s.Values
	w.alerts, w.alertsDone = s.Alerts, s.AlertsDone
	w.Paid.On, w.friends = s.PaidByName, s.Friends
	w.Paid.Got, w.Paid.Wait = s.NotesGot, s.NotesWait
	w.Favs, w.Buys, w.IntoVault, w.Regular = s.Favourites, s.Buys, s.IntoVaults, s.Regular
	if s.IntoVault > 0 && w.IntoVault == nil {
		w.IntoVault = map[string]int64{basics.USDID: s.IntoVault}
	}
	if len(w.Hist) == 0 {
		w.Hist = oldTrades(s.Trades)
	}
	return nil
}
