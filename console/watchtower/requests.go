package watchtower

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// known: the network has this transaction already (no lock held). An error
// says it couldn't find out.
func (t *Tower) known(chain, tx string) (bool, error) {
	t.Mu.Lock()
	tc, te := t.Chains[chain], t.EVM[chain]
	t.Mu.Unlock()
	switch {
	case tc != nil:
		id, err := chainhash.NewHashFromStr(tx)
		if err != nil {
			return false, err
		}
		_, err = tc.C.RPC.GetRawTransaction(id)
		var no *btcjson.RPCError
		if errors.As(err, &no) {
			return false, nil
		}
		return err == nil, err
	case te != nil && te.C.Sol != nil:
		var r struct{ Value []json.RawMessage }
		err := te.C.Sol.Node.Ask("getSignatureStatuses", &r, []string{tx}, map[string]bool{"searchTransactionHistory": true})
		return len(r.Value) > 0 && string(r.Value[0]) != "null", err
	case te != nil && !te.Public:
		return false, nil // (a chain on this computer, whose node signs and says the id afterwards)
	case te != nil:
		raw, err := te.C.Call("eth_getTransactionByHash", tx)
		return err == nil && string(raw) != "null", err
	}
	return false, errors.New("the watchtower isn't on that chain")
}

func (t *Tower) AcctPaid(r talk.AcctPaidReq) (talk.Empty, error) {
	if !rules.CardWord(r.Note.Chain, 16) || !rules.CardWord(r.Note.Tx, 100) {
		return talk.Empty{}, basics.UserErr("That isn't a payment.")
	}
	if err := t.mayPay(r); err != nil {
		return talk.Empty{}, err
	}
	if was, err := t.known(r.Note.Chain, r.Note.Tx); err != nil {
		return talk.Empty{}, basics.UserErr("The server couldn't look at that chain just now.")
	} else if was {
		return talk.Empty{}, basics.UserErr("That payment is on the network already. A note about it has to come first.")
	}
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return talk.Empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return talk.Empty{}, a.elsewhere(r.Session)
	}
	who, err := basics.AcctUser(r.To)
	if err != nil {
		return talk.Empty{}, err
	}
	n := r.Note
	b := t.Accounts[who]
	if b != nil {
		b.touched = true
	}
	if b == nil || b.Card == nil || who == key {
		return talk.Empty{}, basics.UserErr("%s doesn't take payments by username.", strings.TrimSpace(r.To))
	}
	from := 0
	for _, o := range b.Notes {
		if o.Chain == n.Chain && o.Tx == n.Tx {
			if o.From == a.User {
				return talk.Empty{}, nil // it has it already
			}
			return talk.Empty{}, basics.UserErr("There's a note about that payment already.")
		}
		if o.From == a.User {
			from++
		}
	}
	if from >= talk.NotesFrom || len(b.Notes) >= talk.NotesMost {
		return talk.Empty{}, basics.LimitErr(b.User + " hasn't collected the notes about earlier payments yet.")
	}
	b.NoteSeq++
	b.Notes = append(b.Notes, talk.PayNote{ID: b.NoteSeq, From: a.User, Chain: n.Chain, Tx: n.Tx, Text: basics.ShortText(n.Text, talk.PayTextMost), At: time.Now().Unix()})
	t.Save()
	return talk.Empty{}, nil
}

// mayPay checks who's asking before the nodes are asked anything.
func (t *Tower) mayPay(r talk.AcctPaidReq) error {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return err
	}
	if !a.sessionOK(r.Session) {
		return a.elsewhere(r.Session)
	}
	if t.IsShared && t.guard != nil && !t.guard.Finds.Allow(key) {
		return basics.LimitErr("Too many payments in a row. Try again in a few minutes.")
	}
	return nil
}

func (t *Tower) AcctInbox(r talk.AcctInboxReq) (talk.AcctInboxResp, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return talk.AcctInboxResp{}, err
	}
	if !a.sessionOK(r.Session) {
		return talk.AcctInboxResp{}, a.elsewhere(r.Session)
	}
	var left []talk.PayNote
	for _, n := range a.Notes {
		if n.ID > r.Got {
			left = append(left, n)
		}
	}
	if len(left) != len(a.Notes) {
		a.Notes = left
		t.Save()
	}
	return talk.AcctInboxResp{Notes: append([]talk.PayNote(nil), left...)}, nil
}
