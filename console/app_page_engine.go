package main

// walletEngine lets the page drive the separate wallet program: one for every
// coin, whatever its network. What a network does its own way is behind pageNet:
// btcPage in app_programs.go, evmPage in app_programs_eth.go.
//
// Test networks only. Not audited.

type walletEngine struct {
	w      *Wallet
	id     string
	info   ChainInfo
	chains string // the chains program's address
	net    pageNet
	eventLog
	copied   int       // vault events already copied into the log
	copiedOf *heldBase // whose Events they are
}

type pageNet interface {
	height() int64
	public() bool                          // blocks come by themselves
	soon() string                          // how what was just sent gets into a block
	starters() string                      // the same, for starter coins
	faucet() (string, error)               // test coins (locally), or a look for coins that arrived
	mine(r ActionReq) (string, error)      // on a local chain
	lock(r ActionReq) (string, error)      // into a new vault
	own(r ActionReq) (string, error, bool) // actions only this network has (false: it's none of them)
	look() Snapshot
}

func newWalletEngine(w *Wallet, id string, info ChainInfo, chains string) *walletEngine {
	e := &walletEngine{w: w, id: id, info: info, chains: chains}
	if isEVM(id) {
		e.net = &evmPage{walletEngine: e}
	} else {
		e.net = &btcPage{walletEngine: e}
	}
	return e
}

func (e *walletEngine) Info() ChainInfo     { return e.info }
func (e *walletEngine) Start()              {}
func (e *walletEngine) Stop()               {}
func (e *walletEngine) UseAccount(*Account) {}
func (e *walletEngine) Snapshot() Snapshot  { return e.net.look() }

func (e *walletEngine) coins(sats int64) string { return fmtCoin(sats, e.info.Ticker) }

func (e *walletEngine) Do(r ActionReq) error {
	w := e.w
	defer w.Save()
	var before, got int64 // for the history (wallet_history.go)
	switch r.Action {
	case "settle", "exit", "claim":
		w.with(e.id, func(v heldVault) error { before, _ = v.yours(); return nil })
	}
	ok, err := "", w.feeShown(e.id, r) // exchange_fee.go
	if err == nil {
		ok, got, err = e.do(r)
	}
	return w.bothDone(&e.eventLog, e.net.height(), e.id, r, ok, err, before, got)
}

func (e *walletEngine) do(r ActionReq) (ok string, got int64, err error) {
	w := e.w
	switch r.Action {
	case "send":
		ok, err = w.bothSend(e.id, e.info.Ticker, r, e.net.soon()+".")
	case "starter":
		if got, err = w.Starter(e.id); err == nil {
			ok = "Received " + e.coins(got) + " of starter coins from the server. " + e.net.starters()
		}
	case "faucet":
		ok, err = e.net.faucet()
	case "mine":
		if e.net.public() {
			return "", 0, userErr("Blocks come by themselves on this network; there's nothing to mine.")
		}
		if ok, err = e.net.mine(r); err == nil {
			w.tickExchanges() // let the exchange's watchtower look now
			w.Tick()
		}
	case "lock":
		ok, err = e.net.lock(r)
	case "order":
		switch {
		case r.Side == "sell" && isUSD(r.To):
			ok, err = w.SellToDollars(e.id, r.To, r.Sats, r.Price)
		case isUSD(e.id): // (dollars have no price that could move)
			if err = w.Order(e.id, r.Side, r.Sats); err == nil {
				ok = map[string]string{"buy": "Moved " + e.coins(r.Sats) + " into your vault", "sell": "Moved " + e.coins(r.Sats) + " to the exchange"}[r.Side]
			}
		default:
			if err = w.OrderAt(e.id, r.Side, r.Sats, r.Price); err == nil {
				ok = "Order filled: " + r.Side + " " + e.coins(r.Sats) + ". Everything the exchange signed was checked"
			}
		}
	case "settle":
		if err = w.Settle(e.id); err == nil {
			ok = "Settled: your share is on its way to your wallet"
		}
	case "exit":
		if err = w.Exit(e.id); err == nil {
			ok = "You requested an exit"
		}
	case "claim":
		if err = w.Claim(e.id); err == nil {
			ok = "You claimed alone: the vault is being paid out"
		}
	case "capacity":
		if err = w.Capacity(e.id, r.Sats); err == nil {
			ok = "The exchange is adding " + e.coins(r.Sats) + ". " + e.net.soon()
		}
	default:
		var own bool
		if ok, err, own = e.net.own(r); !own {
			ok, err = w.bothDo(e.id, e.info.Ticker, r) // wallet_both.go
		}
	}
	return ok, got, err
}

// news copies what happened to the vault into the page's log. (w.mu held.)
func (e *walletEngine) news(height int64, b *heldBase) {
	if e.copiedOf != b { // a new vault: its steps start at the beginning
		e.copied, e.copiedOf = 0, b
	}
	for ; e.copied < len(b.Events); e.copied++ {
		e.add(height, "sign", b.Events[e.copied], "", "")
	}
}
