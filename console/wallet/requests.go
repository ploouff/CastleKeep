package wallet

// Payment links, and seeing who paid you.
//
// A link asks somebody for a payment: #/pay?to=plouf&coin=eth&amount=0.01.
// It only fills in the Wallet page's Send box; whoever opens it still checks
// and presses Send. A link made by an account that takes payments by username
// (wallet/friends.go) carries that wallet's check code, so the payer's wallet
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
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

const (
	noteKeep     = 7 * 24 * time.Hour
	NoteWaitMost = 100 // notes a wallet keeps about payments it can't see yet
	NoteLooks    = 10  // payments looked for in one round
)

var InboxEvery = 30 * time.Second // (tests set it)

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
	user, session, url, _, err := w.First().AcctSession()
	if err != nil {
		return
	}
	told := ""
	p.tell = func(tx string) {
		if tx == "" || tx == told {
			return
		}
		told, p.lost = tx, ""
		err := door.CallAs("the watchtower", noteClient, url, "/v1/account/paid", talk.AcctPaidReq{User: user, Session: session, To: p.user, Note: talk.PayNote{Chain: chain, Tx: tx, Text: p.text}}, nil)
		if err != nil {
			p.lost = "The server couldn't be told who it's from, so " + p.user + " sees the coins but not your name."
		}
	}
}

// sending writes a payment into the history just before it goes out, and
// leaves its note (w.mu held). It answers how to take it out of the history.
func (w *Wallet) sending(q SendQuote, tx string) func() {
	e := HEntry{Kind: "send", Chain: q.Chain, Sats: q.Sats, Note: q.Address, Who: q.Who, Tx: tx}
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
	w.Mu.Lock()
	b, p := w.KeptCopy, &w.Paid
	if w.main != nil || !p.On || p.reading || b == nil || b.User == "" || time.Now().Before(p.look) {
		w.Mu.Unlock()
		return
	}
	p.reading, p.look = true, time.Now().Add(InboxEvery)
	got := p.Got
	w.Mu.Unlock()
	go func() {
		defer func() {
			w.Mu.Lock()
			w.Paid.reading = false
			w.Mu.Unlock()
		}()
		user, session, url, _, err := w.AcctSession()
		if err != nil {
			return
		}
		var r talk.AcctInboxResp
		if err := BackupCall(url, "/v1/account/inbox", talk.AcctInboxReq{User: user, Session: session, Got: got}, &r); err == nil {
			w.TakeNotes(r.Notes)
		}
		w.LookAtNotes()
	}()
}

// TakeNotes keeps new notes until their payments are seen.
func (w *Wallet) TakeNotes(list []talk.PayNote) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	p, was := &w.Paid, w.Paid.Got
	for _, n := range list {
		n.Text = basics.ShortText(n.Text, talk.PayTextMost)
		if _, err := basics.AcctUser(n.From); n.ID <= p.Got || err != nil || !rules.CardWord(n.Chain, 16) || !rules.CardWord(n.Tx, 100) {
			continue
		}
		p.Got = n.ID
		if w.noted(n) {
			continue // the first note about a payment counts
		}
		// Notes about payments that never come mustn't keep out the others'.
		from, first := 0, 0
		for i, o := range p.Wait {
			if o.From == n.From {
				if from++; from == 1 {
					first = i
				}
			}
		}
		if from < talk.NotesFrom {
			first = 0
		}
		if from >= talk.NotesFrom || len(p.Wait) >= NoteWaitMost {
			p.Wait = append(p.Wait[:first:first], p.Wait[first+1:]...)
		}
		n.At, n.Next = time.Now().Unix(), time.Time{}
		p.Wait = append(p.Wait, n)
	}
	if p.Got != was {
		w.SaveNow() // only then the watchtower may forget them
	}
}

// noted: there's a note about this payment already (w.mu held).
func (w *Wallet) noted(n talk.PayNote) bool {
	for _, o := range w.Paid.Wait {
		if o.Chain == n.Chain && strings.EqualFold(o.Tx, n.Tx) {
			return true
		}
	}
	for _, e := range w.Hist {
		if e.Kind == "got" && e.Chain == n.Chain && strings.EqualFold(e.Tx, n.Tx) {
			return true
		}
	}
	return false
}

// LookAtNotes looks for the payments on the chains: a new one every round, one
// that doesn't come less and less often. The wallet can do other things
// between two of them.
func (w *Wallet) LookAtNotes() {
	for i := 0; i < NoteLooks && w.lookAtNote(); i++ {
	}
}

func (w *Wallet) lookAtNote() bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for i, n := range w.Paid.Wait {
		if time.Now().Before(n.Next) {
			continue
		}
		sats, over := w.Arrived(n.Chain, n.Tx)
		age := time.Since(time.Unix(n.At, 0))
		if sats <= 0 && !over && age < noteKeep {
			w.Paid.Wait[i].Next = time.Now().Add(max(InboxEvery, min(age/4, time.Hour)))
			return true
		}
		w.Paid.Wait = append(w.Paid.Wait[:i:i], w.Paid.Wait[i+1:]...)
		if sats > 0 {
			w.addHist(HEntry{Kind: "got", Chain: n.Chain, Sats: sats, Who: n.From, Text: n.Text, Tx: n.Tx})
			text := fmt.Sprintf("%s sent you %s", n.From, basics.FmtCoin(sats, w.tickerOf(n.Chain)))
			if n.Text != "" {
				text += ": " + n.Text
			}
			w.notify(n.Chain, text)
		}
		w.Keep()
		return true
	}
	return false
}

// Arrived is how much a transaction in a block paid this wallet, as its own
// node tells it; 0 when it isn't there (yet). over: it is, and paid nothing
// here, or it failed (w.mu held).
func (w *Wallet) Arrived(chain, tx string) (sats int64, over bool) {
	if wc := w.Chains[chain]; wc != nil {
		id, err := chainhash.NewHashFromStr(tx)
		if err != nil {
			return 0, true
		}
		r, err := wc.C.RPC.GetRawTransactionVerbose(id)
		if err != nil || r == nil || r.Confirmations < 1 {
			return 0, false
		}
		raw, err := wc.C.RPC.GetRawTransaction(id)
		if err != nil || raw.MsgTx().TxHash() != *id {
			return 0, false
		}
		for _, o := range raw.MsgTx().TxOut {
			if wc.Ours(o.PkScript) {
				sats += o.Value
			}
		}
		return sats, sats == 0
	}
	we := w.EVM[chain]
	if we == nil || we.C == nil {
		return 0, false // that chain isn't running this time
	}
	switch we.C.Receipt(tx) {
	case 0:
		return 0, false
	case -1:
		return 0, true
	}
	if we.C.Sol != nil {
		sats, err := we.C.SolPaid(tx, we.Addr)
		return sats, err == nil && sats == 0
	}
	raw, err := we.C.Call("eth_getTransactionByHash", tx)
	var t struct{ Hash, To, Value, Input string }
	if err != nil || json.Unmarshal(raw, &t) != nil || !strings.EqualFold(t.Hash, tx) {
		return 0, false
	}
	if basics.IsUSD(chain) {
		// transfer(address,uint256) of the dollars, to this wallet
		in := strings.ToLower(t.Input)
		want := nodes.Calldata("transfer(address,uint256)", nodes.WordAddr(we.Addr))
		if we.C.Contract == "" {
			return 0, false
		}
		if !strings.EqualFold(t.To, nodes.TokenOf(we.C.Contract)) || !strings.HasPrefix(in, strings.ToLower(want)) || len(in) != len(want)+64 {
			return 0, true
		}
		sats = nodes.FromWei(nodes.HexBig("0x" + in[len(want):]))
	} else if strings.EqualFold(t.To, we.Addr) {
		sats = nodes.FromWei(nodes.HexBig(t.Value))
	}
	return sats, sats <= 0
}
