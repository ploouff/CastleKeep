package main

// Payment links, and seeing who paid you.
//
// A link asks somebody for a payment: #/pay?to=plouf&coin=eth&amount=0.01.
// It only fills in the Wallet page's Send box; whoever opens it still checks
// and presses Send. A link made by an account that takes payments by username
// (wallet_friends.go) carries that wallet's check code, so the payer's wallet
// notices by itself if the server gives another wallet for that name. What's
// after the # stays in the browser: the server never sees it.
//
// A payment by username can say who it's from and what it's for. The payer's
// wallet leaves a note with the transaction's id at the watchtower just before
// it sends the payment. Nobody else can know the id then: a note about a
// transaction the network has already is refused, and so is a second one, so
// nobody can say that somebody else's payment was theirs. The friend's wallet collects its notes, but doesn't believe them: it looks the
// transaction up on its own node, and takes from there whether it happened, to
// whom, and how much. Then it's in the History, with a message on the page.
//
// Test networks only. Not audited.

import (
	http "castlekeep-console/nethttp"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

const (
	noteKeep     = 7 * 24 * time.Hour
	noteWaitMost = 100 // notes a wallet keeps about payments it can't see yet
	noteLooks    = 10  // payments looked for in one round
)

const payTextMost = 80 // letters in what a payment is for

const notesMost = 50 // notes the watchtower keeps for an account until its wallet collects them

const notesFrom = 10 // of those, from one payer

var inboxEvery = 30 * time.Second // (tests set it)

// PayNote says who a payment is from, and what it's for.
type PayNote struct {
	ID    int64  `json:",omitempty"` // counts up per account
	From  string `json:",omitempty"` // filled in by the watchtower: the account that is signed in
	Chain string
	Tx    string
	Text  string `json:",omitempty"`
	At    int64  `json:",omitempty"` // when the watchtower got it

	next time.Time // when the wallet looks for it again
}

// AcctPaidReq leaves a note for a friend. AcctInboxReq collects the account's
// own; Got is the last one its wallet has saved, which can go.
type AcctPaidReq struct {
	User, Session, To string
	Note              PayNote
}
type AcctInboxReq struct {
	User, Session string
	Got           int64
}
type AcctInboxResp struct{ Notes []PayNote }

// shortText is one plain line of at most most letters: nothing invisible, and
// nothing that turns the text around.
func shortText(s string, most int) string {
	var out []rune
	for _, c := range strings.ToValidUTF8(s, "") {
		switch {
		case c == '\n' || c == '\t' || c == '\r':
			c = ' '
		case unicode.IsControl(c) || unicode.Is(unicode.Cf, c) || c == '\u2028' || c == '\u2029':
			continue
		}
		if out = append(out, c); len(out) == most {
			break
		}
	}
	return strings.TrimSpace(string(out))
}

// ------------------------------------------------------------------ the watchtower's side

// known: the network has this transaction already (no lock held). An error
// says it couldn't find out.
func (t *Tower) known(chain, tx string) (bool, error) {
	t.mu.Lock()
	tc, te := t.chains[chain], t.evm[chain]
	t.mu.Unlock()
	switch {
	case tc != nil:
		id, err := chainhash.NewHashFromStr(tx)
		if err != nil {
			return false, err
		}
		_, err = tc.c.rpc.GetRawTransaction(id)
		var no *btcjson.RPCError
		if errors.As(err, &no) {
			return false, nil
		}
		return err == nil, err
	case te != nil && te.c.sol != nil:
		var r struct{ Value []json.RawMessage }
		err := te.c.sol.node.ask("getSignatureStatuses", &r, []string{tx}, map[string]bool{"searchTransactionHistory": true})
		return len(r.Value) > 0 && string(r.Value[0]) != "null", err
	case te != nil && !te.public:
		return false, nil // (a chain on this computer, whose node signs and says the id afterwards)
	case te != nil:
		raw, err := te.c.call("eth_getTransactionByHash", tx)
		return err == nil && string(raw) != "null", err
	}
	return false, errors.New("the watchtower isn't on that chain")
}

func (t *Tower) acctPaid(r AcctPaidReq) (empty, error) {
	if !cardWord(r.Note.Chain, 16) || !cardWord(r.Note.Tx, 100) {
		return empty{}, userErr("That isn't a payment.")
	}
	if err := t.mayPay(r); err != nil {
		return empty{}, err
	}
	if was, err := t.known(r.Note.Chain, r.Note.Tx); err != nil {
		return empty{}, userErr("The server couldn't look at that chain just now.")
	} else if was {
		return empty{}, userErr("That payment is on the network already. A note about it has to come first.")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return empty{}, a.elsewhere(r.Session)
	}
	who, err := acctUser(r.To)
	if err != nil {
		return empty{}, err
	}
	n := r.Note
	b := t.accounts[who]
	if b != nil {
		b.touched = true
	}
	if b == nil || b.Card == nil || who == key {
		return empty{}, userErr("%s doesn't take payments by username.", strings.TrimSpace(r.To))
	}
	from := 0
	for _, o := range b.Notes {
		if o.Chain == n.Chain && o.Tx == n.Tx {
			if o.From == a.User {
				return empty{}, nil // it has it already
			}
			return empty{}, userErr("There's a note about that payment already.")
		}
		if o.From == a.User {
			from++
		}
	}
	if from >= notesFrom || len(b.Notes) >= notesMost {
		return empty{}, limitErr(b.User + " hasn't collected the notes about earlier payments yet.")
	}
	b.NoteSeq++
	b.Notes = append(b.Notes, PayNote{ID: b.NoteSeq, From: a.User, Chain: n.Chain, Tx: n.Tx, Text: shortText(n.Text, payTextMost), At: time.Now().Unix()})
	t.save()
	return empty{}, nil
}

// mayPay checks who's asking before the nodes are asked anything.
func (t *Tower) mayPay(r AcctPaidReq) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return err
	}
	if !a.sessionOK(r.Session) {
		return a.elsewhere(r.Session)
	}
	if t.shared && t.guard != nil && !t.guard.finds.allow(key) {
		return limitErr("Too many payments in a row. Try again in a few minutes.")
	}
	return nil
}

func (t *Tower) acctInbox(r AcctInboxReq) (AcctInboxResp, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return AcctInboxResp{}, err
	}
	if !a.sessionOK(r.Session) {
		return AcctInboxResp{}, a.elsewhere(r.Session)
	}
	var left []PayNote
	for _, n := range a.Notes {
		if n.ID > r.Got {
			left = append(left, n)
		}
	}
	if len(left) != len(a.Notes) {
		a.Notes = left
		t.save()
	}
	return AcctInboxResp{Notes: append([]PayNote(nil), left...)}, nil
}

// ------------------------------------------------------------------ the payer's side

// payTo is what goes with a payment: what it's for and, by username, how to
// tell the friend who it's from.
type payTo struct {
	user string
	text string
	tell func(tx string) // nil: they aren't told
	lost string          // why they couldn't be told
}

var noteClient = &http.Client{Timeout: 5 * time.Second} // (a payment waits for it)

// teller is what tells a friend about a payment (called with no lock held).
func (w *Wallet) teller(p *payTo, chain string) {
	user, session, url, _, err := w.first().acctSession()
	if err != nil {
		return
	}
	told := ""
	p.tell = func(tx string) {
		if tx == "" || tx == told {
			return
		}
		told, p.lost = tx, ""
		err := callAs("the watchtower", noteClient, url, "/v1/account/paid", AcctPaidReq{User: user, Session: session, To: p.user, Note: PayNote{Chain: chain, Tx: tx, Text: p.text}}, nil)
		if err != nil {
			p.lost = "The server couldn't be told who it's from, so " + p.user + " sees the coins but not your name."
		}
	}
}

// sending writes a payment into the history just before it goes out, and
// leaves its note (w.mu held). It answers how to take it out of the history.
func (w *Wallet) sending(q SendQuote, tx string) func() {
	e := hEntry{Kind: "send", Chain: q.Chain, Sats: q.Sats, Note: q.Address, Who: q.Who, Tx: tx}
	if q.pay != nil {
		e.Text = q.pay.text
		if q.pay.tell != nil {
			q.pay.tell(tx)
		}
	}
	return w.addHistUndo(e)
}

// sameCode compares check codes, however they were typed.
func sameCode(a, b string) bool {
	plain := func(s string) string {
		return strings.Map(func(c rune) rune {
			if c == '-' || c == ' ' {
				return -1
			}
			return unicode.ToUpper(c)
		}, s)
	}
	return plain(a) == plain(b)
}

// ------------------------------------------------------------------ the friend's side

// inboxTick collects the notes about payments, and looks at the payments
// themselves (every Tick; the wallet at the first exchange).
func (w *Wallet) inboxTick() {
	w.mu.Lock()
	b, p := w.backup, &w.paid
	if w.main != nil || !p.on || p.reading || b == nil || b.user == "" || time.Now().Before(p.look) {
		w.mu.Unlock()
		return
	}
	p.reading, p.look = true, time.Now().Add(inboxEvery)
	got := p.got
	w.mu.Unlock()
	go func() {
		defer func() {
			w.mu.Lock()
			w.paid.reading = false
			w.mu.Unlock()
		}()
		user, session, url, _, err := w.acctSession()
		if err != nil {
			return
		}
		var r AcctInboxResp
		if err := backupCall(url, "/v1/account/inbox", AcctInboxReq{user, session, got}, &r); err == nil {
			w.takeNotes(r.Notes)
		}
		w.lookAtNotes()
	}()
}

// takeNotes keeps new notes until their payments are seen.
func (w *Wallet) takeNotes(list []PayNote) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p, was := &w.paid, w.paid.got
	for _, n := range list {
		n.Text = shortText(n.Text, payTextMost)
		if _, err := acctUser(n.From); n.ID <= p.got || err != nil || !cardWord(n.Chain, 16) || !cardWord(n.Tx, 100) {
			continue
		}
		p.got = n.ID
		if w.noted(n) {
			continue // the first note about a payment counts
		}
		// Notes about payments that never come mustn't keep out the others'.
		from, first := 0, 0
		for i, o := range p.wait {
			if o.From == n.From {
				if from++; from == 1 {
					first = i
				}
			}
		}
		if from < notesFrom {
			first = 0
		}
		if from >= notesFrom || len(p.wait) >= noteWaitMost {
			p.wait = append(p.wait[:first:first], p.wait[first+1:]...)
		}
		n.At, n.next = time.Now().Unix(), time.Time{}
		p.wait = append(p.wait, n)
	}
	if p.got != was {
		w.saveNow() // only then the watchtower may forget them
	}
}

// noted: there's a note about this payment already (w.mu held).
func (w *Wallet) noted(n PayNote) bool {
	for _, o := range w.paid.wait {
		if o.Chain == n.Chain && strings.EqualFold(o.Tx, n.Tx) {
			return true
		}
	}
	for _, e := range w.hist {
		if e.Kind == "got" && e.Chain == n.Chain && strings.EqualFold(e.Tx, n.Tx) {
			return true
		}
	}
	return false
}

// lookAtNotes looks for the payments on the chains: a new one every round, one
// that doesn't come less and less often. The wallet can do other things
// between two of them.
func (w *Wallet) lookAtNotes() {
	for i := 0; i < noteLooks && w.lookAtNote(); i++ {
	}
}

func (w *Wallet) lookAtNote() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, n := range w.paid.wait {
		if time.Now().Before(n.next) {
			continue
		}
		sats, over := w.arrived(n.Chain, n.Tx)
		age := time.Since(time.Unix(n.At, 0))
		if sats <= 0 && !over && age < noteKeep {
			w.paid.wait[i].next = time.Now().Add(max(inboxEvery, min(age/4, time.Hour)))
			return true
		}
		w.paid.wait = append(w.paid.wait[:i:i], w.paid.wait[i+1:]...)
		if sats > 0 {
			w.addHist(hEntry{Kind: "got", Chain: n.Chain, Sats: sats, Who: n.From, Text: n.Text, Tx: n.Tx})
			text := fmt.Sprintf("%s sent you %s", n.From, fmtCoin(sats, w.tickerOf(n.Chain)))
			if n.Text != "" {
				text += ": " + n.Text
			}
			w.notify(n.Chain, text)
		}
		w.save()
		return true
	}
	return false
}

// arrived is how much a transaction in a block paid this wallet, as its own
// node tells it; 0 when it isn't there (yet). over: it is, and paid nothing
// here, or it failed (w.mu held).
func (w *Wallet) arrived(chain, tx string) (sats int64, over bool) {
	if wc := w.chains[chain]; wc != nil {
		id, err := chainhash.NewHashFromStr(tx)
		if err != nil {
			return 0, true
		}
		r, err := wc.c.rpc.GetRawTransactionVerbose(id)
		if err != nil || r == nil || r.Confirmations < 1 {
			return 0, false
		}
		raw, err := wc.c.rpc.GetRawTransaction(id)
		if err != nil || raw.MsgTx().TxHash() != *id {
			return 0, false
		}
		for _, o := range raw.MsgTx().TxOut {
			if wc.ours(o.PkScript) {
				sats += o.Value
			}
		}
		return sats, sats == 0
	}
	we := w.evm[chain]
	if we == nil || we.c == nil {
		return 0, false // that chain isn't running this time
	}
	switch we.c.receipt(tx) {
	case 0:
		return 0, false
	case -1:
		return 0, true
	}
	if we.c.sol != nil {
		sats, err := we.c.solPaid(tx, we.addr)
		return sats, err == nil && sats == 0
	}
	raw, err := we.c.call("eth_getTransactionByHash", tx)
	var t struct{ Hash, To, Value, Input string }
	if err != nil || json.Unmarshal(raw, &t) != nil || !strings.EqualFold(t.Hash, tx) {
		return 0, false
	}
	if isUSD(chain) {
		// transfer(address,uint256) of the dollars, to this wallet
		in := strings.ToLower(t.Input)
		want := calldata("transfer(address,uint256)", wordAddr(we.addr))
		if we.c.contract == "" {
			return 0, false
		}
		if !strings.EqualFold(t.To, tokenOf(we.c.contract)) || !strings.HasPrefix(in, strings.ToLower(want)) || len(in) != len(want)+64 {
			return 0, true
		}
		sats = fromWei(hexBig("0x" + in[len(want):]))
	} else if strings.EqualFold(t.To, we.addr) {
		sats = fromWei(hexBig(t.Value))
	}
	return sats, sats <= 0
}

// solPaid is how much a transaction that went through paid an address, in SOL
// or, on the dollar engine, in dollars.
func (e *EthEngine) solPaid(id, addr string) (int64, error) {
	var r *struct{ Transaction []string }
	if err := e.sol.node.ask("getTransaction", &r, id, map[string]any{"encoding": "base64", "commitment": "confirmed", "maxSupportedTransactionVersion": 0}); err != nil {
		return 0, err
	}
	if r == nil || len(r.Transaction) == 0 {
		return 0, errQuiet
	}
	raw, err := base64.StdEncoding.DecodeString(r.Transaction[0])
	if err != nil {
		return 0, err
	}
	t, err := readSolTx(raw)
	if err != nil || t.id != id {
		return 0, nil // not one a Castlekeep wallet makes
	}
	me, err := parseSolAddr(addr)
	if err != nil {
		return 0, err
	}
	program, head := solSystem, []byte{2, 0, 0, 0} // System: transfer
	if e.dollars {
		p, err := e.solProgram()
		if err != nil {
			return 0, err
		}
		program, head, me = solToken, []byte{3}, p.dollarsOf(me) // Token: transfer
	}
	var units uint64
	for _, s := range t.steps {
		if s.program >= len(t.keys) || t.keys[s.program] != program || len(s.accts) < 2 || s.accts[1] >= len(t.keys) || t.keys[s.accts[1]] != me ||
			len(s.data) != len(head)+8 || string(s.data[:len(head)]) != string(head) {
			continue
		}
		if n := units + binary.LittleEndian.Uint64(s.data[len(head):]); n >= units && n < 1<<62 {
			units = n
		}
	}
	if e.dollars {
		return int64(units), nil
	}
	return fromWei(lamportsWei(units)), nil
}
