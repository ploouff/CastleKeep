package wallet

import (
	"castlekeep-console/door"
)

// Call sends a request to the exchange, signed with the wallet's account key.
func (w *Wallet) Call(path string, req, resp any) error {
	if err := w.quietErr(); err != nil {
		return err // it didn't answer the last time (wallet/exchanges.go)
	}
	var client door.Asker = door.HttpClient
	if w.many.Load() {
		client = ManyClient
	}
	if w.ExchHere != nil {
		client = w.ExchHere
	}
	err := door.CallHeaders("the exchange", client, w.URL(), path, req, resp, door.SignedHeaders(w.Account, w.AcctKey))
	w.heard(err)
	w.heardShow(err)
	w.Reads.Sent(path)
	return err
}

// Look is call for what the page shows (prices, cash, order books): an
// answer is reused for a moment (readCache, door/limits.go).
func (w *Wallet) Look(path string, req, resp any) error {
	w.firstReads()
	return w.Reads.look(path, req, resp, func() error { return w.Call(path, req, resp) }, w.AskPage)
}
