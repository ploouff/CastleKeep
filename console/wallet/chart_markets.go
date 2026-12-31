package wallet

// Markets: every coin's last 24 hours at once, for the page's markets list
// and the 24-hour change in its account bar (separate programs and the
// browser wallet). Made from the price candles (exchange/chart_prices.go).

import (
	"encoding/json"
	"slices"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

// Markets asks the exchange for every coin's last day (a page read, door/limits.go).
func (w *Wallet) Markets() (talk.MarketsResp, error) {
	var r talk.MarketsResp
	err := w.Look(talk.MarketsPath, talk.Empty{}, &r)
	return r, err
}

// MarketsAPI is the page's /api/markets.
func MarketsAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		m, err := w.Markets()
		if err != nil {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(rw).Encode(map[string]string{"error": err.Error()})
			return
		}
		door.WriteJSON(rw, m)
	}
}

// Favourite coins: kept in the wallet's file, so they come with an account to
// another device, and listed first in the markets list. /api/favourites: GET
// lists them, POST {Chain, On} adds or removes one.
type favouritesReq struct {
	Chain string
	On    bool
}

type FavouritesView struct {
	Favourites []string
	Error      string `json:",omitempty"`
}

func FavouritesAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		w.Mu.Lock()
		defer w.Mu.Unlock()
		var v FavouritesView
		if r.Method == http.MethodPost {
			var req favouritesReq
			if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10)).Decode(&req); err != nil {
				v.Error = "Bad request."
			} else if err := w.setFavourite(req.Chain, req.On); err != nil {
				v.Error = err.Error()
			}
		}
		v.Favourites = append([]string{}, w.Favs...)
		door.WriteJSON(rw, v)
	}
}

// setFavourite adds or removes a favourite coin (w.mu held).
func (w *Wallet) setFavourite(chain string, on bool) error {
	if nodes.ChainOrder(chain) == 100 {
		return basics.UserErr("Unknown coin.")
	}
	i := slices.Index(w.Favs, chain)
	switch {
	case on && i < 0:
		w.Favs = append(w.Favs, chain)
	case !on && i >= 0:
		w.Favs = slices.Delete(w.Favs, i, i+1)
	default:
		return nil
	}
	w.Keep()
	return nil
}
