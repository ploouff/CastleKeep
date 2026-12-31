package wallet

// Paying a friend by username (accounts on a server's watchtower,
// wallet/accounts.go).
//
// Whoever wants to be paid by username turns it on (Account page). Their
// wallet then keeps a card on the watchtower: one address per coin, signed
// with a key made from the wallet's own. A Bitcoin or Litecoin address on it
// is replaced once coins arrive there, as on the Wallet page.
//
// To pay, the wallet asks the watchtower for the friend's card. It doesn't
// take the server's word for it: a card has to be for that username and
// signed, and the wallet remembers each friend's key from the first payment.
// Another key later on (another wallet under the same name, or a server that
// put its own card there) stops the payment until the user has asked the
// friend. For the first payment there's a check code, made from the key, that
// the friend sees on their own Account page.
//
// A username is public to everyone signed in on the server, and so are the
// card's addresses, and with them what those hold: that's why it starts off.
//
// Test networks only. Not audited.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
)

const (
	friendsMost = 200              // friends a wallet remembers; the one paid longest ago goes first
	cardAgain   = time.Hour        // a card that didn't change is sent again after this, in case the server lost it
	cardRetry   = 30 * time.Second // after no answer
)

// checkCode is a friend's key in short (60 bits), to read out: "K7QM-2XRD-9TFB".
func checkCode(key string) string {
	h := sha256.Sum256([]byte("castlekeep-check-code-1\n" + key))
	s := basics.CodeEnc.EncodeToString(h[:])[:12]
	return s[:4] + "-" + s[4:8] + "-" + s[8:]
}

// friendName reads what was typed as a username: with an @, or anything that
// could be one and doesn't start like an address.
func friendName(text string) (name string, is bool) {
	s := strings.TrimSpace(text)
	if at := strings.TrimPrefix(s, "@"); at != s {
		return at, true
	}
	if _, err := basics.AcctUser(s); err != nil {
		return "", false
	}
	low := strings.ToLower(s)
	for _, p := range []string{"0x", "bc1", "tb1", "bcrt1", "ltc1", "tltc1", "rltc1"} {
		if strings.HasPrefix(low, p) {
			return "", false
		}
	}
	return s, true
}

// wFriend is someone this wallet paid by username.
type wFriend struct {
	User  string
	Key   string // the key their card was signed with
	First int64  // the first payment, the last, and how many
	Last  int64
	Paid  int
}

// wPaid is being paid by username (the wallet at the first exchange has it).
type wPaid struct {
	line sync.Mutex    // one card at a time (taken before the wallet's mu)
	On   bool          // saved
	busy bool          // a card is on its way
	sent string        // the addresses on the card the server has
	next int64         // no new try before this (Unix seconds)
	card *talk.PayCard // the last one looked up: what's sent goes to exactly that

	// Notes about payments to this wallet (wallet/requests.go).
	reading bool
	look    time.Time      // no new look before this
	Got     int64          // the last note it has (saved)
	Wait    []talk.PayNote // their payments aren't seen yet (saved)
}

// Friend is who a payment goes to.
type Friend struct {
	User    string
	Code    string // their check code
	Addr    string // where it goes, as on their card
	Pays    string // the address and the check code: sending says it back (SendReq.Pays)
	New     bool   `json:",omitempty"` // never paid before
	Changed bool   `json:",omitempty"` // another key than the last time
	Match   bool   `json:",omitempty"` // the payment link had the same check code
	Last    int64  `json:",omitempty"` // when they were paid last
	key     string
}

// findsCoins: coins somebody sends to the wallet's Bitcoin or Litecoin address
// turn up by themselves. (A private chain's node without an address index,
// from an older version, can't look them up.)
func (w *Wallet) findsCoins(chain string) bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	wc := w.Chains[chain]
	return wc != nil && (wc.Cfg.Network == "signet" || wc.Cfg.AddrIndex)
}

// CardKey signs the wallet's cards: made from the wallet's own key, so it
// needs no saving, and says nothing about the account at the exchange.
func (w *Wallet) CardKey() *btcec.PrivateKey {
	k, _ := btcec.PrivKeyFromBytes(basics.MacOf(w.First().AcctKey.Serialize(), "pay-card"))
	return k
}

// cardAddrs is an address for every coin (w.mu held).
func (w *Wallet) cardAddrs() map[string]string {
	out := map[string]string{}
	for id, wc := range w.Chains {
		if wc.Cfg.Network == "signet" || wc.Cfg.AddrIndex { // (findsCoins)
			out[id] = nodes.Address(wc.HD.Receive(), &wc.Cfg.Params)
		}
	}
	for id, we := range w.EVM {
		if !basics.IsUSD(id) { // (dollars go to the same address as their network's coin)
			out[id] = we.Addr
		}
	}
	return out
}

// putCard sends the wallet's card, or takes it off the server (paid.line held).
func (w *Wallet) putCard(on bool) error {
	f := w.First()
	user, session, url, _, err := f.AcctSession()
	if err != nil {
		return err
	}
	req := talk.AcctCardReq{User: user, Session: session}
	if on {
		f.Mu.Lock()
		c := &talk.PayCard{User: user, Addrs: f.cardAddrs(), At: time.Now().Unix()}
		err := f.SaveNow() // the addresses are the wallet's before anyone pays there
		f.Mu.Unlock()
		if err != nil {
			return err
		}
		if len(c.Addrs) == 0 {
			return basics.UserErr("Your wallet has no address yet. Try again in a moment.")
		}
		if err := rules.SignCard(c, f.CardKey()); err != nil {
			return err
		}
		req.Card = c
	}
	if err := BackupCall(url, "/v1/account/card", req, nil); err != nil {
		if basics.NotThere(err) {
			return basics.UserErr("This server is older and doesn't take payments by username yet.")
		}
		return err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Paid.sent = ""
	if on {
		f.Paid.sent = rules.AddrsKey(req.Card.Addrs)
	}
	f.Paid.next = time.Now().Add(cardAgain).Unix()
	return nil
}

// PayByName turns being paid by username on or off.
func (w *Wallet) PayByName(on bool) error {
	f := w.First()
	f.Paid.line.Lock()
	defer f.Paid.line.Unlock()
	if err := f.putCard(on); err != nil {
		return err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Paid.On = on
	return f.SaveNow()
}

// cardTick keeps the card on the server as it should be (every Tick).
func (w *Wallet) cardTick() {
	w.Mu.Lock()
	b, p := w.KeptCopy, &w.Paid
	if w.main != nil || !p.On || p.busy || b == nil || b.User == "" {
		w.Mu.Unlock()
		return
	}
	if now := time.Now().Unix(); rules.AddrsKey(w.cardAddrs()) == p.sent && now < p.next || p.sent == "" && now < p.next {
		w.Mu.Unlock()
		return
	}
	p.busy = true
	w.Mu.Unlock()
	go func() {
		w.Paid.line.Lock()
		defer w.Paid.line.Unlock()
		w.Mu.Lock()
		on := w.Paid.On // it may have been turned off meanwhile
		w.Mu.Unlock()
		var err error
		if on {
			err = w.putCard(true)
		}
		w.Mu.Lock()
		defer w.Mu.Unlock()
		w.Paid.busy = false
		if err != nil {
			w.Paid.sent, w.Paid.next = "", time.Now().Add(cardRetry).Unix()
		}
	}()
}

// Find asks the server for a friend's card and checks it.
func (w *Wallet) Find(name string) (*talk.PayCard, error) {
	f := w.First()
	user, session, url, _, err := f.AcctSession()
	if err != nil {
		return nil, basics.UserErr("Paying by username needs an account. Make one on the Account page, or use their address.")
	}
	key, err := basics.AcctUser(name)
	if err != nil {
		return nil, err
	}
	if me, _ := basics.AcctUser(user); me == key {
		return nil, basics.UserErr("%s is you.", user)
	}
	var r talk.AcctFindResp
	if err := BackupCall(url, "/v1/account/find", talk.AcctFindReq{User: user, Session: session, Who: name}, &r); err != nil {
		if basics.NotThere(err) {
			return nil, basics.UserErr("This server is older and doesn't know payments by username yet. Use their address.")
		}
		if basics.Refused(err) {
			return nil, basics.UserErr("%s", strings.TrimPrefix(err.Error(), "The watchtower said: "))
		}
		return nil, err
	}
	if r.Card == nil {
		return nil, basics.UserErr("The server has no address of %s.", name)
	}
	if err := rules.CheckCard(r.Card, name); err != nil {
		return nil, basics.UserErr("The server's answer for %s isn't signed as it should be, so nothing is sent. Ask %s for their address.", name, name)
	}
	return r.Card, nil
}

// payee works out who a payment is for. A username is looked up for a quote;
// sending then goes to exactly the address of that quote.
func (w *Wallet) payee(r *SendReq, send bool) (*Friend, error) {
	name, is := friendName(r.Address)
	if !is {
		return nil, nil
	}
	f := w.First()
	f.Mu.Lock()
	none := f.KeptCopy == nil || f.KeptCopy.User == ""
	f.Mu.Unlock()
	if none && !strings.HasPrefix(strings.TrimSpace(r.Address), "@") {
		return nil, nil // without an account it's a mistyped address
	}
	key, err := basics.AcctUser(name)
	if err != nil {
		return nil, err
	}
	var card *talk.PayCard
	if !send {
		if card, err = f.Find(name); err != nil {
			return nil, err
		}
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if send {
		card = f.Paid.card
		if card == nil || strings.ToLower(card.User) != key || r.Pays != paysTo(card, r.Chain) {
			return nil, basics.UserErr("The address of %s has to be looked up again. Press Check first.", name)
		}
	}
	addr := card.Addrs[basics.NetOf(r.Chain)]
	if addr == "" {
		return nil, basics.UserErr("%s's wallet has no address for this coin yet.", card.User)
	}
	p := &Friend{User: card.User, Code: checkCode(card.Key), Addr: addr, Pays: paysTo(card, r.Chain), New: true, key: card.Key}
	if k := f.friends[key]; k != nil {
		p.New, p.Changed, p.Last = false, k.Key != card.Key, k.Last
	}
	if r.Code != "" {
		if !sameCode(r.Code, p.Code) {
			return nil, basics.UserErr("That link was made by another wallet than the one %s has now, so nothing is sent. Ask them for a new link, not through this server.", p.User)
		}
		p.Match = true
	}
	if send && p.Changed && !r.Trust {
		return nil, changedErr(p)
	}
	if !send {
		f.Paid.card = card
	}
	r.Address, r.who = addr, card.User
	return p, nil
}

// paysTo is what a quote showed: the address and whose. Another window may
// have looked the friend up since, and got another answer.
func paysTo(c *talk.PayCard, chain string) string {
	return c.Addrs[basics.NetOf(chain)] + " " + checkCode(c.Key)
}

func changedErr(p *Friend) error {
	return basics.UserErr("%s has another wallet than when you last paid them. Ask them for their check code before you pay: it should be %s.", p.User, p.Code)
}

// notePaid remembers a friend once they're paid.
func (w *Wallet) notePaid(p *Friend) {
	f := w.First()
	f.Mu.Lock()
	defer f.Mu.Unlock()
	key, now := strings.ToLower(p.User), time.Now().Unix()
	k := f.friends[key]
	if k == nil || k.Key != p.key {
		k = &wFriend{First: now, Key: p.key}
	}
	k.User, k.Last = p.User, now
	k.Paid++
	if f.friends == nil {
		f.friends = map[string]*wFriend{}
	}
	f.friends[key] = k
	for len(f.friends) > friendsMost {
		old := ""
		for id, o := range f.friends {
			if id != key && (old == "" || o.Last < f.friends[old].Last) {
				old = id
			}
		}
		delete(f.friends, old)
	}
	f.Keep()
}

// ------------------------------------------------------------------ the page

// FriendsView is the page's /api/friends.
type FriendsView struct {
	User   string // "" = no account, so none of this
	On     bool   // can be paid by username
	Code   string // the wallet's own check code
	List   []FriendView
	Server string `json:",omitempty"` // the server a wallet program uses (payment links go there)
	Error  string `json:",omitempty"`
}

type FriendView struct {
	User, Code string
	Last       int64
	Paid       int
}

// Friends is who this wallet paid, the newest first.
func (w *Wallet) Friends() FriendsView {
	f := w.First()
	f.Mu.Lock()
	defer f.Mu.Unlock()
	v := FriendsView{On: f.Paid.On, List: []FriendView{}, Server: f.Server}
	if f.KeptCopy == nil || f.KeptCopy.User == "" {
		v.On = false
		return v
	}
	v.User, v.Code = f.KeptCopy.User, checkCode(hex.EncodeToString(basics.Xonly(f.CardKey())))
	for _, k := range f.friends {
		v.List = append(v.List, FriendView{k.User, checkCode(k.Key), k.Last, k.Paid})
	}
	sort.Slice(v.List, func(i, j int) bool {
		a, b := v.List[i], v.List[j]
		return a.Last > b.Last || a.Last == b.Last && a.User < b.User
	})
	return v
}

// FriendsAPI: GET lists; POST {Op: on, off, or forget with User}.
func FriendsAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		var err error
		if r.Method == http.MethodPost {
			var req struct{ Op, User string }
			json.NewDecoder(r.Body).Decode(&req)
			switch req.Op {
			case "on", "off":
				err = w.PayByName(req.Op == "on")
			case "forget":
				f := w.First()
				f.Mu.Lock()
				delete(f.friends, strings.ToLower(req.User))
				f.Keep()
				f.Mu.Unlock()
			default:
				err = basics.UserErr("Unknown request.")
			}
		}
		v := w.Friends()
		if err != nil {
			v.Error = err.Error()
			if !errors.Is(err, basics.ErrUser) {
				v.Error = "Something went wrong: " + v.Error
			}
		}
		door.WriteJSON(rw, v)
	}
}
