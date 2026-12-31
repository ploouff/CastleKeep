package wallet

// All the wallet's open and waiting orders on every coin, for the page's
// "All your orders" panel (/api/orders), so nobody has to go through the coins
// one by one. It asks the exchange's order book only for the coins where the
// wallet has an order that may still be live (as orderNews does on every
// tick, so the answers usually come from the wallet's read cache,
// door/limits.go). Cancel and Edit on the page use the usual actions.

import (
	"sort"

	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

// MyOrder is one of the wallet's orders, with its coin.
type MyOrder struct {
	Chain string
	talk.BookOrderView
	Ex     string `json:",omitempty"` // the exchange it's at (wallet/exchanges.go), and its name if there are several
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
	all := w.Everywhere()
	if len(all) == 1 {
		return w.myOrders()
	}
	v := MyOrdersView{Orders: []MyOrder{}}
	for _, e := range all {
		o, name := e.myOrders(), e.About().Name
		for i := range o.Orders {
			o.Orders[i].Ex, o.Orders[i].ExName = e.Key, name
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
	w.Mu.Lock()
	on := map[string]bool{}
	for _, o := range w.Placed {
		if o.Left > 0 && o.Seen != "filled" && o.Seen != "cancelled" {
			on[o.Chain] = true
		}
	}
	w.Mu.Unlock()
	chains := make([]string, 0, len(on))
	for c := range on {
		chains = append(chains, c)
	}
	nodes.SortChains(chains)
	v := MyOrdersView{Orders: []MyOrder{}}
	for _, chain := range chains {
		var b talk.BookResp
		if err := w.Look("/v1/book", talk.BookReq{Chain: chain, Account: w.Account}, &b); err != nil {
			v.Unread = append(v.Unread, chain)
			continue
		}
		b.Mine = append([]talk.BookOrderView(nil), b.Mine...) // (look keeps the answer)
		w.Mu.Lock()
		w.markDollars(b.Mine)
		w.Mu.Unlock()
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

func MyOrdersAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		door.WriteJSON(rw, w.MyOrders())
	}
}
