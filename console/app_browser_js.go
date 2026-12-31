//go:build js

package main

// The browser wallet: this same wallet program, built for the browser
// (GOOS=js GOARCH=wasm, see app_web.go) and run inside the wallet page by
// web/boot.js and web/start. Its keys are made and kept in the browser's own storage
// (localStorage) and never sent anywhere. It talks only to the server the
// page came from (in the browser extension, the one picked there): the chains service's gateway, the exchange and the
// watchtower, at /chains, /exchange and /tower. The page's /api/... calls
// come here instead of going to a program on the computer.
// Test networks only.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"
	"syscall/js"
	"time"

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// storePrefix starts the name of everything the wallet keeps in the
// browser's storage, so it doesn't mix with the page's own settings.
// The extension keeps each server's wallets apart (web/extension.js).
var storePrefix = "castlekeep:"

type browserWallet struct {
	mu       sync.Mutex
	w        *wallet.Wallet
	page     http.Handler
	name     string
	file     string
	starting bool
	locked   bool // the page is locked with the PIN (wallet/pin.go)
}

var bw browserWallet

// browserMain sets the wallet up for the page and waits for its calls.
func browserMain() bool {
	store.ReadStored, store.WriteStored = readBrowser, writeBrowser
	if p := js.Global().Get("castlekeepStore"); p.Type() == js.TypeString {
		storePrefix = p.String()
	}
	api := js.Global().Get("Object").New()
	// start(name, server, onProgress, pin): starts the wallet called name (a new
	// one if this browser has none by that name) against server. A wallet
	// locked with a PIN answers an error starting "pin:" without it.
	api.Set("start", js.FuncOf(func(_ js.Value, a []js.Value) any {
		name, server, progress, pin := argStr(a, 0), argStr(a, 1), argAt(a, 2), argStr(a, 3)
		return promise(func() (any, error) { return bw.start(name, server, pin, progressOf(progress)) })
	}))
	// pin(op, pin, new): the running wallet's PIN (wallet/pin.go). "state"
	// answers {on, locked}; "set" locks its file with new (pin is the one in
	// use, if any); "off" takes the PIN off; "lock" locks the page until
	// "unlock" gets the PIN.
	api.Set("pin", js.FuncOf(func(_ js.Value, a []js.Value) any {
		op, pin, new := argStr(a, 0), argStr(a, 1), argStr(a, 2)
		return promise(func() (any, error) { return bw.pin(op, pin, new) })
	}))
	// api(method, url, body): one of the page's /api/... calls. It answers
	// {status, type, body}.
	api.Set("api", js.FuncOf(func(_ js.Value, a []js.Value) any {
		method, url, body := argStr(a, 0), argStr(a, 1), argStr(a, 2)
		return promise(func() (any, error) { return bw.serve(method, url, body) })
	}))
	// busy(): whether the running wallet has something to do by itself, also
	// while it's locked (wallet/rest.go).
	api.Set("busy", js.FuncOf(func(_ js.Value, _ []js.Value) any {
		return promise(func() (any, error) {
			bw.mu.Lock()
			w := bw.w
			bw.mu.Unlock()
			return w != nil && w.Busy(), nil
		})
	}))
	// news(): the number of the newest message for the page (wallet/notices.go),
	// also while it's locked: {run, id}.
	api.Set("news", js.FuncOf(func(_ js.Value, _ []js.Value) any {
		return promise(func() (any, error) {
			bw.mu.Lock()
			w := bw.w
			bw.mu.Unlock()
			out := js.Global().Get("Object").New()
			run, id := "", 0
			if w != nil {
				run, id = w.NewestNotice()
			}
			out.Set("run", run)
			out.Set("id", id)
			return out, nil
		})
	}))
	// backup(): the running wallet's file, to download as a backup.
	api.Set("backup", js.FuncOf(func(_ js.Value, _ []js.Value) any {
		return promise(func() (any, error) { return bw.backup() })
	}))
	// restore(text, replace): keeps a backup in this browser and answers its
	// name. A wallet of that name that is different is only replaced if
	// replace is true (otherwise the error says "exists").
	api.Set("restore", js.FuncOf(func(_ js.Value, a []js.Value) any {
		text, replace := argStr(a, 0), len(a) > 1 && a[1].Truthy()
		return promise(func() (any, error) { return bw.restore(text, replace) })
	}))
	// restoreServer(name, password, server, replace): fetches the encrypted
	// backup kept under name and password by server's watchtower
	// (wallet/backup.go), keeps it in this browser like restore, and answers
	// {name, saved}.
	api.Set("restoreServer", js.FuncOf(func(_ js.Value, a []js.Value) any {
		name, password, server, replace := argStr(a, 0), argStr(a, 1), argStr(a, 2), len(a) > 3 && a[3].Truthy()
		return promise(func() (any, error) { return bw.restoreServer(name, password, server, replace) })
	}))
	// Accounts (wallet/accounts.go). accountFree(user, server): is the
	// username free? signUp(user, password, server, device, onProgress):
	// a new wallet and account, answers {name, code}. signIn(user, password,
	// server, device, onProgress) and recover(user, code, newPassword,
	// server, device, onProgress): answer {name, user, elsewhere, since}.
	// resume(user, server, onProgress, pin): opens the wallet of an account kept
	// in this browser (an error starting "elsewhere:" if another device
	// signed in since). signOut(): sends the newest copy, signs out and
	// removes the wallet from this browser. deleteAccount(password, code,
	// remove): deletes the account and the server's copy; the wallet stays in
	// this browser without an account ({name}), or goes too if remove is true.
	// accounts(): the accounts with a wallet here.
	api.Set("accountFree", js.FuncOf(func(_ js.Value, a []js.Value) any {
		user, server := argStr(a, 0), argStr(a, 1)
		return promise(func() (any, error) {
			_, _, tower := wallet.ServerURLs(strings.TrimRight(server, "/"))
			return wallet.AccountNameFree(tower, user)
		})
	}))
	api.Set("signUp", js.FuncOf(func(_ js.Value, a []js.Value) any {
		user, password, server, device, progress := argStr(a, 0), argStr(a, 1), argStr(a, 2), argStr(a, 3), argAt(a, 4)
		return promise(func() (any, error) { return bw.signUp(user, password, server, device, progressOf(progress)) })
	}))
	// makeAccount(user, password, server, device): makes an account for the
	// wallet running now (one kept only in this browser), so the same wallet,
	// coins and vaults included, can be signed in to elsewhere. Answers {name, code}.
	api.Set("makeAccount", js.FuncOf(func(_ js.Value, a []js.Value) any {
		user, password, server, device := argStr(a, 0), argStr(a, 1), argStr(a, 2), argStr(a, 3)
		return promise(func() (any, error) { return bw.makeAccount(user, password, server, device) })
	}))
	// signIn(user, password, server, device, progress, code): code is the
	// authenticator app's, for an account with two-step sign-in on; without
	// one such an account answers an error starting "twostep:".
	api.Set("signIn", js.FuncOf(func(_ js.Value, a []js.Value) any {
		user, password, server, device, progress, code := argStr(a, 0), argStr(a, 1), argStr(a, 2), argStr(a, 3), argAt(a, 4), argStr(a, 5)
		return promise(func() (any, error) { return bw.signIn(user, password, "", code, server, device, progressOf(progress)) })
	}))
	api.Set("recover", js.FuncOf(func(_ js.Value, a []js.Value) any {
		user, code, password, server, device, progress := argStr(a, 0), argStr(a, 1), argStr(a, 2), argStr(a, 3), argStr(a, 4), argAt(a, 5)
		return promise(func() (any, error) { return bw.signIn(user, password, code, "", server, device, progressOf(progress)) })
	}))
	api.Set("resume", js.FuncOf(func(_ js.Value, a []js.Value) any {
		user, server, progress, pin := argStr(a, 0), argStr(a, 1), argAt(a, 2), argStr(a, 3)
		return promise(func() (any, error) { return bw.resume(user, server, pin, progressOf(progress)) })
	}))
	api.Set("deleteAccount", js.FuncOf(func(_ js.Value, a []js.Value) any {
		password, code, remove := argStr(a, 0), argStr(a, 1), argAt(a, 2).Truthy()
		return promise(func() (any, error) { return bw.deleteAccount(password, code, remove) })
	}))
	api.Set("signOut", js.FuncOf(func(_ js.Value, _ []js.Value) any {
		return promise(func() (any, error) { return nil, bw.signOut() })
	}))
	api.Set("accounts", js.FuncOf(func(_ js.Value, _ []js.Value) any {
		return promise(func() (any, error) {
			out := js.Global().Get("Array").New()
			for _, n := range browserAccounts() {
				out.Call("push", n)
			}
			return out, nil
		})
	}))
	// wallets(): the names of the wallets kept in this browser.
	api.Set("wallets", js.FuncOf(func(_ js.Value, _ []js.Value) any {
		return promise(func() (any, error) {
			out := js.Global().Get("Array").New()
			for _, n := range browserWallets() {
				out.Call("push", n)
			}
			return out, nil
		})
	}))
	// rob(move): a try on the page where the visitor plays the exchange
	// (app_rob.go, web/rob.js); "" only gets the vault ready. It answers JSON.
	api.Set("rob", js.FuncOf(func(_ js.Value, a []js.Value) any {
		move := argStr(a, 0)
		return promise(func() (any, error) {
			out, err := robPage(move)
			if err != nil {
				return nil, err
			}
			b, err := json.Marshal(out)
			return string(b), err
		})
	}))
	js.Global().Set("castlekeepWallet", api)
	fmt.Println("Castlekeep browser wallet (test networks only): your keys stay in this browser.")
	if f := js.Global().Get("castlekeepLoaded"); f.Type() == js.TypeFunction {
		f.Invoke()
	}
	select {}
}

func progressOf(f js.Value) func(string) {
	return func(s string) {
		if f.Type() == js.TypeFunction {
			f.Invoke(s)
		}
	}
}

func (b *browserWallet) start(name, server, pin string, progress func(string)) (any, error) {
	name = strings.TrimSpace(name)
	if name == "" || !basics.ValidName(name) {
		return nil, basics.UserErr("Use only letters, digits, - and _ in your wallet's name (up to 32).")
	}
	keys, err := pinKeys(walletFile(name), pin)
	if err != nil {
		return nil, err
	}
	return b.run(name, server, false, keys, progress, nil, nil)
}

// pinKeys opens the files a wallet may be kept in with its PIN, if they have
// one, before anything is asked over the network. A wallet on the public test
// networks is in publicFolder.
func pinKeys(file, pin string) (map[string]*store.SealKey, error) {
	keys := map[string]*store.SealKey{}
	for _, f := range []string{publicFolder + "/" + file, file} {
		data, err := store.ReadStored(f)
		if err != nil {
			continue
		}
		if sf, sealed := store.AsSealed(data); sealed {
			if keys[f], err = wallet.OpenPin(sf, pin); err != nil {
				return nil, err
			}
		}
	}
	return keys, nil
}

// running is the wallet the page may use now.
func (b *browserWallet) running() (*wallet.Wallet, string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.w == nil || b.page == nil:
		return nil, "", errors.New("the wallet hasn't started yet")
	case b.locked:
		return nil, "", wallet.ErrPinAsk
	}
	return b.w, b.file, nil
}

func (b *browserWallet) pin(op, pin, new string) (any, error) {
	b.mu.Lock()
	w, locked := b.w, b.locked
	if b.page == nil {
		w = nil
	}
	b.mu.Unlock()
	if w == nil {
		return nil, errors.New("the wallet hasn't started yet")
	}
	setLocked := func(on bool) {
		b.mu.Lock()
		b.locked = on
		b.mu.Unlock()
	}
	switch {
	case op == "state":
		out := js.Global().Get("Object").New()
		out.Set("on", w.HasPin())
		out.Set("locked", locked)
		return out, nil
	case op == "lock":
		if !w.HasPin() {
			return nil, basics.UserErr("Set a PIN first.")
		}
		setLocked(true)
		return true, nil
	case op == "unlock":
		if err := w.PinIs(pin); err != nil {
			return nil, err
		}
		setLocked(false)
		return true, nil
	case locked:
		return nil, wallet.ErrPinAsk
	case op == "set" && new == "":
		return nil, basics.UserErr("Type a PIN.")
	case op == "set":
		return true, w.SetPin(pin, new)
	case op == "off":
		return true, w.SetPin(pin, "")
	}
	return nil, errors.New("unknown PIN action")
}

// run starts a wallet: the one this browser keeps under name, or with acct
// the wallet of the account called name. keys open the files that have a PIN.
// before gets the wallet's file name before it is read; prep runs once it is
// read, before the wallet starts talking to the exchange.
func (b *browserWallet) run(name, server string, acct bool, keys map[string]*store.SealKey, progress func(string), before func(file string) error,
	prep func(w *wallet.Wallet, tower string, loaded bool) error) (any, error) {
	b.mu.Lock()
	switch {
	case b.page != nil && strings.EqualFold(b.name, name):
		b.mu.Unlock()
		return b.name, nil
	case b.page != nil || b.starting:
		b.mu.Unlock()
		return nil, basics.UserErr("Another wallet is already running in this tab. Reload the page to switch.")
	}
	b.starting = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.starting = false
		b.mu.Unlock()
	}()

	server = strings.TrimRight(server, "/")
	chains, exch, tower := wallet.ServerURLs(server)
	var (
		cfgs map[string]nodes.UTXOConfig
		rpc  map[string]string
		eps  map[string]*nodes.EthEndpoint
	)
	for {
		c, r, e, waiting, err := readChains(chains)
		if err == nil && waiting == "" {
			cfgs, rpc, eps = c, r, e
			break
		}
		if err != nil && (basics.Lost(err) || strings.Contains(err.Error(), "Couldn't reach")) {
			progress("Your server isn't answering yet. Trying again…")
		} else if err != nil {
			progress("Can't reach the server's test chains yet (" + err.Error() + "). Trying again…")
		} else {
			progress("Waiting for the server's test chains. " + waiting)
		}
		time.Sleep(3 * time.Second)
	}
	// A page can only reach the Bitcoin and Litecoin nodes through the chains
	// service's gateway. The public EVM test networks' nodes take calls from any
	// page; a private EVM test node on this computer is reached through
	// go run . web (evmPass, app_web.go).
	for id := range cfgs {
		rpc[id] = chains + "/rpc/" + id
	}
	for id, ep := range eps {
		if ep != nil && !ep.Public {
			ep.URL = server + "/evm/" + id
		}
	}
	progress("Opening your wallet…")
	w, err := wallet.NewWallet(exch, cfgs, rpc)
	if err != nil {
		return nil, basics.UserErr("Couldn't reach the server's test nodes: %v", err)
	}
	for _, c := range nodes.EVMAll() {
		if ep := eps[c.ID]; ep != nil {
			w.AttachEVM(c.ID, *ep)
			if ep.Public {
				w.EVM[c.ID].Lookup = nodes.LookupContract(chains, c.ID)
			}
		}
	}
	file := walletFile(name)
	if acct {
		file = accountFile(name)
	}
	if onPublic(cfgs, eps) {
		file = publicFolder + "/" + file
	}
	if before != nil {
		if err := before(file); err != nil {
			return nil, err
		}
	}
	w.ListExchanges(chains, server) // the other exchanges (wallet/exchanges.go)
	w.Seal = keys[file]             // its PIN (wallet/pin.go)
	loaded, err := w.Load(file)
	if err != nil {
		return nil, basics.UserErr("Couldn't open the wallet kept in this browser: %v", err)
	}
	if !loaded {
		w.SetName(name)
	}
	if prep != nil {
		if err := prep(w, tower, loaded); err != nil {
			return nil, err
		}
	}
	w.GoByUser() // (after prep, which may have made the account)
	w.SaveTo(file)
	w.SetServer(server)
	w.BackupAt(tower) // wallet/backup.go
	if w.TowerURL() == "" && wallet.TowerAnswers(tower) {
		w.UseTower(tower)
	}
	w.FindExchanges()
	engines := wallet.WalletEngines(w, cfgs, eps, chains, loaded, func(s string) { fmt.Println(s) })
	page := walletHandler(w, engines)
	shown := w.Name
	if shown == "" {
		shown = name
	}
	b.mu.Lock()
	b.w, b.page, b.name, b.file = w, page, shown, file
	b.mu.Unlock()
	return shown, nil
}

func (b *browserWallet) serve(method, url, body string) (any, error) {
	b.mu.Lock()
	page, locked := b.page, b.locked
	b.mu.Unlock()
	if page == nil {
		return nil, errors.New("the wallet hasn't started yet")
	}
	if locked {
		return nil, wallet.ErrPinAsk
	}
	req, err := http.NewRequest(method, "http://wallet"+url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := &pageResponse{h: http.Header{}}
	page.ServeHTTP(rec, req)
	if rec.code == 0 {
		rec.code = http.StatusOK
	}
	out := js.Global().Get("Object").New()
	out.Set("status", rec.code)
	out.Set("type", rec.h.Get("Content-Type"))
	out.Set("body", rec.body.String())
	return out, nil
}

// pageResponse collects one answer of the wallet's page handler.
type pageResponse struct {
	h    http.Header
	code int
	body bytes.Buffer
}

func (r *pageResponse) Header() http.Header { return r.h }
func (r *pageResponse) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}
func (r *pageResponse) Write(p []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.body.Write(p)
}

func (b *browserWallet) backup() (any, error) {
	w, _, err := b.running()
	if err != nil {
		return nil, err
	}
	w.Save()
	w.Mu.Lock()
	data, why := w.LastSaved, w.SaveErr
	w.Mu.Unlock()
	if data == nil || why != "" {
		return nil, basics.UserErr("The browser wouldn't keep the wallet: %s", why)
	}
	// Without the PIN, if there is one: a backup is also the way back in
	// for whoever forgets it.
	out := js.Global().Get("Object").New()
	out.Set("name", w.Name)
	out.Set("text", string(data))
	return out, nil
}

func (b *browserWallet) restore(text string, replace bool) (any, error) {
	b.mu.Lock()
	locked := b.locked
	b.mu.Unlock()
	if locked {
		return nil, wallet.ErrPinAsk
	}
	var s struct {
		Version int
		Name    string
		Chains  map[string]struct{ Tag string }
		EVM     map[string]json.RawMessage
	}
	if err := json.Unmarshal([]byte(text), &s); err != nil || s.Chains == nil {
		if _, sealed := store.AsSealed([]byte(text)); sealed {
			return nil, basics.UserErr("That file has a password. Start that wallet once with -remove-password to save it plain, then load it here.")
		}
		return nil, basics.UserErr("That isn't a Castlekeep wallet file.")
	}
	if s.Version != store.SaveVersion {
		return nil, basics.UserErr("That wallet was saved by a different version of Castlekeep.")
	}
	name := s.Name
	if name == "" || !basics.ValidName(name) {
		name = "restored"
	}
	file := walletFile(name)
	if s.Chains["btc"].Tag == nodes.SignetBlock1 || (len(s.Chains) == 0 && len(s.EVM) > 0) {
		file = publicFolder + "/" + file
	}
	if old, err := store.ReadStored(file); err == nil && !bytes.Equal(old, []byte(text)) && !replace {
		return nil, errors.New("exists") // the page asks before replacing
	}
	b.mu.Lock()
	if b.w != nil && b.file == file {
		// The running wallet must not save over the backup before the page reloads.
		b.w.Mu.Lock()
		b.w.File = ""
		b.w.Mu.Unlock()
	}
	b.mu.Unlock()
	data, err := wallet.OpenedFrom([]byte(text), 0) // (wallet/backup.go)
	if err == nil {
		err = store.WriteStored(file, data)
	}
	if err != nil {
		return nil, err
	}
	return name, nil
}

// restoreServer restores the backup a server's watchtower keeps under a
// wallet's name and password (wallet/backup.go).
func (b *browserWallet) restoreServer(name, password, server string, replace bool) (any, error) {
	_, _, tower := wallet.ServerURLs(strings.TrimRight(server, "/"))
	data, saved, err := wallet.FetchBackup(tower, name, password)
	if err != nil {
		return nil, err
	}
	got, err := b.restore(string(data), replace)
	if err != nil {
		return nil, err
	}
	out := js.Global().Get("Object").New()
	out.Set("name", got)
	out.Set("saved", saved)
	return out, nil
}

// browserWallets lists the names of the wallets kept in this browser.
func browserWallets() []string {
	ls := localStore()
	if ls.IsUndefined() || ls.IsNull() {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for i := 0; i < ls.Get("length").Int(); i++ {
		k := ls.Call("key", i)
		if k.Type() != js.TypeString {
			continue
		}
		key := strings.TrimPrefix(k.String(), storePrefix)
		if key == k.String() || !strings.HasSuffix(key, ".json") {
			continue
		}
		base := key[strings.LastIndex(key, "/")+1:]
		if !strings.HasPrefix(base, "wallet-") || strings.Contains(key, accountsFolder+"/") {
			continue
		}
		var s struct {
			Name string
			Pin  *store.PinSeal `json:"pin"` // one with a PIN says it there
		}
		name := strings.TrimSuffix(strings.TrimPrefix(base, "wallet-"), ".json")
		if json.Unmarshal([]byte(ls.Call("getItem", k).String()), &s) == nil {
			if s.Pin != nil {
				s.Name = s.Pin.Name
			}
			if s.Name != "" {
				name = s.Name
			}
		}
		if !seen[strings.ToLower(name)] {
			seen[strings.ToLower(name)] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// ------------------------------------------------------------------ storage

func localStore() js.Value { return js.Global().Get("localStorage") }

func readBrowser(path string) ([]byte, error) {
	ls := localStore()
	if ls.IsUndefined() || ls.IsNull() {
		return nil, errors.New("this browser has no storage for the wallet")
	}
	v := ls.Call("getItem", storePrefix+path)
	if v.Type() != js.TypeString {
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	return []byte(v.String()), nil
}

func writeBrowser(path string, data []byte) (err error) {
	ls := localStore()
	if ls.IsUndefined() || ls.IsNull() {
		return errors.New("this browser has no storage for the wallet")
	}
	defer func() {
		// setItem throws when the browser's storage is full or turned off.
		if r := recover(); r != nil {
			err = fmt.Errorf("the browser wouldn't keep the wallet: %v", r)
		}
	}()
	ls.Call("setItem", storePrefix+path, string(data))
	if strings.Contains(path, accountsFolder+"/") {
		// When it was saved here, to compare with the server's copy at sign-in.
		ls.Call("setItem", storePrefix+path+".at", fmt.Sprint(time.Now().UnixMilli()))
	}
	return nil
}

// ------------------------------------------------------------------ calls from the page

// promise runs fn on its own goroutine (a call from the page mustn't wait on
// the network) and answers its result as a JavaScript Promise.
func promise(fn func() (any, error)) js.Value {
	var run js.Func
	run = js.FuncOf(func(_ js.Value, a []js.Value) any {
		resolve, reject := a[0], a[1]
		go func() {
			defer run.Release()
			v, err := fn()
			if err != nil {
				reject.Invoke(js.Global().Get("Error").New(err.Error()))
				return
			}
			resolve.Invoke(v)
		}()
		return nil
	})
	return js.Global().Get("Promise").New(run)
}

func argAt(a []js.Value, i int) js.Value {
	if i < len(a) {
		return a[i]
	}
	return js.Undefined()
}

func argStr(a []js.Value, i int) string {
	if v := argAt(a, i); v.Type() == js.TypeString {
		return v.String()
	}
	return ""
}

// ------------------------------------------------------------------ accounts

// accountsFolder holds the wallets of accounts (wallet/accounts.go), apart
// from the wallets kept only in this browser.
const accountsFolder = "accounts"

func accountFile(user string) string {
	return accountsFolder + "/wallet-" + strings.ToLower(user) + ".json"
}

func (b *browserWallet) signUp(user, password, server, device string, progress func(string)) (any, error) {
	if _, err := basics.AcctUser(user); err != nil {
		return nil, err
	}
	if _, err := wallet.PasswordKeys(user, password); err != nil { // a short password is refused before anything starts
		return nil, err
	}
	_, _, tower := wallet.ServerURLs(strings.TrimRight(server, "/"))
	if free, err := wallet.AccountNameFree(tower, user); err != nil {
		return nil, err
	} else if !free {
		return nil, basics.UserErr("The username %s is taken. Pick another.", strings.TrimSpace(user))
	}
	var code string
	before := func(file string) error {
		// A wallet left here from an account this server no longer has is
		// kept aside, not overwritten.
		if old, err := store.ReadStored(file); err == nil {
			aside := strings.TrimSuffix(file, ".json") + fmt.Sprintf("-old-%d.json", time.Now().UnixMilli())
			if err := store.WriteStored(aside, old); err != nil {
				return err
			}
			removeStored(file)
		}
		return nil
	}
	prep := func(w *wallet.Wallet, tower string, loaded bool) error {
		progress("Locking your wallet with your password and sending it to the server…")
		var err error
		code, err = w.AccountSignUp(tower, user, password, device)
		return err
	}
	name, err := b.run(strings.TrimSpace(user), server, true, nil, progress, before, prep)
	if err != nil {
		return nil, err
	}
	b.watch()
	out := js.Global().Get("Object").New()
	out.Set("name", name)
	out.Set("code", code)
	return out, nil
}

// makeAccount turns the running wallet, kept only in this browser, into an
// account's wallet: the account is made with this wallet's first copy, then
// the wallet's file moves to the accounts folder here (the old file goes, so
// "No account" doesn't open a second copy of it).
func (b *browserWallet) makeAccount(user, password, server, device string) (any, error) {
	if _, err := basics.AcctUser(user); err != nil {
		return nil, err
	}
	if _, err := wallet.PasswordKeys(user, password); err != nil {
		return nil, err
	}
	w, file, err := b.running()
	if err != nil {
		return nil, err
	}
	if u := w.AccountUser(); u != "" {
		return nil, basics.UserErr("This wallet already belongs to the account %s.", u)
	}
	_, _, tower := wallet.ServerURLs(strings.TrimRight(server, "/"))
	if free, err := wallet.AccountNameFree(tower, user); err != nil {
		return nil, err
	} else if !free {
		return nil, basics.UserErr("The username %s is taken. Pick another.", strings.TrimSpace(user))
	}
	moved := accountFile(user)
	if strings.HasPrefix(file, publicFolder+"/") {
		moved = publicFolder + "/" + moved
	}
	if old, err := store.ReadStored(moved); err == nil {
		// A wallet left here from an account this server no longer has is kept aside.
		if err := store.WriteStored(strings.TrimSuffix(moved, ".json")+fmt.Sprintf("-old-%d.json", time.Now().UnixMilli()), old); err != nil {
			return nil, err
		}
		removeStored(moved)
	}
	code, err := w.AccountSignUp(tower, user, password, device)
	if err != nil {
		return nil, err
	}
	w.GoByUser()
	w.SaveTo(moved)
	if _, err := store.ReadStored(moved); err != nil {
		return nil, basics.UserErr("The account is made, but this browser wouldn't keep the wallet under it: %v. Sign in to it.", err)
	}
	removeStored(file)
	b.mu.Lock()
	b.file = moved
	b.mu.Unlock()
	b.watch()
	out := js.Global().Get("Object").New()
	out.Set("name", strings.TrimSpace(user))
	out.Set("code", code)
	return out, nil
}

// signIn signs in with the password (and a code from an authenticator app
// with two-step sign-in on), or with the recovery code (code != ""), which
// then sets password as the new one.
func (b *browserWallet) signIn(user, password, code, appCode, server, device string, progress func(string)) (any, error) {
	if _, err := basics.AcctUser(user); err != nil {
		return nil, err
	}
	_, _, tower := wallet.ServerURLs(strings.TrimRight(server, "/"))
	progress("Checking the password (a few seconds)…")
	var c *wallet.AccountCopy
	var err error
	if code != "" {
		c, err = wallet.AccountRecover(tower, user, code, password, device)
	} else {
		c, err = wallet.AccountSignInCode(tower, user, password, appCode, device)
	}
	if err != nil {
		if strings.Contains(err.Error(), watchtower.TwoStepAsk) {
			return nil, basics.UserErr("twostep:%s", watchtower.TwoStepAsk)
		}
		return nil, err
	}
	pinOff := false
	before := func(file string) error {
		// The copy kept in this browser wins if it's the newer one (changes
		// not sent before the page closed). One locked with a PIN is opened with
		// the account's own key, and the PIN goes: whoever forgot it signs in like this.
		use := c.File
		if local, err := store.ReadStored(file); err == nil {
			if sf, sealed := store.AsSealed(local); sealed {
				if plain, err := wallet.OpenSpare(sf, c.Rec.Key); err == nil {
					local, pinOff = plain, true
				}
			}
			if !c.Is(local) { // another wallet under the same name: kept aside
				if err := store.WriteStored(strings.TrimSuffix(file, ".json")+fmt.Sprintf("-old-%d.json", time.Now().UnixMilli()), local); err != nil {
					return err
				}
			} else if c.Newer(local, storedAt(file)) {
				if f, err := c.WithSession(local); err == nil {
					use = f
				}
			}
		}
		return store.WriteStored(file, use)
	}
	name, err := b.run(c.User, server, true, nil, progress, before, nil)
	if err != nil {
		return nil, err
	}
	wallet.PinRight() // (a password beats a PIN)
	b.watch()
	out := js.Global().Get("Object").New()
	out.Set("name", name)
	out.Set("user", c.User)
	out.Set("elsewhere", c.Elsewhere)
	out.Set("since", c.Since)
	out.Set("twoStepOff", c.TwoStepOff)
	out.Set("code", c.NewCode) // after a recovery: the new recovery code, to show once
	out.Set("pinOff", pinOff)
	return out, nil
}

// resume opens the wallet of an account kept in this browser, if this is
// still the signed-in device.
func (b *browserWallet) resume(user, server, pin string, progress func(string)) (any, error) {
	if _, err := basics.AcctUser(user); err != nil {
		return nil, err
	}
	keys, err := pinKeys(accountFile(user), pin)
	if err != nil {
		return nil, err
	}
	before := func(file string) error {
		if _, err := store.ReadStored(file); err != nil {
			return basics.UserErr("elsewhere:This browser doesn't have the wallet of %s any more. Sign in.", user)
		}
		return nil
	}
	prep := func(w *wallet.Wallet, tower string, loaded bool) error {
		if w.AccountUser() == "" {
			return basics.UserErr("elsewhere:Sign in to %s again.", user)
		}
		w.BackupAt(tower)
		err := w.AccountStillHere()
		if wallet.SignedOut(err) || wallet.AccountGone(err) {
			return basics.UserErr("elsewhere:%s", strings.TrimPrefix(err.Error(), "The watchtower said: "))
		}
		return nil // or the server can't say just now: the check runs again soon (watch)
	}
	name, err := b.run(user, server, true, keys, progress, before, prep)
	if err != nil {
		return nil, err
	}
	b.watch()
	return name, nil
}

// watch checks every AcctCheckEvery that this is still the signed-in device.
// If not, the page is told (castlekeepElsewhere), which reloads it; the
// wallet stops saving meanwhile.
func (b *browserWallet) watch() {
	b.mu.Lock()
	w := b.w
	b.mu.Unlock()
	go func() {
		for {
			time.Sleep(wallet.AcctCheckEvery)
			err := w.AccountStillHere()
			if !wallet.SignedOut(err) {
				continue
			}
			msg := err.Error()
			b.mu.Lock()
			b.page = nil // no more calls from the page
			b.mu.Unlock()
			w.Mu.Lock()
			w.File = "" // and no more saves here: the other device's copy is the one that counts
			w.Mu.Unlock()
			if f := js.Global().Get("castlekeepElsewhere"); f.Type() == js.TypeFunction {
				f.Invoke(strings.TrimPrefix(msg, "The watchtower said: "))
			}
			return
		}
	}()
}

func (b *browserWallet) signOut() error {
	w, file, err := b.running()
	if err != nil {
		return err
	}
	if err := w.AccountSignOut(); err != nil {
		return err
	}
	b.gone(w, file)
	return nil
}

// gone stops the wallet and removes it from this browser.
func (b *browserWallet) gone(w *wallet.Wallet, file string) {
	b.mu.Lock()
	b.page = nil
	b.mu.Unlock()
	w.Mu.Lock()
	w.File = ""
	w.Mu.Unlock()
	removeStored(file)
	removeStored(file + ".at")
}

// deleteAccount deletes the wallet's account and the copy on the server. The
// wallet itself stays in this browser, without an account, or goes too.
func (b *browserWallet) deleteAccount(password, code string, remove bool) (any, error) {
	w, file, err := b.running()
	if err != nil {
		return nil, err
	}
	if remove {
		if err := w.NothingOpen(); err != nil {
			return nil, err
		}
	}
	user := w.AccountUser()
	if err := w.AccountDelete(password, code); err != nil {
		return nil, err
	}
	out := js.Global().Get("Object").New()
	if remove {
		w.StopTower() // best effort: with every vault closed it has nothing to watch
		b.gone(w, file)
		return out, nil
	}
	folder := ""
	if strings.HasPrefix(file, publicFolder+"/") {
		folder = publicFolder + "/"
	}
	name := user
	for i := 2; ; i++ { // not over another wallet of that name
		if _, err := store.ReadStored(folder + walletFile(name)); err != nil {
			break
		}
		name = fmt.Sprintf("%s-%d", user, i)
	}
	w.Mu.Lock()
	w.Name = name // only the label: SetName would change its id at the exchange too
	w.Mu.Unlock()
	moved := folder + walletFile(name)
	w.SaveTo(moved)
	if _, err := store.ReadStored(moved); err != nil {
		w.SaveTo(file)
		return nil, basics.UserErr("The account is deleted, but this browser wouldn't keep the wallet under another name: %v. Download a backup now.", err)
	}
	removeStored(file)
	removeStored(file + ".at")
	b.mu.Lock()
	b.file, b.name = moved, name
	b.mu.Unlock()
	out.Set("name", name)
	return out, nil
}

// storedAt is when this browser last saved a file (accounts only), or zero.
func storedAt(file string) time.Time {
	data, err := store.ReadStored(file + ".at")
	if err != nil {
		return time.Time{}
	}
	var ms int64
	fmt.Sscan(string(data), &ms)
	return time.UnixMilli(ms)
}

func removeStored(path string) {
	if ls := localStore(); !ls.IsUndefined() && !ls.IsNull() {
		ls.Call("removeItem", storePrefix+path)
	}
}

// browserAccounts lists the accounts whose wallet this browser keeps.
func browserAccounts() []string {
	ls := localStore()
	if ls.IsUndefined() || ls.IsNull() {
		return nil
	}
	var out []string
	for i := 0; i < ls.Get("length").Int(); i++ {
		k := ls.Call("key", i)
		if k.Type() != js.TypeString {
			continue
		}
		key := k.String()
		if !strings.Contains(key, accountsFolder+"/wallet-") || !strings.HasSuffix(key, ".json") || strings.Contains(key, "-old-") {
			continue
		}
		var s struct {
			Backup *wallet.WBackupRec
			Pin    *store.PinSeal `json:"pin"`
		}
		if json.Unmarshal([]byte(ls.Call("getItem", k).String()), &s) != nil {
			continue
		}
		if s.Backup != nil && s.Backup.User != "" {
			out = append(out, s.Backup.User)
		} else if s.Pin != nil && s.Pin.User != "" {
			out = append(out, s.Pin.User)
		}
	}
	sort.Strings(out)
	return out
}
