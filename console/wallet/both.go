package wallet

// What the page's two wallet engines (wallet/programs.go for Bitcoin and
// Litecoin, wallet/programs_eth.go for the others) do in the same way, kept in
// one place so a fix can't reach only one of them. Test networks only.

import (
	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

// bothDo does the page's actions that are the same for every coin.
func (w *Wallet) bothDo(id, ticker string, r talk.ActionReq) (ok string, err error) {
	switch r.Action {
	case "cash":
		if _, err = w.AddCash(); err == nil {
			ok = "Added $10,000 of test cash on the exchange"
		}
	case "mode":
		if err = w.Admin(id, r.Mode, 0); err == nil {
			ok = "Exchange is now " + r.Mode
		}
	case "price":
		err = w.Admin(id, "", r.Price)
	case "watchtower":
		w.watchtowerOn(r.On)
		ok = map[bool]string{true: "Your watchtower is on", false: "Your watchtower is off"}[r.On]
	case "steal":
		err = basics.UserErr("In the separate programs the exchange's keys live in the exchange server, so the wallet can't make it try. The one-program console has this demo.")
	default:
		var handled bool
		if ok, err, handled = w.buyAction(id, ticker, r); !handled {
			err = basics.UserErr("Unknown action.")
		}
	}
	return ok, err
}

// bothSend is the page's Send, with what to say about when it confirms.
func (w *Wallet) bothSend(id, ticker string, r talk.ActionReq, when string) (string, error) {
	q, err := w.Send(SendReq{Chain: id, Address: r.Address, Sats: r.Sats, All: r.All, Pays: r.Pays, Trust: r.Trust, Text: r.Text, Tell: r.Tell, Code: r.Code}, true)
	if err != nil {
		return "", err
	}
	return SendText(q, ticker, when), nil
}

// bothDone writes down how an action went: in the coin's log on the page, and
// in the wallet's history. before is your side of the vault before it, got the
// starter coins that came.
func (w *Wallet) bothDone(l *basics.EventLog, height int64, id string, r talk.ActionReq, ok string, err error, before, got int64) error {
	if err != nil {
		l.Add(height, "bad", map[bool]string{true: "Not finished yet", false: "Refused"}[IsUnfinished(err)], err.Error(), "")
		return err
	}
	if ok != "" {
		l.Add(height, "ok", ok, "", "")
	}
	switch r.Action {
	case "lock", "capacity":
		w.NoteEvent(r.Action, id, r.Sats, 0)
	case "settle", "exit", "claim":
		w.NoteEvent(r.Action, id, before, 0)
		w.buyOver(id, r.Action)
	case "starter":
		w.NoteEvent("starter", id, got, 0)
	}
	return nil
}

// bothSnapshot is the part of the page's snapshot that comes from the
// exchange and the wallet, not from the coin's own chain. The caller doesn't
// hold the wallet's lock, except for bothLocked.
func (w *Wallet) bothSnapshot(id string, info talk.ChainInfo, public bool) talk.Snapshot {
	s := talk.Snapshot{Chain: info, Available: true, Ready: true, Progress: "Ready", Watchtower: w.WT, HasUserWT: true, Txs: []*talk.TxInfo{}, Exchange: w.URL(), CanSend: true}
	var r talk.InfoResp
	if err := w.Look("/v1/info", talk.InfoReq{Chain: id}, &r); err == nil {
		s.Price, s.Mode, s.PriceLive, s.PriceNote = r.Price, r.Mode, r.Live, r.Note
		if s.Fee, s.FeeBook = r.Fee, r.FeeBook; basics.IsUSD(id) {
			s.Fee, s.FeeBook = 0, 0
		}
	} else {
		s.ExchDown = w.downText(err)
	}
	var cr talk.CashResp
	if w.Look("/v1/cashbalance", talk.CashReq{Account: w.Account}, &cr) == nil {
		s.CashCents = cr.CashCents
	}
	s.Who, s.Book = w.Name, w.BookSnapshot(id)
	if !basics.IsUSD(id) {
		s.Starter = w.StarterView(id, public)
	}
	return s
}

// bothLocked is the rest of it, under the wallet's lock.
func (w *Wallet) bothLocked(s *talk.Snapshot, id string) {
	s.Tower, s.Unfinished = w.TowerNote(id), w.UnfinishedNote(id)
	s.CanBuy, s.Buy = true, w.BuyView(id)
}
