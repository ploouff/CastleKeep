package wallet

import (
	"encoding/json"
	"strconv"

	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
)

const wTradesKeep = 200 // a wallet keeps its last trades for the chart

// Candles asks the exchange for a coin's candles and adds this wallet's own
// trades on that coin.
func (w *Wallet) Candles(chain, interval string, since int64) (talk.CandlesResp, error) {
	var r talk.CandlesResp
	if err := w.Look(talk.CandlesPath, talk.CandlesReq{Chain: chain, Interval: interval, Since: since}, &r); err != nil {
		return r, err
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	r.Mine = w.myTrades(chain) // wallet/history.go
	return r, nil
}

// CandlesAPI is the page's /api/candles?chain=&interval=&since=.
func CandlesAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
		c, err := w.Candles(q.Get("chain"), q.Get("interval"), since)
		if err != nil {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(rw).Encode(map[string]string{"error": err.Error()})
			return
		}
		door.WriteJSON(rw, c)
	}
}
