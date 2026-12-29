package main

// More than one watchtower (separate programs + browser extension).
//
// A wallet's main watchtower (watchtower.go) is told every new balance before
// the old one is given up, so each Bitcoin or Litecoin trade waits for it. It
// can publish the user's newest balance for them. If it's switched off, or its
// operator and the exchange's are the same, that isn't much of a watch. So a
// wallet can have up to moreMost others beside it, anyone's: a friend's, or
// one's own on another computer.
//
// Those only get what can do no harm, however late or old it is (harmless):
//
//   - Bitcoin and Litecoin: the penalty sweeps, which take the exchange's share
//     if it publishes an old balance. They pay only the user, and stay right
//     for ever. Not the user's newest balance: a watchtower that missed the
//     next trade could publish it, and the exchange would take the user's
//     share. Publishing that is left to the wallet and its main watchtower.
//   - The EVM chains and Solana: the newest balance both sides signed. The
//     contract takes only a newer one than it has, so an old one does nothing.
//
// So a trade never waits for them, and one that can't be reached is told later.
// They see the vaults and their amounts, as the main one does, but no key.
//
// Test networks only. Not audited.

import (
	http "castlekeep-console/nethttp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const moreMost = 4

var moreEvery = time.Minute // how often they're asked how they are, and tried again

// wMore is one of a wallet's other watchtowers.
type wMore struct {
	URL, Token string
	here       asker // in this program (tests)
	sent, err  string
	stat       *TowerStatus
	at         time.Time
	busy       bool // it's being asked now
}

// harmless is towerUpdate without what a later trade makes wrong (w.mu held).
func (w *Wallet) harmless(token string) TowerUpdate {
	u := w.towerUpdate()
	u.Token = token
	for _, v := range u.UTXO {
		v.Gens = nil
	}
	return u
}

// moreTick tells the other watchtowers what's new, without waiting for them.
// (w.mu held.)
func (w *Wallet) moreTick(now time.Time) {
	for _, m := range w.more {
		if run := w.moreAsk(m, now, false); run != nil {
			go run()
		}
	}
}

// moreAsk is what's to be asked of m now, if anything. The answer needs w.mu,
// so it can't be waited for with it held.
func (w *Wallet) moreAsk(m *wMore, now time.Time, must bool) func() {
	fp := w.towerPrint()
	if m.busy || fp == "" && m.stat == nil && w.main != nil && !must {
		return nil
	}
	fresh := fp != m.sent && m.err == ""
	if !must && now.Sub(m.at) < moreEvery && !(fresh && now.Sub(m.at) >= moreEvery/20) {
		return nil
	}
	path, req := "/v1/tower/update", any(nil)
	if fp == m.sent && m.err == "" && m.stat != nil {
		path, req = "/v1/tower/status", TowerAuth{w.Account, m.Token}
	} else {
		req = w.harmless(m.Token)
	}
	m.busy = true
	return func() {
		var st TowerStatus
		var client asker = towerClient
		if m.here != nil {
			client = m.here
		}
		err := callAs("the watchtower", client, m.URL, path, req, &st)
		w.mu.Lock()
		defer w.mu.Unlock()
		m.busy, m.at = false, time.Now()
		if err != nil {
			m.err = err.Error() // the next one is a whole update again
			return
		}
		m.sent, m.stat, m.err = fp, &st, ""
	}
}

// AddWatcher gives the wallet one more watchtower. at is its address, or a
// Castlekeep server's (its watchtower is under /tower).
func (w *Wallet) AddWatcher(at string) error {
	at = cleanServer(at)
	u, err := url.Parse(at)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return userErr("That isn't a web address. A watchtower's looks like castlekeep.example.com or http://127.0.0.1:9400.")
	}
	if u.Scheme != "https" && !thisComputer(u.Host) {
		return userErr("A watchtower on another computer needs an address that starts with https://. Others could read what's sent to it otherwise.")
	}
	at = u.Scheme + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(at, "/tower") && towerAnswers(at+"/tower") {
		at += "/tower"
	} else if !towerAnswers(at) {
		return userErr("No watchtower answers at %s.", at)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.addWatcher(at, nil)
}

// Watchers are the addresses of the watchtowers beside the main one.
func (w *Wallet) Watchers() (at []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range w.first().more {
		at = append(at, m.URL)
	}
	return
}

func (w *Wallet) watchedBy(at string) bool {
	at = cleanServer(at)
	for _, u := range append(w.Watchers(), w.TowerURL()) {
		if u == at || u == at+"/tower" {
			return true
		}
	}
	return false
}

func (w *Wallet) addWatcher(at string, here asker) error {
	f := w.first()
	if f.tower == at {
		return userErr("That's your main watchtower already.")
	}
	for _, m := range f.more {
		if m.URL == at {
			return userErr("That one watches for you already.")
		}
	}
	if len(f.more) >= moreMost {
		return userErr("A wallet can have %d watchtowers besides its main one. Remove one first.", moreMost)
	}
	for _, e := range w.allHeld() { // at each exchange it's a wallet of its own to a watchtower
		e.more = append(e.more, &wMore{URL: at, Token: newTowerToken(), here: here})
	}
	w.save()
	return nil
}

func newTowerToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// RemoveWatcher stops using one, and asks it to forget the wallet. If it can't
// be reached it keeps what it has, which does no harm.
func (w *Wallet) RemoveWatcher(at string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	found := false
	for _, e := range w.allHeld() {
		for i, m := range e.more {
			if m.URL != at {
				continue
			}
			found = true
			e.more = append(e.more[:i:i], e.more[i+1:]...)
			var client asker = towerClient
			if m.here != nil {
				client = m.here
			}
			go callAs("the watchtower", client, m.URL, "/v1/tower/forget", TowerAuth{e.Account, m.Token}, nil)
			break
		}
	}
	if !found {
		return userErr("That watchtower isn't on your list.")
	}
	w.save()
	return nil
}

// ------------------------------------------------------------------ the page

// WatcherView is one watchtower in Settings.
type WatcherView struct {
	URL       string
	Main      bool
	OK        bool
	Vaults    int
	Ready     int // what it holds ready to send
	LastCheck int64
	Note      string   `json:",omitempty"` // what's wrong
	FeeLow    []string `json:",omitempty"` // the chains where it has too little for fees, by name
}

type WatchersView struct {
	List  []WatcherView
	Most  int
	Error string `json:",omitempty"`
}

type watchersReq struct{ Op, URL string }

// watchersView puts together what the wallet knows of each watchtower, over
// all exchanges. (w.mu held.)
func (w *Wallet) watchersView() WatchersView {
	out := WatchersView{List: []WatcherView{}, Most: moreMost}
	at := map[string]int{}
	add := func(url string, main bool, st *TowerStatus, err string) {
		i, ok := at[url]
		if !ok {
			i = len(out.List)
			at[url] = i
			out.List = append(out.List, WatcherView{URL: url, Main: main, OK: true})
		}
		v := &out.List[i]
		if err != "" {
			v.OK, v.Note = false, "It refused the last update ("+err+")."
			if strings.Contains(err, "Couldn't reach") {
				v.Note = "It can't be reached right now."
			}
		}
		if st == nil {
			return
		}
		v.Vaults, v.Ready, v.LastCheck = v.Vaults+st.Vaults, v.Ready+st.Ready, max(v.LastCheck, st.LastCheck)
		for _, c := range st.FeeLow {
			name := strings.ToUpper(c)
			if isEVM(c) {
				name = evmName(c)
			}
			if !strings.Contains(strings.Join(v.FeeLow, ","), name) {
				v.FeeLow = append(v.FeeLow, name)
			}
		}
	}
	for _, e := range w.allHeld() {
		if e.tower != "" {
			add(e.tower, true, e.towerStat, e.towerErr)
		}
	}
	for _, e := range w.allHeld() {
		for _, m := range e.more {
			add(m.URL, false, m.stat, m.err)
		}
	}
	return out
}

func watchersAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		said := ""
		if r.Method == http.MethodPost {
			var q watchersReq
			err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10)).Decode(&q)
			switch {
			case err != nil:
				err = fmt.Errorf("Bad request.")
			case q.Op == "add":
				err = w.AddWatcher(q.URL)
			case q.Op == "remove":
				err = w.RemoveWatcher(q.URL)
			default:
				err = fmt.Errorf("Bad request.")
			}
			if err != nil {
				said = err.Error()
			}
		}
		w.mu.Lock()
		w.moreTick(time.Now())
		v := w.watchersView()
		w.mu.Unlock()
		v.Error = said
		writeJSON(rw, v)
	}
}
