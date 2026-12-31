//go:build !js

package main

// Starting the separate programs: go run . chains | exchange | watchtower |
// wallet.

import (
	"embed"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/health"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

//go:embed web/exchange.html web/reserves.html
var exchangeFS embed.FS

func listen(port int) (net.Listener, string) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		fmt.Printf("Port %d is taken; pick another with -port.\n", port)
		os.Exit(1)
	}
	return ln, "http://" + ln.Addr().String()
}

func runChains(args []string) {
	fs := flag.NewFlagSet("chains", flag.ExitOnError)
	port := fs.Int("port", 9100, "port for the chains service")
	btcd := fs.String("btcd", goBin("btcd"), "path to btcd")
	ltcd := fs.String("ltcd", goBin("ltcd"), "path to ltcd")
	ethRPC := fs.String("eth-rpc", "", "use this Ethereum node (e.g. Hardhat at http://127.0.0.1:8545) instead of starting one")
	hardhat := fs.String("hardhat", nodes.DefaultHardhatDir(), "folder with Hardhat installed, used to start the EVM test chains")
	data := fs.String("data", "", "folder that keeps the test chains between runs (default: castlekeep-data/chains, or chains-signet)")
	network := fs.String("network", "regtest", "regtest (private test chains), signet (Bitcoin's public test network, Bitcoin only) or testnets (signet plus the public test networks of Solana and the EVM chains)")
	fresh := fs.Bool("fresh", false, "start new test chains (the old folder is renamed, not deleted)")
	exitWindow := fs.String("exit-window", "24h", "EVM chains: how long the exit window lasts for new vaults, between 1m and 24h (e.g. 1h to try an exit in an afternoon)")
	coins := fs.String("coins", "btc,eth,pol,base,bnb,avax,sol", "testnets: which networks to use (btc = signet, eth = Sepolia, pol = Amoy, base = Base Sepolia, bnb = BNB testnet, avax = Fuji, sol = Solana's devnet)")
	rpcs := fs.String("rpc", "", "testnets: other public nodes to use, e.g. eth=https://...,pol=https://...")
	shared := fs.Bool("shared", false, "on a server other people's wallets reach (SERVER.md): wallets use the node through a gateway, and the faucet, mining and contract endpoints only answer programs on this server. Needs -network testnets or signet")
	fs.Parse(args)

	testnets := *network == "testnets"
	signet := *network == "signet" || testnets
	if !signet && *network != "regtest" {
		fmt.Println("-network must be regtest, signet or testnets.")
		os.Exit(1)
	}
	if *shared && !signet {
		// Private chains need someone to mine and a faucet, and their EVM nodes
		// would let anyone send from any address: not for sharing.
		fmt.Println("-shared is for the public test networks: add -network testnets (or -network signet).")
		os.Exit(1)
	}
	delay, err := nodes.ParseExitWindow(*exitWindow)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	use := map[string]bool{}
	for _, c := range strings.Split(*coins, ",") {
		use[strings.TrimSpace(c)] = true
	}
	nodeURL := map[string]string{}
	for _, kv := range strings.Split(*rpcs, ",") {
		if id, u, ok := strings.Cut(strings.TrimSpace(kv), "="); ok {
			nodeURL[id] = u
		}
	}
	if err := nodesToShare(*shared, nodeURL); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	if *data == "" {
		*data = filepath.Join(store.DataDir(), map[bool]string{false: "chains", true: "chains-signet"}[signet])
	}
	if *fresh && signet {
		fmt.Println("Signet is a public network, so there's nothing to start fresh. (Use -fresh on the exchange and wallets instead.)")
		os.Exit(1)
	}
	if *fresh {
		if old, err := store.SetAside(*data); err != nil {
			fmt.Println("Couldn't move the old chains folder aside:", err)
			os.Exit(1)
		} else if old != "" {
			fmt.Println("Started fresh. The old chains are in", old)
		}
	}
	bc, lc := nodes.BTCConfig(*btcd), nodes.LtcConfig(*ltcd)
	// Kept between runs, on fixed ports, so the exchange and wallets can
	// reconnect after the chains restart.
	keepChain(&bc, filepath.Join(*data, "btc"), *port+1)
	keepChain(&lc, filepath.Join(*data, "ltc"), *port+2)
	bc.AddrIndex, lc.AddrIndex = true, true // so a wallet finds what another one sends it
	engines := map[string]*demo.UTXOEngine{"btc": demo.NewUTXOEngine(bc), "ltc": demo.NewUTXOEngine(lc)}
	if signet {
		// Bitcoin on signet. Litecoin has no signet. With -network testnets
		// the EVM chains use their public test networks (nodes/evm_public.go).
		sc := nodes.SignetConfig(*btcd)
		sc.DataDir, sc.RPCPort = filepath.Join(*data, "btc"), *port+1
		engines = map[string]*demo.UTXOEngine{"btc": demo.NewUTXOEngine(sc)}
		if testnets && !use["btc"] {
			engines = map[string]*demo.UTXOEngine{}
		}
		*ethRPC = ""
	}
	publics := map[string]*nodes.PublicEVM{}
	if testnets {
		for _, c := range nodes.EVMAll() {
			if !use[c.ID] {
				continue
			}
			url := c.RPC
			if u := nodeURL[c.ID]; u != "" {
				url = u
			}
			publics[c.ID] = nodes.StartPublicEVM(c, url, delay, filepath.Join(*data, "evm-public-"+c.ID+".json"))
		}
	}
	for _, e := range engines {
		e.Start()
	}
	// EVM chains: each its own Hardhat node behind a recorder, kept between
	// runs (nodes/evm_keep.go). With -eth-rpc, Ethereum uses that node instead,
	// keeping only the contract address as before.
	evms := map[string]*nodes.EthEngine{}
	var kept []*nodes.KeptEVM
	if !signet {
		for i, c := range nodes.EVMChains {
			if c.ID == "eth" && *ethRPC != "" {
				if !ethNodeUp(*ethRPC) {
					fmt.Println("No Ethereum node at", *ethRPC, "- leaving Ethereum out.")
					continue
				}
				ec := nodes.EVMConfig(c, "", "", *ethRPC)
				ec.ExitDelay = delay
				ethFile := filepath.Join(*data, "eth.json")
				ec.Contract, ec.PQ, ec.PQContract, ec.USDContract = nodes.KeptContract(ethFile), true, nodes.KeptPQContract(ethFile), nodes.KeptUSDContract(ethFile)
				ec.OldContract, ec.OldPQ = nodes.KeptOld(ethFile) // nodes/evm_versions.go
				ee := nodes.NewEthEngine(ec)
				ee.Start()
				go rememberContract(ee, ethFile)
				evms[c.ID] = ee
				continue
			}
			if !nodes.HardhatInstalled(*hardhat) {
				fmt.Println("Hardhat isn't installed in", *hardhat, "- running without the EVM chains (see the README).")
				break
			}
			k, err := nodes.StartKeptEVM(c, *hardhat, filepath.Join(*data, "evm-"+c.ID+".jsonl"), *port+10+i)
			if err != nil {
				fmt.Printf("Couldn't start %s: %v\n", c.Name, err)
				continue
			}
			if k.Note != "" {
				fmt.Printf("%s: %s\n", c.Name, k.Note)
			}
			ec := nodes.EVMConfig(c, "", "", k.URL)
			ec.ExitDelay = delay
			cf := filepath.Join(*data, "evm-"+c.ID+".json")
			ec.Contract, ec.PQ, ec.PQContract, ec.USDContract = nodes.KeptContract(cf), true, nodes.KeptPQContract(cf), nodes.KeptUSDContract(cf)
			ec.OldContract, ec.OldPQ = nodes.KeptOld(cf) // nodes/evm_versions.go
			k.Eng = nodes.NewEthEngine(ec)
			k.Eng.Start()
			go rememberContract(k.Eng, cf)
			evms[c.ID] = k.Eng
			kept = append(kept, k)
		}
	}
	var sol *nodes.SolLocal // Solana's stand-in chain (nodes/sol_local.go)
	if !signet {
		if sol, err = nodes.StartSolLocal(filepath.Join(*data, "sol.json"), *port+10+len(nodes.EVMChains)); err != nil {
			fmt.Println("Couldn't start Solana:", err)
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM) // Ctrl+C, or a service manager stopping it on a server
	go func() {
		<-sig
		fmt.Println("\nStopping the test nodes…")
		for _, e := range engines {
			e.Stop()
		}
		for _, k := range kept {
			k.Stop()
		}
		os.Exit(0)
	}()

	var gd *door.Guard // limits on a shared server (door/limits.go)
	if *shared {
		gd = door.NewGuard(door.DefaultLimits())
	}
	m := http.NewServeMux()
	var listed exchange.ExchangeListing // the exchanges on these chains (exchange/list.go)
	m.Handle("/exchanges", door.Handle(func(talk.Empty) ([]talk.ExchangeEntry, error) { return listed.All(*shared), nil }))
	m.Handle("/exchanges/add", door.LocalOnly(true, door.Handle(listed.Add)))
	m.Handle("/chains", door.Handle(func(talk.Empty) ([]nodes.ChainStatus, error) {
		var out []nodes.ChainStatus
		for id, e := range engines {
			s := e.Snapshot()
			out = append(out, nodes.ChainStatus{ID: id, RPC: e.RPCAddr(), Progress: s.Progress, Ready: s.Ready, Network: e.Cfg.Network, Index: e.Cfg.AddrIndex,
				Gateway: "/rpc/" + id, Shared: *shared})
		}
		for id, ee := range evms {
			progress, failed, ready := ee.Where()
			cs := nodes.ChainStatus{ID: id, RPC: ee.Cfg.RPCURL, Progress: progress, Ready: ready}
			if failed != "" {
				cs.Progress = "Failed: " + failed
			}
			if ready {
				ep := ee.Endpoint()
				cs.Eth = &ep
			}
			out = append(out, cs)
		}
		for _, p := range publics {
			out = append(out, p.Status())
		}
		if sol != nil {
			out = append(out, sol.Status(delay))
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return out, nil
	}))
	for id, e := range engines {
		m.Handle("/rpc/"+id, nodes.RPCGateway(e.RPCAddr, gd))
	}
	m.Handle("/contract", door.LocalOnly(*shared, door.Handle(func(r nodes.ContractReq) (talk.Empty, error) {
		p, ok := publics[r.Chain]
		if !ok {
			return talk.Empty{}, basics.UserErr("%s isn't a public test network here.", r.Chain)
		}
		return talk.Empty{}, p.Register(r.Contracts())
	})))
	m.Handle("/faucet", door.LocalOnly(*shared, door.Handle(func(r talk.FaucetReq) (talk.FaucetResp, error) {
		if p, ok := publics[r.Chain]; ok {
			return talk.FaucetResp{}, basics.UserErr("%s is a public test network: get coins from a %s faucet instead.", p.C.Network, p.C.Network)
		}
		if r.Chain == basics.SolID && sol != nil {
			if r.Sats <= 0 || r.Sats > 25*basics.Unit {
				return talk.FaucetResp{}, basics.UserErr("Ask for up to 25 SOL.")
			}
			to, err := nodes.ParseSolAddr(r.Addr)
			if err != nil {
				return talk.FaucetResp{}, err
			}
			return talk.FaucetResp{Amt: r.Sats}, sol.Sim.Give(to, uint64(r.Sats)*basics.LamportsPerUnit)
		}
		if ee, ok := evms[r.Chain]; ok {
			if r.Sats <= 0 || r.Sats > 25*basics.Unit {
				return talk.FaucetResp{}, basics.UserErr("Ask for up to 25 %s.", ee.Info().Ticker)
			}
			return talk.FaucetResp{Amt: r.Sats}, ee.FundAddress(r.Addr, r.Sats)
		}
		e, ok := engines[r.Chain]
		if !ok {
			return talk.FaucetResp{}, basics.UserErr("Unknown chain.")
		}
		if r.Sats <= 0 || r.Sats > 25*basics.Unit {
			return talk.FaucetResp{}, basics.UserErr("Ask for up to 25 coins.")
		}
		op, err := e.Faucet(r.Script, r.Sats)
		return talk.FaucetResp{Op: op, Amt: r.Sats}, err
	})))
	m.Handle("/mine", door.LocalOnly(*shared, door.Handle(func(r talk.MineReq) (talk.Empty, error) {
		if p, ok := publics[r.Chain]; ok {
			return talk.Empty{}, basics.UserErr("Blocks come by themselves on %s; there's nothing to mine.", p.C.Network)
		}
		// Before a skip in time, a block with what already waits: over a real
		// day it would be in one, and an exit window is much of what's skipped.
		if r.Chain == basics.SolID && sol != nil {
			if r.Secs > 0 {
				if err := sol.Sim.Mine(1, 0); err != nil {
					return talk.Empty{}, err
				}
			}
			return talk.Empty{}, sol.Sim.Mine(r.N, r.Secs)
		}
		if ee, ok := evms[r.Chain]; ok {
			if r.Secs > 0 {
				if err := ee.MineEth(1, 0); err != nil {
					return talk.Empty{}, err
				}
			}
			return talk.Empty{}, ee.MineEth(r.N, r.Secs)
		}
		e, ok := engines[r.Chain]
		if !ok {
			return talk.Empty{}, basics.UserErr("Unknown chain.")
		}
		return talk.Empty{}, e.Mine(r.N)
	})))
	ln, url := listen(*port)
	fmt.Println("Castlekeep test chains (test networks only)")
	fmt.Println("Chains service:", url)
	fmt.Println("Kept in:", *data, "(start with -fresh for new chains)")
	if *shared {
		fmt.Println("Shared: other computers reach the Bitcoin node only through the gateway (a few reading calls and sending transactions); the faucet, mining and contract endpoints only answer programs on this server.")
	}
	if testnets {
		fmt.Println("Public test networks (coins with no value). Exit window for new EVM vaults:", nodes.DurText(delay))
	}
	if signet && len(engines) > 0 {
		fmt.Println("Bitcoin signet: the first start downloads the signet chain (a few GB; it can take hours).")
		if !underStart() {
			fmt.Println("When it says Ready, in another window:  go run . exchange")
		}
	} else if testnets {
		if !underStart() {
			fmt.Println("Next, in another window:  go run . exchange")
		}
	} else if underStart() {
		fmt.Println("The first start mines test blocks (about a minute).")
	} else {
		fmt.Println("The first start mines test blocks (about a minute). Next, in another window:  go run . exchange")
	}
	if signet && engines["btc"] != nil {
		go func() {
			last := ""
			for range time.Tick(30 * time.Second) {
				if p := engines["btc"].Snapshot().Progress; p != last {
					fmt.Println(p)
					last = p
				}
			}
		}()
	}
	if !underStart() {
		fmt.Println("Press Ctrl+C here to stop the nodes.")
	}
	refused := &door.OddLog{Name: "The chains program"} // door/odd.go
	door.ServeHTTP(ln, door.OwnPagesUnless(*shared, door.WatchOdd(refused, door.PerAddress(func() *door.Guard { return gd }, m))))
}

func runExchange(args []string) {
	fs := flag.NewFlagSet("exchange", flag.ExitOnError)
	port := fs.Int("port", 9200, "port for the exchange server and its admin page (9201 with -name)")
	name := fs.String("name", "", "run another exchange beside the first one, e.g. South: its own keys, prices, cash and file (exchange-south.json)")
	prices := fs.String("prices", "", "where real-world prices come from first: coinbase or kraken (default: coinbase, or kraken with -name)")
	chains := fs.String("chains", "http://127.0.0.1:9100", "the chains service")
	stock := fs.Int64("stock", 20, "test coins the exchange starts with on each chain")
	noBrowser := fs.Bool("no-browser", false, "don't open the admin page")
	data := fs.String("data", store.DataDir(), "folder for the exchange's saved data (exchange.json)")
	fresh := fs.Bool("fresh", false, "start a new exchange (the old file is renamed, not deleted)")
	protect := fs.Bool("password", false, "protect the saved file with a password (asked for at start)")
	unprotect := fs.Bool("remove-password", false, "save the file in plain text again")
	shared := fs.Bool("shared", false, "on a server other people's wallets reach (SERVER.md): every request must be signed by its wallet and may only touch that wallet's vaults; modes, prices and the admin page need the admin token")
	maxAccounts := fs.Int("max-accounts", door.DefaultLimits().Accounts, "with -shared: the most accounts (wallets) the exchange takes")
	fs.Parse(args)
	if !basics.ValidName(*name) {
		fmt.Println("Use only letters, digits, - and _ in -name (up to 32).")
		os.Exit(1)
	}
	first := exchange.ExchangeFile(*name) == "exchange.json"
	portGiven := false
	fs.Visit(func(f *flag.Flag) { portGiven = portGiven || f.Name == "port" })
	if !first && !portGiven {
		*port = 9201
	}
	switch *prices {
	case "":
		*prices = map[bool]string{true: "coinbase", false: "kraken"}[first]
	case "coinbase", "kraken":
	default:
		fmt.Println("-prices must be coinbase or kraken.")
		os.Exit(1)
	}

	cfgs, rpc, eps := waitChains(*chains)
	x, err := exchange.NewExchange(cfgs, rpc)
	if err != nil {
		fmt.Println("Couldn't connect to the test nodes:", err)
		os.Exit(1)
	}
	for _, c := range nodes.EVMAll() {
		if ep := eps[c.ID]; ep != nil {
			x.AttachEVM(c.ID, *ep, basics.Dollars(c.Price))
			if ep.Public {
				x.EVM[c.ID].Announce = nodes.AnnounceContract(*chains, c.ID)
				x.EVM[c.ID].Lookup = nodes.LookupContract(*chains, c.ID)
			}
		}
	}
	file := netFile(*data, exchange.ExchangeFile(*name), onPublic(cfgs, eps))
	loaded := store.StartSealed(file, "the exchange's file", *fresh, *protect, *unprotect, func(k *store.SealKey) { x.Seal = k }, x.Load)
	if !first {
		x.SetName(*name)
	}
	for id, xc := range x.Chains {
		if xc.Cfg.Network == "signet" {
			fmt.Printf("Signet: send coins to the exchange's wallet at %s (from a public signet faucet). It finds them by itself.\n", nodes.Address(xc.Pay, &xc.Cfg.Params))
			continue
		}
		if loaded {
			continue // its coins are in the saved file
		}
		var f talk.FaucetResp
		if err := door.Call(*chains, "/faucet", talk.FaucetReq{Chain: id, Script: x.WalletScript(id), Sats: *stock * basics.Unit}, &f); err != nil {
			fmt.Println("Couldn't get test coins:", err)
			os.Exit(1)
		}
		x.AddCoins(id, f.Op, f.Amt)
		door.Call(*chains, "/mine", talk.MineReq{Chain: id, N: 1}, nil)
	}
	for id, xe := range x.EVM {
		if basics.IsUSD(id) {
			continue // on Ethereum's network, at the same address
		}
		if xe.C.Public {
			c, _ := nodes.EVMByID(id)
			fmt.Printf("%s: send test %s to the exchange's address %s (from a faucet for %s). It puts the %s on %s by itself once they arrive.\n",
				c.NetName(), c.Ticker, xe.Addr, c.Network, nodes.ContractWord(id), c.Network)
			continue
		}
		if loaded && nodes.FromWei(xe.C.Balance(xe.Addr)) >= basics.Unit {
			continue // funded on an earlier run
		}
		if err := door.Call(*chains, "/faucet", talk.FaucetReq{Chain: id, Addr: xe.Addr, Sats: *stock * basics.Unit}, nil); err != nil {
			fmt.Printf("Couldn't get test %s: %v\n", xe.Ticker, err)
			os.Exit(1)
		}
	}
	x.DefaultFees()   // 0.5% on trades, 0.1% on orders (exchange/fee.go), unless the operator set them
	x.DefaultMaker()  // the exchange's own quotes, prices moving by themselves (exchange/maker.go), unless the operator set them
	x.DefaultPrices() // real-world prices (exchange/chart_prices.go), unless the operator chose test prices
	x.StartPrices(exchange.RealSources(*prices == "kraken")...)
	x.DefaultReserves() // hourly proof of reserves (exchange/reserves.go), unless the operator set it
	x.SaveTo(file)
	store.OnStop(x.SaveAndStop)
	adminQuery := ""
	if *shared {
		adminQuery = "?token=" + x.Shared()
		l := door.DefaultLimits()
		l.Accounts = *maxAccounts
		x.SetLimits(l)
	}
	go func() {
		for range time.Tick(time.Second) {
			basics.CarryOn("the exchange", x.Tick)
		}
	}()
	x.Odd.Name, x.Tell.Name = "The exchange", "Castlekeep exchange"
	if !first {
		x.Tell.Name += " " + *name
	}
	go health.TellLoop("the exchange", x.TellRound) // health/tell.go
	ln, url := listen(*port)
	go x.Announce(*chains, url, exchange.ExchangePath(*name)) // so wallets find it (exchange/list.go)
	fmt.Println("Castlekeep exchange server (test networks only)")
	fmt.Println("Its name is " + x.About().Name + ". Wallets on the same chains find it by themselves.")
	fmt.Println("It holds only the exchange's keys. Saved in:", file, store.SavedHow(x.Seal))
	fmt.Println("Admin page:", url+"/"+adminQuery)
	if *shared {
		fmt.Println("Shared: every request must be signed by its wallet and may only touch that wallet's own vaults.")
		fmt.Println("The admin page and changing modes or prices need the token in the address above. Keep it to yourself;")
		fmt.Println("on the server's web address it's  https://<your server>" + exchange.ExchangePath(*name) + "/" + adminQuery)
	} else if !underStart() && first {
		fmt.Println("Next, in another window:  go run . wallet")
	}
	if !*noBrowser {
		openBrowser(url + "/" + adminQuery)
	}
	door.ServeHTTP(ln, door.OwnPagesUnless(*shared, exchangeSite(x)))
}

// exchangeSite is all the exchange serves: what wallets and its admin page ask,
// that page, and the public proof of reserves.
func exchangeSite(x *exchange.Exchange) http.Handler {
	m := http.NewServeMux()
	m.Handle("/v1/", x.Handler())
	m.HandleFunc("/reserves", reservesPage)
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := exchangeFS.ReadFile("web/exchange.html")
		door.ServePage(w, r, string(b))
	})
	return m
}

//go:embed web/tower.html
var towerFS embed.FS

// towerSite is all the watchtower serves.
func towerSite(t *watchtower.Tower) http.Handler {
	m := http.NewServeMux()
	m.Handle("/v1/", t.Handler())
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := towerFS.ReadFile("web/tower.html")
		door.ServePage(w, r, string(b))
	})
	return m
}

func runWatchtower(args []string) {
	fs := flag.NewFlagSet("watchtower", flag.ExitOnError)
	port := fs.Int("port", 9400, "port for the watchtower and its page")
	chains := fs.String("chains", "http://127.0.0.1:9100", "the chains service")
	noBrowser := fs.Bool("no-browser", false, "don't open its page")
	data := fs.String("data", store.DataDir(), "folder for the watchtower's saved data (watchtower.json)")
	fresh := fs.Bool("fresh", false, "start a new watchtower (the old file is renamed, not deleted)")
	shared := fs.Bool("shared", false, "on a server other people's wallets reach (SERVER.md): its page, which lists every wallet it watches, needs the admin token")
	maxWallets := fs.Int("max-wallets", door.DefaultLimits().Accounts, "with -shared: the most wallets the watchtower watches for")
	fs.Parse(args)

	cfgs, rpc, eps := waitChains(*chains)
	t, err := watchtower.NewTower(cfgs, rpc)
	if err != nil {
		fmt.Println("Couldn't connect to the test nodes:", err)
		os.Exit(1)
	}
	for _, c := range nodes.EVMAll() {
		if ep := eps[c.ID]; ep != nil {
			t.AttachEVM(c.ID, *ep)
		}
	}
	file := netFile(*data, "watchtower.json", onPublic(cfgs, eps))
	store.StartFile(file, *fresh, t.Load)
	t.SaveTo(file)
	store.OnStop(t.SaveAndStop)
	pageQuery := ""
	if *shared {
		pageQuery = "?token=" + t.Shared()
		l := door.DefaultLimits()
		l.Accounts = *maxWallets
		t.SetLimits(l)
	}
	// Its own coins, only to pay gas when it submits a state on an EVM chain.
	for _, c := range nodes.EVMAll() {
		te := t.EVM[c.ID]
		if te == nil {
			continue
		}
		if te.Public {
			fmt.Printf("%s: send a little test %s (0.01 is plenty) to the watchtower's fee address %s, from a faucet for %s. It pays the gas when it submits a state for you.\n",
				c.NetName(), c.Ticker, te.Addr(t), c.Network)
			continue
		}
		if nodes.FromWei(te.C.Balance(te.Addr(t))) >= watchtower.TowerFeeMin {
			continue // funded on an earlier run
		}
		if err := door.Call(*chains, "/faucet", talk.FaucetReq{Chain: c.ID, Addr: te.Addr(t), Sats: basics.Unit}, nil); err != nil {
			fmt.Printf("Couldn't get test %s for its fees: %v\n", c.Ticker, err)
		}
	}
	go func() {
		for range time.Tick(3 * time.Second) {
			basics.CarryOn("the watchtower", t.Tick)
		}
	}()
	t.Odd.Name, t.Tell.Name = "The watchtower", "Castlekeep watchtower"
	go health.TellLoop("the watchtower", t.TellRound) // health/tell.go
	ln, url := listen(*port)
	fmt.Println("Castlekeep watchtower (test networks only)")
	fmt.Println("It holds no keys to your coins: only transactions your wallet signed in advance, which pay you.")
	fmt.Println("Saved in:", file)
	fmt.Println("Its page:", url+"/"+pageQuery)
	if *shared {
		fmt.Println("Shared: its page needs the token in that address (on the server's web address: https://<your server>/tower/" + pageQuery + ").")
		fmt.Println("Each wallet signs up with its own token, so wallets can't see or change each other's data.")
		fmt.Println("Wallets use it with:  go run . wallet -name <name> -watchtower https://<your server>/tower")
	} else if !underStart() {
		fmt.Println("Next, start your wallet with it (once is enough; the wallet remembers):")
		fmt.Println("  go run . wallet -name alice -watchtower", url)
	}
	if !*noBrowser {
		openBrowser(url + "/" + pageQuery)
	}
	door.ServeHTTP(ln, door.OwnPagesUnless(*shared, towerSite(t)))
}

func runWallet(args []string) {
	fs := flag.NewFlagSet("wallet", flag.ExitOnError)
	port := fs.Int("port", 9300, "port for your wallet's page")
	chains := fs.String("chains", "http://127.0.0.1:9100", "the chains service")
	exch := fs.String("exchange", "http://127.0.0.1:9200", "the exchange server")
	noBrowser := fs.Bool("no-browser", false, "don't open the browser automatically")
	name := fs.String("name", "", "a name for this wallet, e.g. alice (run a second wallet with -name bob -port 9301)")
	data := fs.String("data", store.DataDir(), "folder for the wallet's saved data")
	fresh := fs.Bool("fresh", false, "start a new wallet with new keys (the old file is renamed, not deleted)")
	protect := fs.Bool("password", false, "protect the saved file with a password (asked for at start)")
	unprotect := fs.Bool("remove-password", false, "save the file in plain text again")
	towerURL := fs.String("watchtower", "", "a separate watchtower to keep up to date, e.g. http://127.0.0.1:9400; more after commas (remembered; \"off\" to stop using it)")
	serverFlag := fs.String("server", "", "a shared server (SERVER.md), e.g. https://castlekeep.example.com: its chains, exchange and watchtower in one address (remembered; \"local\" to use the programs on this computer again)")
	fs.Parse(args)
	if !basics.ValidName(*name) {
		fmt.Println("Use only letters, digits, - and _ in -name.")
		os.Exit(1)
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	// A shared server: typed now, or remembered from last time (unless the
	// chains or exchange were given instead).
	server, setServer := wallet.CleanServer(*serverFlag), given["server"]
	if server == "https://local" {
		server = ""
	} else if !setServer && !given["chains"] && !given["exchange"] {
		if s := savedServer(*data, *name); s != "" {
			server, setServer = s, true
			fmt.Println("Using the server from last time:", s, "(start with -server local to use the programs on this computer)")
		}
	}
	if server != "" {
		c, e, _ := wallet.ServerURLs(server)
		if !given["chains"] {
			*chains = c
		}
		if !given["exchange"] {
			*exch = e
		}
	}

	cfgs, rpc, eps := waitChains(*chains)
	w, err := wallet.NewWallet(*exch, cfgs, rpc)
	if err != nil {
		fmt.Println("Couldn't connect to the test nodes:", err)
		os.Exit(1)
	}
	for _, c := range nodes.EVMAll() {
		if ep := eps[c.ID]; ep != nil {
			w.AttachEVM(c.ID, *ep)
			if ep.Public {
				w.EVM[c.ID].Lookup = nodes.LookupContract(*chains, c.ID)
			}
		}
	}
	w.ListExchanges(*chains, server) // the other exchanges (wallet/exchanges.go)
	file := netFile(*data, walletFile(*name), onPublic(cfgs, eps))
	loaded := store.StartSealed(file, "your wallet", *fresh, *protect, *unprotect, func(k *store.SealKey) { w.Seal = k }, w.Load)
	if !loaded {
		w.SetName(*name)
	}
	w.SaveTo(file)
	if setServer {
		w.SetServer(server)
	}
	if server != "" {
		fmt.Println("Server:", server, "(its chains, exchange and watchtower)")
		// Its watchtower, unless this wallet already uses one.
		if _, _, t := wallet.ServerURLs(server); *towerURL == "" && w.TowerURL() == "" && wallet.TowerAnswers(t) {
			*towerURL = t
		}
	}
	switch *towerURL {
	case "":
		// keep whatever the saved file says
	case "off":
		if err := w.StopTower(); err != nil {
			fmt.Println("Couldn't tell the watchtower to forget this wallet, so it's still in use:", err)
			fmt.Println("Start the watchtower, then try again. (Otherwise it would keep a state your next trades replace.)")
			os.Exit(1)
		}
		fmt.Println("Stopped using the separate watchtower; it no longer holds anything for this wallet.")
	default:
		main, more, _ := strings.Cut(*towerURL, ",")
		if main = strings.TrimSpace(main); main != "" {
			if err := w.UseTower(main); err != nil {
				fmt.Println("Couldn't tell the watchtower in use so far to forget this wallet, so it's still the one in use:", err)
				fmt.Println("Start it, then try again. (Otherwise it would keep a state your next trades replace.)")
				os.Exit(1)
			}
		}
		for _, u := range strings.Split(more, ",") { // wallet/watchers.go
			if u = strings.TrimSpace(u); u != "" && !w.WatchedBy(u) {
				if err := w.AddWatcher(u); err != nil {
					fmt.Printf("Couldn't add the watchtower at %s: %v\n", u, err)
				}
			}
		}
	}
	for _, u := range w.Watchers() {
		fmt.Println("It also watches for you:", u)
	}
	if u := w.TowerURL(); u != "" {
		fmt.Println("Separate watchtower:", u, "(it gets each new state before the old one is given up; -watchtower off to stop)")
	}
	engines := wallet.WalletEngines(w, cfgs, eps, *chains, loaded, func(s string) { fmt.Println(s) })
	w.FindExchanges()
	page := walletHandler(w, engines)
	ln, url := listen(*port)
	fmt.Println("Castlekeep wallet (test networks only)")
	if *name != "" {
		fmt.Println("Wallet name:", *name)
	}
	fmt.Println("It holds only your keys. Exchange server:", *exch)
	for _, o := range w.Everywhere()[1:] {
		fmt.Println("It also uses the exchange "+o.About().Name+":", o.URL())
	}
	fmt.Println("Saved in:", file, store.SavedHow(w.Seal))
	fmt.Println("Open:", url)
	if !*noBrowser {
		openBrowser(url)
	}
	http.Serve(ln, door.OwnPages(page)) // door/pages.go
}

// holdsKey says whether a node's address has something in it that only its
// owner should know, as node providers' addresses do (.../v3/<key>).
func holdsKey(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.User != nil {
		return true
	}
	parts := append(strings.Split(u.Hostname(), "."), strings.Split(u.Path, "/")...)
	for _, vs := range u.Query() {
		parts = append(parts, vs...)
	}
	for _, p := range parts {
		if len(p) >= 16 && strings.ContainsAny(p, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			return true
		}
	}
	return false
}

// nodesToShare refuses such an address on a shared server: every wallet asks
// the nodes itself, so the server tells their addresses to anyone.
func nodesToShare(shared bool, nodes map[string]string) error {
	for id, a := range nodes {
		if shared && holdsKey(a) {
			return fmt.Errorf("The address for %s in -rpc seems to have a key in it. With -shared, every visitor's wallet gets that address, so the key would be public. Use a node address without a key, or leave %s out of -rpc for the usual public one.", id, id)
		}
	}
	return nil
}

// reservesPage serves the public page.
func reservesPage(w http.ResponseWriter, r *http.Request) {
	b, _ := exchangeFS.ReadFile("web/reserves.html")
	door.ServePage(w, r, string(b))
}
