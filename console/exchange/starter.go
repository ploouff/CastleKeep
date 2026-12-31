package exchange

// Starter coins (separate programs, public test networks): a new wallet can
// ask the exchange once per network for a small amount of test coins, paid
// from the exchange's own wallet, instead of hunting for a faucet. The
// operator sets the amount for each network on the exchange's admin page; it
// starts off (0).
//
// Limits, so one person can't empty the exchange's wallet:
//   - once per wallet (account) on each network;
//   - at most StarterPerAddress wallets from one internet connection a day;
//   - at most the operator's number of wallets a day on each network.
//
// What was given is saved in the exchange's file, so a restart doesn't reset
// the limits. Only a hash of each connection's address is kept. Test
// networks only. Not audited.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

const (
	StarterPerAddress = 3  // wallets one internet connection can get starter coins for in a day
	StarterPerDayDef  = 10 // wallets a day on each network, until the operator changes it

	starterGasRoom = 100_000 // EVM: kept back for the exchange's own gas (0.001)
	starterDayMost = 1000    // the most wallets a day the operator can set
)

const starterMost = basics.Unit // the most the operator can set per wallet (1 coin)

// starterSalt scrambles internet addresses (AddrHash). It's made anew each time
// the program starts and never saved.
var starterSalt = string(basics.Random(16))

// starterCfg is the exchange's starter-coins setting and what it gave.
type starterCfg struct {
	Sats   map[string]int64 // per chain; 0 or missing: off
	PerDay int              // wallets a day on each network
	Given  []starterGift
	day    string // starterTrim's last
}

// StarterTrim forgets the addresses of the days before (x.mu held).
func (x *Exchange) StarterTrim(day string) {
	if x.Starter.day == day {
		return
	}
	x.Starter.day = day
	for i := range x.Starter.Given {
		if x.Starter.Given[i].Day != day {
			x.Starter.Given[i].Addr = ""
		}
	}
}

// starterGift is one payment. Addr is a hash of the connection's address
// ("" for a program on the same computer): it's needed until the day is over,
// so it isn't saved, and goes then (starterTrim).
type starterGift struct {
	Chain, Account, Day, Tx string
	Addr                    string `json:"-"`
	Sats                    int64
}

// StarterSetReq changes the setting (admin page). A nil field is left as it is.
type StarterSetReq struct {
	Chain  string
	Sats   *int64 `json:",omitempty"`
	PerDay *int   `json:",omitempty"`
}

// The admin page's view.
type XStarterView struct {
	PerDay, PerAddress int
	Chains             []XStarterChain
}
type XStarterChain struct {
	ID, Name, Ticker string
	Sats             int64
	Today, Total     int
}

func AddrHash(addr string) string {
	if addr == "" {
		return ""
	}
	h := sha256.Sum256([]byte(starterSalt + addr))
	return hex.EncodeToString(h[:8])
}

// starterChain says whether chain can have starter coins, and its name and
// ticker (x.mu held).
func (x *Exchange) starterChain(chain string) (name, ticker string, ok bool) {
	if basics.IsUSD(chain) {
		return "", "", false
	}
	if xe := x.EVM[chain]; xe != nil {
		c, _ := nodes.EVMByID(chain)
		if xe.C.Public {
			return c.NetName(), xe.Ticker, true
		}
		return nodes.EVMName(chain), xe.Ticker, nodes.StarterLocal
	}
	if xc := x.Chains[chain]; xc != nil {
		return xc.Cfg.Info.Name, xc.Cfg.Info.Ticker, xc.Cfg.Network == "signet" || nodes.StarterLocal
	}
	return "", "", false
}

func (x *Exchange) starterPerDay() int {
	if x.Starter.PerDay <= 0 {
		return StarterPerDayDef
	}
	return x.Starter.PerDay
}

// starterGot: the account already had its starter coins on chain.
func (x *Exchange) starterGot(acct, chain string) bool {
	for _, g := range x.Starter.Given {
		if g.Chain == chain && g.Account == acct {
			return true
		}
	}
	return false
}

// StarterToday counts the wallets given starter coins on chain today.
func (x *Exchange) StarterToday(chain string) int {
	n, d := 0, basics.Today()
	for _, g := range x.Starter.Given {
		if g.Chain == chain && g.Day == d {
			n++
		}
	}
	return n
}

// StarterInfo tells a wallet whether starter coins are on offer for it.
func (x *Exchange) StarterInfo(r talk.StarterInfoReq) (talk.StarterInfoResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	name, _, ok := x.starterChain(r.Chain)
	sats := x.Starter.Sats[r.Chain]
	if !ok || sats <= 0 {
		return talk.StarterInfoResp{}, nil
	}
	if x.starterGot(r.Account, r.Chain) {
		return talk.StarterInfoResp{Sats: sats, Got: true}, nil
	}
	resp := talk.StarterInfoResp{Sats: sats}
	if x.StarterToday(r.Chain) >= x.starterPerDay() {
		resp.Note = fmt.Sprintf("Today's starter coins on %s have all been given out. Try again tomorrow, or use a faucet.", name)
	}
	return resp, nil
}

// StarterGive pays a wallet its starter coins. addr is the request's
// internet address (AddrOf).
func (x *Exchange) StarterGive(r talk.StarterReq, addr string) (talk.StarterResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	name, ticker, ok := x.starterChain(r.Chain)
	if !ok {
		if name == "" {
			return talk.StarterResp{}, basics.UserErr("Unknown chain.")
		}
		return talk.StarterResp{}, basics.UserErr("Starter coins are only for public test networks. On this private test chain, use \"Get 1 test %s\".", ticker)
	}
	sats := x.Starter.Sats[r.Chain]
	if sats <= 0 {
		return talk.StarterResp{}, basics.UserErr("This server doesn't give starter coins on %s. Get some from a faucet instead.", name)
	}
	if x.starterGot(r.Account, r.Chain) {
		return talk.StarterResp{}, basics.UserErr("Your wallet already had its starter coins on %s. Each wallet gets them once on each network.", name)
	}
	if x.StarterToday(r.Chain) >= x.starterPerDay() {
		return talk.StarterResp{}, basics.UserErr("Today's starter coins on %s have all been given out. Try again tomorrow, or use a faucet.", name)
	}
	h, d := AddrHash(addr), basics.Today()
	x.StarterTrim(d)
	if h != "" {
		wallets := map[string]bool{}
		for _, g := range x.Starter.Given {
			if g.Addr == h && g.Day == d {
				wallets[g.Account] = true
			}
		}
		if !wallets[r.Account] && len(wallets) >= StarterPerAddress {
			return talk.StarterResp{}, basics.LimitErr(fmt.Sprintf("Starter coins have already gone to %d wallets from your internet connection today. Try again tomorrow, or use a faucet.", StarterPerAddress))
		}
	}
	return x.payOut(r.Chain, r.Script, r.Addr, sats, "starter coins", func(p talk.StarterResp) func() {
		given := x.Starter.Given
		x.Starter.Given = append(given[:len(given):len(given)], starterGift{Chain: r.Chain, Account: r.Account, Addr: h, Day: d, Tx: p.Tx, Sats: sats})
		return func() { x.Starter.Given = given }
	})
}

// StarterSet changes the setting (admin page).
func (x *Exchange) StarterSet(r StarterSetReq) (talk.Empty, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if r.Sats != nil {
		name, ticker, ok := x.starterChain(r.Chain)
		if !ok {
			if name == "" {
				return talk.Empty{}, basics.UserErr("Unknown chain.")
			}
			return talk.Empty{}, basics.UserErr("Starter coins are only for public test networks.")
		}
		if *r.Sats < 0 || *r.Sats > starterMost {
			return talk.Empty{}, basics.UserErr("Set between 0 (off) and %s.", basics.FmtCoin(starterMost, ticker))
		}
		if x.Starter.Sats == nil {
			x.Starter.Sats = map[string]int64{}
		}
		x.Starter.Sats[r.Chain] = *r.Sats
	}
	if r.PerDay != nil {
		if *r.PerDay < 1 || *r.PerDay > starterDayMost {
			return talk.Empty{}, basics.UserErr("Set between 1 and %d wallets a day.", starterDayMost)
		}
		x.Starter.PerDay = *r.PerDay
	}
	x.Save()
	return talk.Empty{}, nil
}

// starterAdminView adds the setting to the admin page's data (x.mu held).
func (x *Exchange) starterAdminView(out *XStateResp) {
	v := &XStarterView{PerDay: x.starterPerDay(), PerAddress: StarterPerAddress}
	for _, c := range out.Chains {
		name, ticker, ok := x.starterChain(c.ID)
		if !ok {
			continue
		}
		sc := XStarterChain{ID: c.ID, Name: name, Ticker: ticker, Sats: x.Starter.Sats[c.ID], Today: x.StarterToday(c.ID)}
		for _, g := range x.Starter.Given {
			if g.Chain == c.ID {
				sc.Total++
			}
		}
		v.Chains = append(v.Chains, sc)
	}
	if len(v.Chains) > 0 {
		out.Starter = v
	}
}

// ------------------------------------------------------------------ saving

type starterRec struct {
	Sats   map[string]int64 `json:",omitempty"`
	PerDay int              `json:",omitempty"`
	Given  []starterGift    `json:",omitempty"`
}

func (x *Exchange) StarterRecord() *starterRec {
	if len(x.Starter.Sats) == 0 && x.Starter.PerDay == 0 && len(x.Starter.Given) == 0 {
		return nil
	}
	return &starterRec{Sats: maps.Clone(x.Starter.Sats), PerDay: x.Starter.PerDay, Given: x.Starter.Given}
}

func (x *Exchange) starterLoad(r *starterRec) {
	if r == nil {
		return
	}
	x.Starter = starterCfg{Sats: r.Sats, PerDay: r.PerDay, Given: r.Given}
}

// ------------------------------------------------------------------ the wallet

// starterHandler is /v1/starter: it needs the request's address for the
// per-connection limit, so it isn't a plain handle().
func (x *Exchange) starterHandler() http.Handler {
	return authedH[talk.StarterReq](x, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		door.Handle(func(q talk.StarterReq) (talk.StarterResp, error) { return x.StarterGive(q, door.AddrOf(r)) })(w, r)
	}))
}
