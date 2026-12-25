package main

// All the wallet's open and waiting orders on every coin, for the page's
// "All your orders" panel (/api/orders), so nobody has to go through the coins
// one by one. It asks the exchange's order book only for the coins where the
// wallet has an order that may still be live (as orderNews does on every
// tick, so the answers usually come from the wallet's read cache,
// app_limits.go). Cancel and Edit on the page use the usual actions.

import (
	http "castlekeep-console/nethttp"
	"sort"
)

// MyOrder is one of the wallet's orders, with its coin.
type MyOrder struct {
	Chain string
	BookOrderView
	Ex     string `json:",omitempty"` // the exchange it's at (wallet_exchanges.go), and its name if there are several
	ExName string `json:",omitempty"`
}

// MyOrdersView is /api/orders' answer.
type MyOrdersView struct {
	Orders []MyOrder
	Unread []string `json:",omitempty"` // coins whose orders couldn't be read just now (the exchange didn't answer)
	Away   []string `json:",omitempty"` // with several exchanges: the ones that didn't answer
}

// MyOrders lists the wallet's open and waiting orders on every coin: by coin
// (in the pages' order), newest first. Not with w.mu held: it calls the exchange.
func (w *Wallet) MyOrders() MyOrdersView {
	all := w.everywhere()
	if len(all) == 1 {
		return w.myOrders()
	}
	v := MyOrdersView{Orders: []MyOrder{}}
	for _, e := range all {
		o, name := e.myOrders(), e.about().Name
		for i := range o.Orders {
			o.Orders[i].Ex, o.Orders[i].ExName = e.key, name
		}
		v.Orders = append(v.Orders, o.Orders...)
		if len(o.Unread) > 0 {
			v.Away = append(v.Away, name)
		}
	}
	return v
}

// myOrders is MyOrders at one exchange.
func (w *Wallet) myOrders() MyOrdersView {
	w.mu.Lock()
	on := map[string]bool{}
	for _, o := range w.orders {
		if o.Left > 0 && o.Seen != "filled" && o.Seen != "cancelled" {
			on[o.Chain] = true
		}
	}
	w.mu.Unlock()
	chains := make([]string, 0, len(on))
	for c := range on {
		chains = append(chains, c)
	}
	sort.Slice(chains, func(i, j int) bool { return chainOrder(chains[i]) < chainOrder(chains[j]) })
	v := MyOrdersView{Orders: []MyOrder{}}
	for _, chain := range chains {
		var b BookResp
		if err := w.look("/v1/book", BookReq{chain, w.Account}, &b); err != nil {
			v.Unread = append(v.Unread, chain)
			continue
		}
		b.Mine = append([]BookOrderView(nil), b.Mine...) // (look keeps the answer)
		w.mu.Lock()
		w.markDollars(b.Mine)
		w.mu.Unlock()
		var mine []MyOrder
		for _, m := range b.Mine {
			if m.Status == "open" || m.Status == "waiting" {
				mine = append(mine, MyOrder{Chain: chain, BookOrderView: m})
			}
		}
		sort.Slice(mine, func(i, j int) bool { return mine[i].ID > mine[j].ID })
		v.Orders = append(v.Orders, mine...)
	}
	return v
}

func myOrdersAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		writeJSON(rw, w.MyOrders())
	}
}
