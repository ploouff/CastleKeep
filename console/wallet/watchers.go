package wallet

// More than one watchtower (separate programs + browser extension).
//
// A wallet's main watchtower (watchtower/watchtower.go) is told every new balance before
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
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

const moreMost = 4

var moreEvery = time.Minute // how often they're asked how they are, and tried again

// wMore is one of a wallet's other watchtowers.
type wMore struct {
	URL, Token string
	here       door.Asker // in this program (tests)
	sent, err  string
	stat       *talk.TowerStatus
	at         time.Time
	Busy       bool // it's being asked now
}

// harmless is towerUpdate without what a later trade makes wrong (w.mu held).
func (w *Wallet) harmless(token string) talk.TowerUpdate {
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
	for _, m := range w.More {
		if run := w.MoreAsk(m, now, false); run != nil {
			go run()
		}
	}
}

// MoreAsk is what's to be asked of m now, if anything. The answer needs w.mu,
// so it can't be waited for with it held.
func (w *Wallet) MoreAsk(m *wMore, now time.Time, must bool) func() {
	fp := w.towerPrint()
	if m.Busy || fp == "" && m.stat == nil && w.main != nil && !must {
		return nil
	}
	fresh := fp != m.sent && m.err == ""
	if !must && now.Sub(m.at) < moreEvery && !(fresh && now.Sub(m.at) >= moreEvery/20) {
		return nil
	}
	path, req := "/v1/tower/update", any(nil)
	if fp == m.sent && m.err == "" && m.stat != nil {
		path, req = "/v1/tower/status", talk.TowerAuth{Wallet: w.Account, Token: m.Token}
	} else {
		req = w.harmless(m.Token)
	}
	m.Busy = true
	return func() {
		var st talk.TowerStatus
		var client door.Asker = door.TowerClient
		if m.here != nil {
			client = m.here
		}
		err := door.CallAs("the watchtower", client, m.URL, path, req, &st)
		w.Mu.Lock()
		defer w.Mu.Unlock()
		m.Busy, m.at = false, time.Now()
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
	at = CleanServer(at)
	u, err := url.Parse(at)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return basics.UserErr("That isn't a web address. A watchtower's looks like castlekeep.example.com or http://127.0.0.1:9400.")
	}
	if u.Scheme != "https" && !door.ThisComputer(u.Host) {
		return basics.UserErr("A watchtower on another computer needs an address that starts with https://. Others could read what's sent to it otherwise.")
	}
	at = u.Scheme + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(at, "/tower") && TowerAnswers(at+"/tower") {
		at += "/tower"
	} else if !TowerAnswers(at) {
		return basics.UserErr("No watchtower answers at %s.", at)
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.AddTower(at, nil)
}

// Watchers are the addresses of the watchtowers beside the main one.
func (w *Wallet) Watchers() (at []string) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for _, m := range w.First().More {
		at = append(at, m.URL)
	}
	return
}

func (w *Wallet) WatchedBy(at string) bool {
	at = CleanServer(at)
	for _, u := range append(w.Watchers(), w.TowerURL()) {
		if u == at || u == at+"/tower" {
			return true
		}
	}
	return false
}

func (w *Wallet) AddTower(at string, here door.Asker) error {
	f := w.First()
	if f.Tower == at {
		return basics.UserErr("That's your main watchtower already.")
	}
	for _, m := range f.More {
		if m.URL == at {
			return basics.UserErr("That one watches for you already.")
		}
	}
	if len(f.More) >= moreMost {
		return basics.UserErr("A wallet can have %d watchtowers besides its main one. Remove one first.", moreMost)
	}
	for _, e := range w.allHeld() { // at each exchange it's a wallet of its own to a watchtower
		e.More = append(e.More, &wMore{URL: at, Token: newTowerToken(), here: here})
	}
	w.Keep()
	return nil
}

func newTowerToken() string { return hex.EncodeToString(basics.Random(32)) }

// RemoveWatcher stops using one, and asks it to forget the wallet. If it can't
// be reached it keeps what it has, which does no harm.
func (w *Wallet) RemoveWatcher(at string) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	found := false
	for _, e := range w.allHeld() {
		for i, m := range e.More {
			if m.URL != at {
				continue
			}
			found = true
			e.More = append(e.More[:i:i], e.More[i+1:]...)
			var client door.Asker = door.TowerClient
			if m.here != nil {
				client = m.here
			}
			go door.CallAs("the watchtower", client, m.URL, "/v1/tower/forget", talk.TowerAuth{Wallet: e.Account, Token: m.Token}, nil)
			break
		}
	}
	if !found {
		return basics.UserErr("That watchtower isn't on your list.")
	}
	w.Keep()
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

// WatchersView puts together what the wallet knows of each watchtower, over
// all exchanges. (w.mu held.)
func (w *Wallet) WatchersView() WatchersView {
	out := WatchersView{List: []WatcherView{}, Most: moreMost}
	at := map[string]int{}
	add := func(url string, main bool, st *talk.TowerStatus, err string) {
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
			if nodes.IsEVM(c) {
				name = nodes.EVMName(c)
			}
			if !strings.Contains(strings.Join(v.FeeLow, ","), name) {
				v.FeeLow = append(v.FeeLow, name)
			}
		}
	}
	for _, e := range w.allHeld() {
		if e.Tower != "" {
			add(e.Tower, true, e.TowerStat, e.TowerErr)
		}
	}
	for _, e := range w.allHeld() {
		for _, m := range e.More {
			add(m.URL, false, m.stat, m.err)
		}
	}
	return out
}

func WatchersAPI(w *Wallet) http.HandlerFunc {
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
		w.Mu.Lock()
		w.moreTick(time.Now())
		v := w.WatchersView()
		w.Mu.Unlock()
		v.Error = said
		door.WriteJSON(rw, v)
	}
}
