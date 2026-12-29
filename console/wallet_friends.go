package main

// Paying a friend by username (accounts on a server's watchtower,
// watchtower_accounts.go).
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
	http "castlekeep-console/nethttp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

const (
	cardMost    = 32               // addresses on a card
	friendsMost = 200              // friends a wallet remembers; the one paid longest ago goes first
	cardAgain   = time.Hour        // a card that didn't change is sent again after this, in case the server lost it
	cardRetry   = 30 * time.Second // after no answer
)

// PayCard is what others pay an account with.
type PayCard struct {
	User  string            // as typed at sign-up
	Key   string            // signs it: x-only, hex; the same for as long as the wallet is
	Addrs map[string]string // chain -> address
	At    int64             // when it was made (Unix seconds)
	Sig   string
}

// digest is what a card's signature is on.
func (c *PayCard) digest() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "castlekeep-pay-card-1\n%s\n%s\n%d\n", strings.ToLower(c.User), c.Key, c.At)
	ids := make([]string, 0, len(c.Addrs))
	for id := range c.Addrs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fmt.Fprintf(&b, "%s=%s\n", id, c.Addrs[id])
	}
	h := sha256.Sum256([]byte(b.String()))
	return h[:]
}

func (c *PayCard) sign(k *btcec.PrivateKey) error {
	c.Key = hex.EncodeToString(xonly(k))
	sig, err := schnorr.Sign(k, c.digest())
	if err != nil {
		return err
	}
	c.Sig = hex.EncodeToString(sig.Serialize())
	return nil
}

// check: the card is for this username, and signed with the key it names.
func (c *PayCard) check(user string) error {
	bad := userErr("That isn't a signed card for %s.", user)
	key, err := acctUser(user)
	if err != nil {
		return err
	}
	if of, err := acctUser(c.User); err != nil || of != key || len(c.Addrs) == 0 || len(c.Addrs) > cardMost {
		return bad
	}
	for id, a := range c.Addrs {
		if !cardWord(id, 16) || !cardWord(a, 100) {
			return bad
		}
	}
	kb, err1 := hex.DecodeString(c.Key)
	sb, err2 := hex.DecodeString(c.Sig)
	if err1 != nil || err2 != nil || c.Key != strings.ToLower(c.Key) {
		return bad
	}
	pk, err1 := schnorr.ParsePubKey(kb)
	sig, err2 := schnorr.ParseSignature(sb)
	if err1 != nil || err2 != nil || !sig.Verify(c.digest(), pk) {
		return bad
	}
	return nil
}

// cardWord: letters and digits only, so a line of the digest can't hold two.
func cardWord(s string, most int) bool {
	for i := 0; i < len(s); i++ {
		if !isLetter(s[i]) && !isDigit(s[i]) {
			return false
		}
	}
	return s != "" && len(s) <= most
}

// checkCode is a friend's key in short (60 bits), to read out: "K7QM-2XRD-9TFB".
func checkCode(key string) string {
	h := sha256.Sum256([]byte("castlekeep-check-code-1\n" + key))
	s := codeEnc.EncodeToString(h[:])[:12]
	return s[:4] + "-" + s[4:8] + "-" + s[8:]
}

// friendName reads what was typed as a username: with an @, or anything that
// could be one and doesn't start like an address.
func friendName(text string) (name string, is bool) {
	s := strings.TrimSpace(text)
	if at := strings.TrimPrefix(s, "@"); at != s {
		return at, true
	}
	if _, err := acctUser(s); err != nil {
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

// ------------------------------------------------------------------ the watchtower's side

// AcctCardReq puts a card on the server, or takes it away (Card nil).
type AcctCardReq struct {
	User, Session string
	Card          *PayCard
}

// AcctFindReq asks for Who's card. Only for accounts that are signed in.
type AcctFindReq struct{ User, Session, Who string }
type AcctFindResp struct{ Card *PayCard }

func (t *Tower) acctCard(r AcctCardReq) (empty, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return empty{}, a.elsewhere(r.Session)
	}
	if r.Card != nil {
		if err := r.Card.check(a.User); err != nil {
			return empty{}, err
		}
	}
	if o, n := a.Card, r.Card; o != nil && n != nil && o.User == n.User && o.Key == n.Key && addrsKey(o.Addrs) == addrsKey(n.Addrs) {
		return empty{}, nil // it has it already
	}
	if a.Card = r.Card; a.Card == nil {
		a.Notes = nil // (wallet_requests.go)
	}
	t.save()
	return empty{}, nil
}

func (t *Tower) acctFind(r AcctFindReq) (AcctFindResp, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return AcctFindResp{}, err
	}
	if !a.sessionOK(r.Session) {
		return AcctFindResp{}, a.elsewhere(r.Session)
	}
	if t.shared && t.guard != nil && !t.guard.finds.allow(key) {
		return AcctFindResp{}, limitErr("Too many usernames looked up. Try again in a few minutes.")
	}
	who, err := acctUser(r.Who)
	if err != nil {
		return AcctFindResp{}, err
	}
	b := t.accounts[who]
	if b != nil {
		b.touched = true
	}
	if b == nil {
		return AcctFindResp{}, userErr("Nobody on this server is called %s. Check the spelling.", strings.TrimSpace(r.Who))
	}
	if b.Card == nil {
		return AcctFindResp{}, userErr("%s hasn't turned on being paid by username. Ask them to (on their Account page), or for their address.", b.User)
	}
	return AcctFindResp{Card: b.Card}, nil
}

// ------------------------------------------------------------------ the wallet's side

// notThere: the server doesn't know the request at all.
func notThere(err error) bool {
	var s saidErr
	return errors.As(err, &s) && s.code == http.StatusNotFound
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
	line sync.Mutex // one card at a time (taken before the wallet's mu)
	on   bool       // saved
	busy bool       // a card is on its way
	sent string     // the addresses on the card the server has
	next int64      // no new try before this (Unix seconds)
	card *PayCard   // the last one looked up: what's sent goes to exactly that

	// Notes about payments to this wallet (wallet_requests.go).
	reading bool
	look    time.Time // no new look before this
	got     int64     // the last note it has (saved)
	wait    []PayNote // their payments aren't seen yet (saved)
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
	w.mu.Lock()
	defer w.mu.Unlock()
	wc := w.chains[chain]
	return wc != nil && (wc.cfg.Network == "signet" || wc.cfg.AddrIndex)
}

// cardKey signs the wallet's cards: made from the wallet's own key, so it
// needs no saving, and says nothing about the account at the exchange.
func (w *Wallet) cardKey() *btcec.PrivateKey {
	k, _ := btcec.PrivKeyFromBytes(macOf(w.first().acctKey.Serialize(), "pay-card"))
	return k
}

// cardAddrs is an address for every coin (w.mu held).
func (w *Wallet) cardAddrs() map[string]string {
	out := map[string]string{}
	for id, wc := range w.chains {
		if wc.cfg.Network == "signet" || wc.cfg.AddrIndex { // (findsCoins)
			out[id] = address(wc.hd.receive(), &wc.cfg.Params)
		}
	}
	for id, we := range w.evm {
		if !isUSD(id) { // (dollars go to the same address as their network's coin)
			out[id] = we.addr
		}
	}
	return out
}

// addrsKey tells two cards' addresses apart.
func addrsKey(a map[string]string) string {
	c := PayCard{Addrs: a}
	return hex.EncodeToString(c.digest())
}

// putCard sends the wallet's card, or takes it off the server (paid.line held).
func (w *Wallet) putCard(on bool) error {
	f := w.first()
	user, session, url, _, err := f.acctSession()
	if err != nil {
		return err
	}
	req := AcctCardReq{User: user, Session: session}
	if on {
		f.mu.Lock()
		c := &PayCard{User: user, Addrs: f.cardAddrs(), At: time.Now().Unix()}
		err := f.saveNow() // the addresses are the wallet's before anyone pays there
		f.mu.Unlock()
		if err != nil {
			return err
		}
		if len(c.Addrs) == 0 {
			return userErr("Your wallet has no address yet. Try again in a moment.")
		}
		if err := c.sign(f.cardKey()); err != nil {
			return err
		}
		req.Card = c
	}
	if err := backupCall(url, "/v1/account/card", req, nil); err != nil {
		if notThere(err) {
			return userErr("This server is older and doesn't take payments by username yet.")
		}
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paid.sent = ""
	if on {
		f.paid.sent = addrsKey(req.Card.Addrs)
	}
	f.paid.next = time.Now().Add(cardAgain).Unix()
	return nil
}

// PayByName turns being paid by username on or off.
func (w *Wallet) PayByName(on bool) error {
	f := w.first()
	f.paid.line.Lock()
	defer f.paid.line.Unlock()
	if err := f.putCard(on); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paid.on = on
	return f.saveNow()
}

// cardTick keeps the card on the server as it should be (every Tick).
func (w *Wallet) cardTick() {
	w.mu.Lock()
	b, p := w.backup, &w.paid
	if w.main != nil || !p.on || p.busy || b == nil || b.user == "" {
		w.mu.Unlock()
		return
	}
	if now := time.Now().Unix(); addrsKey(w.cardAddrs()) == p.sent && now < p.next || p.sent == "" && now < p.next {
		w.mu.Unlock()
		return
	}
	p.busy = true
	w.mu.Unlock()
	go func() {
		w.paid.line.Lock()
		defer w.paid.line.Unlock()
		w.mu.Lock()
		on := w.paid.on // it may have been turned off meanwhile
		w.mu.Unlock()
		var err error
		if on {
			err = w.putCard(true)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.paid.busy = false
		if err != nil {
			w.paid.sent, w.paid.next = "", time.Now().Add(cardRetry).Unix()
		}
	}()
}

// find asks the server for a friend's card and checks it.
func (w *Wallet) find(name string) (*PayCard, error) {
	f := w.first()
	user, session, url, _, err := f.acctSession()
	if err != nil {
		return nil, userErr("Paying by username needs an account. Make one on the Account page, or use their address.")
	}
	key, err := acctUser(name)
	if err != nil {
		return nil, err
	}
	if me, _ := acctUser(user); me == key {
		return nil, userErr("%s is you.", user)
	}
	var r AcctFindResp
	if err := backupCall(url, "/v1/account/find", AcctFindReq{user, session, name}, &r); err != nil {
		if notThere(err) {
			return nil, userErr("This server is older and doesn't know payments by username yet. Use their address.")
		}
		if refused(err) {
			return nil, userErr("%s", strings.TrimPrefix(err.Error(), "The watchtower said: "))
		}
		return nil, err
	}
	if r.Card == nil {
		return nil, userErr("The server has no address of %s.", name)
	}
	if err := r.Card.check(name); err != nil {
		return nil, userErr("The server's answer for %s isn't signed as it should be, so nothing is sent. Ask %s for their address.", name, name)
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
	f := w.first()
	f.mu.Lock()
	none := f.backup == nil || f.backup.user == ""
	f.mu.Unlock()
	if none && !strings.HasPrefix(strings.TrimSpace(r.Address), "@") {
		return nil, nil // without an account it's a mistyped address
	}
	key, err := acctUser(name)
	if err != nil {
		return nil, err
	}
	var card *PayCard
	if !send {
		if card, err = f.find(name); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if send {
		card = f.paid.card
		if card == nil || strings.ToLower(card.User) != key || r.Pays != paysTo(card, r.Chain) {
			return nil, userErr("The address of %s has to be looked up again. Press Check first.", name)
		}
	}
	addr := card.Addrs[netOf(r.Chain)]
	if addr == "" {
		return nil, userErr("%s's wallet has no address for this coin yet.", card.User)
	}
	p := &Friend{User: card.User, Code: checkCode(card.Key), Addr: addr, Pays: paysTo(card, r.Chain), New: true, key: card.Key}
	if k := f.friends[key]; k != nil {
		p.New, p.Changed, p.Last = false, k.Key != card.Key, k.Last
	}
	if r.Code != "" {
		if !sameCode(r.Code, p.Code) {
			return nil, userErr("That link was made by another wallet than the one %s has now, so nothing is sent. Ask them for a new link, not through this server.", p.User)
		}
		p.Match = true
	}
	if send && p.Changed && !r.Trust {
		return nil, changedErr(p)
	}
	if !send {
		f.paid.card = card
	}
	r.Address, r.who = addr, card.User
	return p, nil
}

// paysTo is what a quote showed: the address and whose. Another window may
// have looked the friend up since, and got another answer.
func paysTo(c *PayCard, chain string) string {
	return c.Addrs[netOf(chain)] + " " + checkCode(c.Key)
}

func changedErr(p *Friend) error {
	return userErr("%s has another wallet than when you last paid them. Ask them for their check code before you pay: it should be %s.", p.User, p.Code)
}

// notePaid remembers a friend once they're paid.
func (w *Wallet) notePaid(p *Friend) {
	f := w.first()
	f.mu.Lock()
	defer f.mu.Unlock()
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
	f.save()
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
	f := w.first()
	f.mu.Lock()
	defer f.mu.Unlock()
	v := FriendsView{On: f.paid.on, List: []FriendView{}, Server: f.server}
	if f.backup == nil || f.backup.user == "" {
		v.On = false
		return v
	}
	v.User, v.Code = f.backup.user, checkCode(hex.EncodeToString(xonly(f.cardKey())))
	for _, k := range f.friends {
		v.List = append(v.List, FriendView{k.User, checkCode(k.Key), k.Last, k.Paid})
	}
	sort.Slice(v.List, func(i, j int) bool {
		a, b := v.List[i], v.List[j]
		return a.Last > b.Last || a.Last == b.Last && a.User < b.User
	})
	return v
}

// friendsAPI: GET lists; POST {Op: on, off, or forget with User}.
func friendsAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		var err error
		if r.Method == http.MethodPost {
			var req struct{ Op, User string }
			json.NewDecoder(r.Body).Decode(&req)
			switch req.Op {
			case "on", "off":
				err = w.PayByName(req.Op == "on")
			case "forget":
				f := w.first()
				f.mu.Lock()
				delete(f.friends, strings.ToLower(req.User))
				f.save()
				f.mu.Unlock()
			default:
				err = userErr("Unknown request.")
			}
		}
		v := w.Friends()
		if err != nil {
			v.Error = err.Error()
			if !errors.Is(err, errUser) {
				v.Error = "Something went wrong: " + v.Error
			}
		}
		writeJSON(rw, v)
	}
}
