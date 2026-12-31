package wallet

// Price alerts (separate programs and the browser wallet), kept in the
// wallet's own file, so they go wherever the wallet goes: a backup, or an
// account signed in on another device. The page checks them against the
// prices it shows, as before, and tells the wallet when one went off; the
// wallet says whether that call was the one that took it off the list, so
// two pages of the same wallet don't both say so.

import (
	"encoding/json"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
)

// WAlert is one price alert: tell me when Chain's price rises (Up) or falls to Price.
type WAlert struct {
	ID     string
	Chain  string
	Ticker string
	Price  int64 // millionths of a dollar (basics/price.go)
	Up     bool
}

// wAlertDone is an alert that went off, for the page's list.
type wAlertDone struct {
	Msg string
	At  int64 // Unix milliseconds
}

const (
	alertsMost     = 20 // alerts waiting
	alertsDoneKeep = 5  // ones that went off, kept for the list
)

// AlertsView is the page's /api/alerts.
type AlertsView struct {
	Alerts []WAlert
	Done   []wAlertDone
	Fired  bool   `json:",omitempty"` // op "fired": this call took the alert off the list
	Error  string `json:",omitempty"`
}

// alertsReq is what the page posts: op "add" (Alert), "remove" (ID), "fired"
// (ID, Msg), or "import" (Alerts, Done: alerts the page kept in the browser
// before they were kept in the wallet).
type alertsReq struct {
	Op     string
	Alert  WAlert
	ID     string
	Msg    string
	Alerts []WAlert
	Done   []wAlertDone
}

func (w *Wallet) alertsView() AlertsView {
	return AlertsView{Alerts: append([]WAlert{}, w.alerts...), Done: append([]wAlertDone{}, w.alertsDone...)}
}

// alertsDo runs one of the page's changes (w.mu held).
func (w *Wallet) alertsDo(r alertsReq) (fired bool, err error) {
	ok := func(a WAlert) bool {
		return a.ID != "" && len(a.ID) <= 40 && a.Chain != "" && len(a.Ticker) <= 12 && basics.PriceOK(a.Price) == nil
	}
	switch r.Op {
	case "add":
		switch {
		case !ok(r.Alert):
			return false, basics.UserErr("That alert isn't right: pick a coin and a price.")
		case len(w.alerts) >= alertsMost:
			return false, basics.UserErr("That's %d alerts already: remove one first.", alertsMost)
		}
		w.alerts = append(w.alerts, r.Alert)
	case "remove":
		w.alerts = dropAlert(w.alerts, r.ID)
	case "fired":
		n := len(w.alerts)
		w.alerts = dropAlert(w.alerts, r.ID)
		if fired = len(w.alerts) < n; fired {
			w.alertsDone = keepDone(append(w.alertsDone, wAlertDone{strings.TrimSpace(r.Msg), time.Now().UnixMilli()}))
		}
	case "import":
		for _, a := range r.Alerts {
			if ok(a) && len(w.alerts) < alertsMost && len(dropAlert(w.alerts, a.ID)) == len(w.alerts) {
				w.alerts = append(w.alerts, a)
			}
		}
		w.alertsDone = keepDone(append(r.Done, w.alertsDone...))
	default:
		return false, basics.UserErr("Unknown alert action.")
	}
	w.Keep()
	return fired, nil
}

func dropAlert(as []WAlert, id string) []WAlert {
	out := as[:0:0]
	for _, a := range as {
		if a.ID != id {
			out = append(out, a)
		}
	}
	return out
}

func keepDone(d []wAlertDone) []wAlertDone {
	if len(d) > alertsDoneKeep {
		d = d[len(d)-alertsDoneKeep:]
	}
	for i := range d {
		if len(d[i].Msg) > 300 {
			d[i].Msg = d[i].Msg[:300]
		}
	}
	return d
}

// AlertsAPI is the page's /api/alerts: GET lists them, POST changes them.
func AlertsAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		w.Mu.Lock()
		defer w.Mu.Unlock()
		var out AlertsView
		if r.Method == http.MethodPost {
			var req alertsReq
			if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 64<<10)).Decode(&req); err != nil {
				out.Error = "Bad request."
			} else if fired, err := w.alertsDo(req); err != nil {
				out.Error = err.Error()
			} else {
				out.Fired = fired
			}
		}
		v := w.alertsView()
		v.Fired, v.Error = out.Fired, out.Error
		door.WriteJSON(rw, v)
	}
}
