package exchange

import (
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

type XVaultView struct {
	ID, Account, Chain, Status string
	UserSats, ExchSats         int64
	States                     int
	Events                     []string
}
type XChainView struct {
	ID, Ticker, Mode string
	Price, Wallet    int64
	Address          string // public test networks: where to send coins to the exchange's wallet
	Name, Color      string // for the admin page's coin icons
	Badge            string
	Note             string // public test networks: setting up the contract
	Explorer         string // public test networks: the block explorer, for a link to Address
	Faucet           string // public test networks: a faucet to get more (FaucetFor), if there is one
}

type XStateResp struct {
	Name     string // the exchange's own (exchange/list.go)
	Chains   []XChainView
	Vaults   []XVaultView
	Books    []XBookView
	Starter  *XStarterView      `json:",omitempty"` // public test networks: starter coins (exchange/starter.go)
	Maker    *XMakerView        `json:",omitempty"` // the exchange's own quotes and moving prices (exchange/maker.go)
	Fees     *XFeesView         // what it takes on a trade (exchange/fee.go)
	Reserves *XReservesView     `json:",omitempty"` // proof of reserves (exchange/reserves.go)
	Prices   *XPricesView       `json:",omitempty"` // real-world or test prices (exchange/chart_prices.go)
	Daily    string             `json:",omitempty"` // its daily copies (store/save_daily.go)
	Announce *talk.Announcement `json:",omitempty"` // its message to the wallets (exchange/announce.go)
	Contact  string             `json:",omitempty"` // who runs the server, for the privacy page and the terms
}

func (x *Exchange) Info(r talk.InfoReq) (talk.InfoResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	note := x.priceNote(r.Chain, time.Now())
	if xe := x.EVM[r.Chain]; xe != nil {
		xe.wanted = true
	}
	c := x.coin(r.Chain)
	if c == nil {
		return talk.InfoResp{}, basics.UserErr("Unknown chain.")
	}
	return talk.InfoResp{Price: c.Price, Mode: c.Mode, Live: x.FeedLive(r.Chain), Note: note, Spare: c.Spare, Fee: x.feeOn(r.Chain, false), FeeBook: x.feeOn(r.Chain, true)}, nil
}

func (x *Exchange) State(talk.Empty) (XStateResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	out := XStateResp{Name: x.name}
	for id, xc := range x.Chains {
		var bal int64
		for _, u := range xc.Coins {
			if a, ok := xc.C.Unspent(u.Op); ok {
				bal += a
			}
		}
		cv := XChainView{ID: id, Ticker: xc.Cfg.Info.Ticker, Mode: xc.Mode, Price: xc.Price, Wallet: bal,
			Name: xc.Cfg.Info.Name, Color: xc.Cfg.Info.Color, Badge: xc.Cfg.Info.Badge}
		if xc.Cfg.Network == "signet" {
			cv.Address, cv.Explorer, cv.Faucet = nodes.Address(xc.Pay, &xc.Cfg.Params), nodes.SignetExplorer, nodes.FaucetFor[id]
		}
		out.Chains = append(out.Chains, cv)
	}
	sort.Slice(out.Chains, func(i, j int) bool { return out.Chains[i].ID < out.Chains[j].ID })
	for _, v := range x.Vaults {
		if len(v.States) == 0 {
			continue
		}
		st := "open"
		if v.Closed != "" {
			st = v.Closed
		} else if v.Exiting {
			st = "exiting"
		}
		l := v.Latest()
		out.Vaults = append(out.Vaults, XVaultView{v.id, v.Account, v.Chain, st, l.UserSats, l.ExchSats, len(v.States), basics.LastOf(v.Events, 3)})
	}
	x.ethAdminView(&out)
	sort.SliceStable(out.Chains, func(i, j int) bool { return nodes.ChainOrder(out.Chains[i].ID) < nodes.ChainOrder(out.Chains[j].ID) })
	x.bookAdminView(&out)
	x.starterAdminView(&out)
	out.Maker = x.MakerView()
	out.Fees = x.FeesView(time.Now())
	rv := x.reservesAdmin()
	out.Reserves = &rv
	out.Prices = x.pricesView(time.Now())
	out.Daily = strings.TrimSpace(x.PutBackNote() + " " + x.Daily.View(x.File))
	out.Announce, out.Contact = x.notice, x.contact
	sort.Slice(out.Vaults, func(i, j int) bool { return out.Vaults[i].ID < out.Vaults[j].ID })
	return out, nil
}
