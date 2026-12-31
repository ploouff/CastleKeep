package wallet

import (
	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

// WalletEngine lets the page drive the separate wallet program: one for every
// coin, whatever its network. What a network does its own way is behind pageNet:
// BTCPage in wallet/programs.go, evmPage in wallet/programs_eth.go.
//
// Test networks only. Not audited.

type WalletEngine struct {
	w      *Wallet
	ID     string
	Coin   talk.ChainInfo
	Chains string // the chains program's address
	net    pageNet
	basics.EventLog
	copied   int       // vault events already copied into the log
	copiedOf *heldBase // whose Events they are
}

type pageNet interface {
	height() int64
	public() bool                               // blocks come by themselves
	soon() string                               // how what was just sent gets into a block
	starters() string                           // the same, for starter coins
	faucet() (string, error)                    // test coins (locally), or a look for coins that arrived
	mine(r talk.ActionReq) (string, error)      // on a local chain
	lock(r talk.ActionReq) (string, error)      // into a new vault
	own(r talk.ActionReq) (string, error, bool) // actions only this network has (false: it's none of them)
	look() talk.Snapshot
}

func NewWalletEngine(w *Wallet, id string, info talk.ChainInfo, chains string) *WalletEngine {
	e := &WalletEngine{w: w, ID: id, Coin: info, Chains: chains}
	if nodes.IsEVM(id) {
		e.net = &evmPage{WalletEngine: e}
	} else {
		e.net = &BTCPage{WalletEngine: e}
	}
	return e
}

func (e *WalletEngine) Info() talk.ChainInfo     { return e.Coin }
func (e *WalletEngine) Start()                   {}
func (e *WalletEngine) Stop()                    {}
func (e *WalletEngine) UseAccount(*talk.Account) {}
func (e *WalletEngine) Snapshot() talk.Snapshot  { return e.net.look() }

func (e *WalletEngine) coins(sats int64) string { return basics.FmtCoin(sats, e.Coin.Ticker) }

func (e *WalletEngine) Do(r talk.ActionReq) error {
	w := e.w
	defer w.Save()
	var before, got int64 // for the history (wallet/history.go)
	switch r.Action {
	case "settle", "exit", "claim":
		w.with(e.ID, func(v heldVault) error { before, _ = v.yours(); return nil })
	}
	ok, err := "", w.feeShown(e.ID, r) // exchange/fee.go
	if err == nil {
		ok, got, err = e.do(r)
	}
	return w.bothDone(&e.EventLog, e.net.height(), e.ID, r, ok, err, before, got)
}

func (e *WalletEngine) do(r talk.ActionReq) (ok string, got int64, err error) {
	w := e.w
	switch r.Action {
	case "send":
		ok, err = w.bothSend(e.ID, e.Coin.Ticker, r, e.net.soon()+".")
	case "starter":
		if got, err = w.Starter(e.ID); err == nil {
			ok = "Received " + e.coins(got) + " of starter coins from the server. " + e.net.starters()
		}
	case "faucet":
		ok, err = e.net.faucet()
	case "mine":
		if e.net.public() {
			return "", 0, basics.UserErr("Blocks come by themselves on this network; there's nothing to mine.")
		}
		if ok, err = e.net.mine(r); err == nil {
			w.tickExchanges() // let the exchange's watchtower look now
			w.Tick()
		}
	case "lock":
		ok, err = e.net.lock(r)
	case "order":
		switch {
		case r.Side == "sell" && basics.IsUSD(r.To):
			ok, err = w.SellToDollars(e.ID, r.To, r.Sats, r.Price)
		case basics.IsUSD(e.ID): // (dollars have no price that could move)
			if err = w.Order(e.ID, r.Side, r.Sats); err == nil {
				ok = map[string]string{"buy": "Moved " + e.coins(r.Sats) + " into your vault", "sell": "Moved " + e.coins(r.Sats) + " to the exchange"}[r.Side]
			}
		default:
			if err = w.OrderAt(e.ID, r.Side, r.Sats, r.Price); err == nil {
				ok = "Order filled: " + r.Side + " " + e.coins(r.Sats) + ". Everything the exchange signed was checked"
			}
		}
	case "settle":
		if err = w.Settle(e.ID); err == nil {
			ok = "Settled: your share is on its way to your wallet"
		}
	case "exit":
		if err = w.Exit(e.ID); err == nil {
			ok = "You requested an exit"
		}
	case "claim":
		if err = w.Claim(e.ID); err == nil {
			ok = "You claimed alone: the vault is being paid out"
		}
	case "capacity":
		if err = w.Capacity(e.ID, r.Sats); err == nil {
			ok = "The exchange is adding " + e.coins(r.Sats) + ". " + e.net.soon()
		}
	default:
		var own bool
		if ok, err, own = e.net.own(r); !own {
			ok, err = w.bothDo(e.ID, e.Coin.Ticker, r) // wallet/both.go
		}
	}
	return ok, got, err
}

// news copies what happened to the vault into the page's log. (w.mu held.)
func (e *WalletEngine) news(height int64, b *heldBase) {
	if e.copiedOf != b { // a new vault: its steps start at the beginning
		e.copied, e.copiedOf = 0, b
	}
	for ; e.copied < len(b.Events); e.copied++ {
		e.Add(height, "sign", b.Events[e.copied], "", "")
	}
}
