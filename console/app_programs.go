package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

// splitConfigs are the chains the separate programs support so far.
func splitConfigs() map[string]nodes.UTXOConfig {
	return map[string]nodes.UTXOConfig{"btc": nodes.BTCConfig(goBin("btcd")), "ltc": nodes.LtcConfig(goBin("ltcd"))}
}

// waitChains waits until the chains service reports every chain ready. It
// returns the Bitcoin and Litecoin settings and RPC addresses, and each EVM
// chain's endpoint (eth, pol, base, bnb, avax) that the chains service runs.
func waitChains(url string) (map[string]nodes.UTXOConfig, map[string]string, map[string]*nodes.EthEndpoint) {
	fmt.Println("Waiting for the test chains at", url, "…")
	started, hinted := time.Now(), false
	for {
		cfgs, rpc, eps, waiting, err := readChains(url)
		if err != nil && !hinted && time.Since(started) > 10*time.Second {
			hinted = true
			fmt.Println(waitHint(url))
		}
		if err == nil && waiting == "" {
			return cfgs, rpc, eps
		}
		time.Sleep(2 * time.Second)
	}
}

// readChains asks the chains service once what waitChains waits for.
// waiting is "" once every chain is ready; until then it says which chain
// isn't, and how far it got.
func readChains(url string) (cfgs map[string]nodes.UTXOConfig, rpc map[string]string, eps map[string]*nodes.EthEndpoint, waiting string, err error) {
	var st []nodes.ChainStatus
	if err = door.Call(url, "/chains", talk.Empty{}, &st); err != nil {
		return nil, nil, nil, "", err
	}
	if len(st) == 0 {
		return nil, nil, nil, "The chains service has no chains yet.", nil
	}
	rpc, cfgs, eps = map[string]string{}, map[string]nodes.UTXOConfig{}, map[string]*nodes.EthEndpoint{}
	for _, c := range st {
		if strings.HasPrefix(c.Progress, "Failed") {
			continue // a chain that couldn't start is left out
		}
		if nodes.IsEVM(c.ID) {
			if c.Eth != nil { // (the chains program checks its node; this is in case it isn't ours)
				if id, err := strconv.ParseInt(c.Eth.ChainID, 10, 64); err == nil && nodes.MainNets[id] != "" {
					return nil, nil, nil, "", fmt.Errorf("%s is on %s's MAIN network, where coins are real. Castlekeep only runs on test networks", url, nodes.MainNets[id])
				}
			}
			eps[c.ID] = c.Eth
		} else {
			rpc[c.ID] = nodes.GatewayURL(url, c)
			cfgs[c.ID] = splitConfigs()[c.ID]
			if c.Network == "signet" {
				cfgs[c.ID] = nodes.SignetConfig(goBin("btcd"))
			} else if c.Index {
				cfg := cfgs[c.ID]
				cfg.AddrIndex = true
				cfgs[c.ID] = cfg
			}
		}
		if !c.Ready && waiting == "" {
			waiting = c.ID + ": " + c.Progress
		}
	}
	return cfgs, rpc, eps, waiting, nil
}

// walletHandler is the wallet's page and the API behind it, for these
// engines. It also starts the wallet's clock: its watchtower, order fills
// and the separate watchtower's updates run on every tick.
func walletHandler(w *wallet.Wallet, engines []talk.Engine) http.Handler {
	go func() {
		for range time.Tick(2 * time.Second) {
			basics.CarryOn("the wallet", w.Tick)
		}
	}()
	return &exchangePages{w: w, engines: engines, pages: map[string]http.Handler{}} // wallet/exchanges.go
}

// pageMux is the page and its API for one exchange. What isn't about one
// exchange (the backup, history, alerts...) is the first one's.
func pageMux(w *wallet.Wallet, engines []talk.Engine) http.Handler {
	f := w.First()
	account := func() talk.AccountView {
		v := w.AccountAt(engines)
		f.NoteValue(v) // the value chart (wallet/history.go); not without a price or while an amount isn't known
		return v
	}
	swapFn := func(from, to talk.Engine, sats int64) error {
		if to == nil {
			return basics.UserErr("Unknown chain.")
		}
		return w.Swap(from.Info().ID, to.Info().ID, sats)
	}
	mux := consoleMux(engines, account, swapFn)
	mux.HandleFunc("/api/exchanges", wallet.ExchangesAPI(w))      // wallet/exchanges.go
	mux.HandleFunc("/api/backup", wallet.BackupAPI(f))            // wallet/backup.go
	mux.HandleFunc("/api/reserves", wallet.ReservesAPI(w))        // exchange/reserves.go
	mux.HandleFunc("/api/candles", wallet.CandlesAPI(w))          // exchange/chart_prices.go
	mux.HandleFunc("/api/markets", wallet.MarketsAPI(w))          // wallet/chart_markets.go
	mux.HandleFunc("/api/alerts", wallet.AlertsAPI(f))            // wallet/alerts.go
	mux.HandleFunc("/api/history", wallet.HistoryAPI(f, account)) // wallet/history.go
	mux.HandleFunc("/api/notices", wallet.NoticesAPI(f))          // wallet/notices.go
	mux.HandleFunc("/api/orders", wallet.MyOrdersAPI(w))          // wallet/orders.go
	mux.HandleFunc("/api/favourites", wallet.FavouritesAPI(f))    // wallet/chart_markets.go
	mux.HandleFunc("/api/user", wallet.UserAPI(f))                // wallet/accounts.go
	mux.HandleFunc("/api/send", wallet.SendAPI(w))                // wallet/send.go
	mux.HandleFunc("/api/friends", wallet.FriendsAPI(f))          // wallet/friends.go
	mux.HandleFunc("/api/watchers", wallet.WatchersAPI(f))        // wallet/watchers.go
	mux.HandleFunc("/api/lookout", func(rw http.ResponseWriter, _ *http.Request) { door.WriteJSON(rw, f.Lookout()) })
	mux.HandleFunc("/api/buy", wallet.BuyAPI(w))           // wallet/buy.go
	mux.HandleFunc("/api/regular", wallet.RegularAPI(w))   // wallet/regular.go
	mux.HandleFunc("/api/announce", wallet.AnnounceAPI(w)) // exchange/announce.go
	mux.HandleFunc("/api/qr", wallet.QRAPI)                // wallet/twostep_qr.go
	return mux
}

// rememberContract saves the contract address once the engine is ready, so
// the next run uses the same contract.
func rememberContract(ee *nodes.EthEngine, file string) {
	for {
		_, failed, ready := ee.Where()
		if failed != "" {
			return
		} else if ready {
			break
		}
		time.Sleep(time.Second)
	}
	ep := ee.Endpoint()
	if err := nodes.SaveContract(file, nodes.EVMContracts{Main: ep.Contract, PQ: ep.PQContract, USD: ep.USDContract, Old: ep.OldContract, OldPQ: ep.OldPQ}); err != nil {
		fmt.Println("Couldn't save the contract address:", err)
	}
}

// ethNodeUp reports whether an Ethereum node answers at url.
func ethNodeUp(url string) bool {
	c := http.Client{Timeout: 3 * time.Second}
	r, err := c.Post(url, "application/json", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"eth_chainId","params":[]}`)))
	if err != nil {
		return false
	}
	defer r.Body.Close()
	var out struct{ Result string }
	return json.NewDecoder(r.Body).Decode(&out) == nil && out.Result != ""
}
