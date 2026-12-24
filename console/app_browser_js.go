//go:build js

package main

// The browser wallet: this same wallet program, built for the browser
// (GOOS=js GOARCH=wasm, see app_web.go) and run inside the wallet page by
// web/boot.js. Its keys are made and kept in the browser's own storage
// (localStorage) and never sent anywhere. It talks only to the server the
// page came from: the chains service's gateway, the exchange and the
// watchtower, at /chains, /exchange and /tower. The page's /api/... calls
// come here instead of going to a program on the computer.
// Test networks only.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"sort"
	"strings"
	"sync"
	"syscall/js"
	"time"
)

// storePrefix starts the name of everything the wallet keeps in the
// browser's storage, so it doesn't mix with the page's own settings.
const storePrefix = "castlekeep:"

type browserWallet struct {
	mu       sync.Mutex
	w        *Wallet
	page     http.Handler
	name     string
	file     string
	starting bool
}

var bw browserWallet

// browserMain sets the wallet up for the page and waits for its calls.
func browserMain() bool {
	readStored, writeStored = readBrowser, writeBrowser
	api := js.Global().Get("Object").New()
	// start(name, server, onProgress): starts the wallet called name (a new
	// one if this browser has none by that name) against server.
	api.Set("start", js.FuncOf(func(_ js.Value, a []js.Value) any {
		name, server, progress := argStr(a, 0), argStr(a, 1), argAt(a, 2)
		return promise(func() (any, error) { return bw.start(name, server, progressOf(progress)) })
	}))
	// api(method, url, body): one of the page's /api/... calls. It answers
	// {status, type, body}.
	api.Set("api", js.FuncOf(func(_ js.Value, a []js.Value) any {
		method, url, body := argStr(a, 0), argStr(a, 1), argStr(a, 2)
		return promise(func() (any, error) { return bw.serve(method, url, body) })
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
	// (watchtower_backup.go), keeps it in this browser like restore, and answers
	// {name, saved}.
	api.Set("restoreServer", js.FuncOf(func(_ js.Value, a []js.Value) any {
		name, password, server, replace := argStr(a, 0), argStr(a, 1), argStr(a, 2), len(a) > 3 && a[3].Truthy()
		return promise(func() (any, error) { return bw.restoreServer(name, password, server, replace) })
	}))
	// Accounts (watchtower_accounts.go). accountFree(user, server): is the
	// username free? signUp(user, password, server, device, onProgress):
	// a new wallet and account, answers {name, code}. signIn(user, password,
	// server, device, onProgress) and recover(user, code, newPassword,
	// server, device, onProgress): answer {name, elsewhere, since}.
	// resume(user, server, onProgress): opens the wallet of an account kept
	// in this browser (an error starting "elsewhere:" if another device
	// signed in since). signOut(): sends the newest copy, signs out and
	// removes the wallet from this browser. accounts(): the accounts with a
	// wallet here.
	api.Set("accountFree", js.FuncOf(func(_ js.Value, a []js.Value) any {
		user, server := argStr(a, 0), argStr(a, 1)
		return promise(func() (any, error) {
			_, _, tower := serverURLs(strings.TrimRight(server, "/"))
			return AccountNameFree(tower, user)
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
		user, server, progress := argStr(a, 0), argStr(a, 1), argAt(a, 2)
		return promise(func() (any, error) { return bw.resume(user, server, progressOf(progress)) })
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

func (b *browserWallet) start(name, server string, progress func(string)) (any, error) {
	name = strings.TrimSpace(name)
	if name == "" || !validName(name) {
		return nil, userErr("Use only letters, digits, - and _ in your wallet's name (up to 32).")
	}
	return b.run(name, server, false, progress, nil, nil)
}

// run starts a wallet: the one this browser keeps under name, or with acct
// the wallet of the account called name. before gets the wallet's file name
// before it is read; prep runs once it is read, before the wallet starts
// talking to the exchange.
func (b *browserWallet) run(name, server string, acct bool, progress func(string), before func(file string) error,
	prep func(w *Wallet, tower string, loaded bool) error) (any, error) {
	b.mu.Lock()
	switch {
	case b.page != nil && strings.EqualFold(b.name, name):
		b.mu.Unlock()
		return b.name, nil
	case b.page != nil || b.starting:
		b.mu.Unlock()
		return nil, userErr("Another wallet is already running in this tab. Reload the page to switch.")
	}
	b.starting = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.starting = false
		b.mu.Unlock()
	}()

	server = strings.TrimRight(server, "/")
	chains, exch, tower := serverURLs(server)
	var (
		cfgs map[string]UTXOConfig
		rpc  map[string]string
		eps  map[string]*EthEndpoint
	)
	for {
		c, r, e, waiting, err := readChains(chains)
		if err == nil && waiting == "" {
			cfgs, rpc, eps = c, r, e
			break
		}
		if err != nil {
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
	w, err := NewWallet(exch, cfgs, rpc)
	if err != nil {
		return nil, userErr("Couldn't reach the server's test nodes: %v", err)
	}
	for _, c := range evmChains {
		if ep := eps[c.ID]; ep != nil {
			w.AttachEVM(c.ID, *ep)
			if ep.Public {
				w.evm[c.ID].lookup = lookupContract(chains, c.ID)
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
	w.ListExchanges(chains, server) // the other exchanges (wallet_exchanges.go)
	loaded, err := w.Load(file)
	if err != nil {
		return nil, userErr("Couldn't open the wallet kept in this browser: %v", err)
	}
	if !loaded {
		w.SetName(name)
	}
	if prep != nil {
		if err := prep(w, tower, loaded); err != nil {
			return nil, err
		}
	}
	w.SaveTo(file)
	w.SetServer(server)
	w.BackupAt(tower) // watchtower_backup.go
	if w.TowerURL() == "" && towerAnswers(tower) {
		w.UseTower(tower)
	}
	w.FindExchanges()
	engines := walletEngines(w, cfgs, eps, chains, loaded, func(s string) { fmt.Println(s) })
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
	page := b.page
	b.mu.Unlock()
	if page == nil {
		return nil, errors.New("the wallet hasn't started yet")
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
	b.mu.Lock()
	w, file := b.w, b.file
	b.mu.Unlock()
	if w == nil {
		return nil, errors.New("the wallet hasn't started yet")
	}
	w.Save()
	data, err := readStored(file)
	if err != nil {
		return nil, err
	}
	out := js.Global().Get("Object").New()
	out.Set("name", w.Name)
	out.Set("text", string(data))
	return out, nil
}

func (b *browserWallet) restore(text string, replace bool) (any, error) {
	var s struct {
		Version int
		Name    string
		Chains  map[string]struct{ Tag string }
		EVM     map[string]json.RawMessage
	}
	if err := json.Unmarshal([]byte(text), &s); err != nil || s.Chains == nil {
		if _, sealed := asSealed([]byte(text)); sealed {
			return nil, userErr("That file has a password. Start that wallet once with -remove-password to save it plain, then load it here.")
		}
		return nil, userErr("That isn't a Castlekeep wallet file.")
	}
	if s.Version != saveVersion {
		return nil, userErr("That wallet was saved by a different version of Castlekeep.")
	}
	name := s.Name
	if name == "" || !validName(name) {
		name = "restored"
	}
	file := walletFile(name)
	if s.Chains["btc"].Tag == signetBlock1 || (len(s.Chains) == 0 && len(s.EVM) > 0) {
		file = publicFolder + "/" + file
	}
	if old, err := readStored(file); err == nil && !bytes.Equal(old, []byte(text)) && !replace {
		return nil, errors.New("exists") // the page asks before replacing
	}
	b.mu.Lock()
	if b.w != nil && b.file == file {
		// The running wallet must not save over the backup before the page reloads.
		b.w.mu.Lock()
		b.w.file = ""
		b.w.mu.Unlock()
	}
	b.mu.Unlock()
	data, err := openedFrom([]byte(text), 0) // (watchtower_backup.go)
	if err == nil {
		err = writeStored(file, data)
	}
	if err != nil {
		return nil, err
	}
	return name, nil
}

// restoreServer restores the backup a server's watchtower keeps under a
// wallet's name and password (watchtower_backup.go).
func (b *browserWallet) restoreServer(name, password, server string, replace bool) (any, error) {
	_, _, tower := serverURLs(strings.TrimRight(server, "/"))
	data, saved, err := FetchBackup(tower, name, password)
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
		var s struct{ Name string }
		name := strings.TrimSuffix(strings.TrimPrefix(base, "wallet-"), ".json")
		if json.Unmarshal([]byte(ls.Call("getItem", k).String()), &s) == nil && s.Name != "" {
			name = s.Name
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

// accountsFolder holds the wallets of accounts (watchtower_accounts.go), apart
// from the wallets kept only in this browser.
const accountsFolder = "accounts"

func accountFile(user string) string {
	return accountsFolder + "/wallet-" + strings.ToLower(user) + ".json"
}

func (b *browserWallet) signUp(user, password, server, device string, progress func(string)) (any, error) {
	if _, err := acctUser(user); err != nil {
		return nil, err
	}
	if _, err := passwordKeys(user, password); err != nil { // a short password is refused before anything starts
		return nil, err
	}
	_, _, tower := serverURLs(strings.TrimRight(server, "/"))
	if free, err := AccountNameFree(tower, user); err != nil {
		return nil, err
	} else if !free {
		return nil, userErr("The username %s is taken. Pick another.", strings.TrimSpace(user))
	}
	var code string
	before := func(file string) error {
		// A wallet left here from an account this server no longer has is
		// kept aside, not overwritten.
		if old, err := readStored(file); err == nil {
			aside := strings.TrimSuffix(file, ".json") + fmt.Sprintf("-old-%d.json", time.Now().UnixMilli())
			if err := writeStored(aside, old); err != nil {
				return err
			}
			removeStored(file)
		}
		return nil
	}
	prep := func(w *Wallet, tower string, loaded bool) error {
		progress("Locking your wallet with your password and sending it to the server…")
		var err error
		code, err = w.AccountSignUp(tower, user, password, device)
		return err
	}
	name, err := b.run(strings.TrimSpace(user), server, true, progress, before, prep)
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
	if _, err := acctUser(user); err != nil {
		return nil, err
	}
	if _, err := passwordKeys(user, password); err != nil {
		return nil, err
	}
	b.mu.Lock()
	w, file := b.w, b.file
	b.mu.Unlock()
	if w == nil || file == "" {
		return nil, errors.New("the wallet hasn't started yet")
	}
	if u := w.AccountUser(); u != "" {
		return nil, userErr("This wallet already belongs to the account %s.", u)
	}
	_, _, tower := serverURLs(strings.TrimRight(server, "/"))
	if free, err := AccountNameFree(tower, user); err != nil {
		return nil, err
	} else if !free {
		return nil, userErr("The username %s is taken. Pick another.", strings.TrimSpace(user))
	}
	moved := accountFile(user)
	if strings.HasPrefix(file, publicFolder+"/") {
		moved = publicFolder + "/" + moved
	}
	if old, err := readStored(moved); err == nil {
		// A wallet left here from an account this server no longer has is kept aside.
		if err := writeStored(strings.TrimSuffix(moved, ".json")+fmt.Sprintf("-old-%d.json", time.Now().UnixMilli()), old); err != nil {
			return nil, err
		}
		removeStored(moved)
	}
	code, err := w.AccountSignUp(tower, user, password, device)
	if err != nil {
		return nil, err
	}
	w.SaveTo(moved)
	if _, err := readStored(moved); err != nil {
		return nil, userErr("The account is made, but this browser wouldn't keep the wallet under it: %v. Sign in to it.", err)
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
	if _, err := acctUser(user); err != nil {
		return nil, err
	}
	_, _, tower := serverURLs(strings.TrimRight(server, "/"))
	progress("Checking the password (a few seconds)…")
	var c *AccountCopy
	var err error
	if code != "" {
		c, err = AccountRecover(tower, user, code, password, device)
	} else {
		c, err = AccountSignInCode(tower, user, password, appCode, device)
	}
	if err != nil {
		if strings.Contains(err.Error(), twoStepAsk) {
			return nil, userErr("twostep:%s", twoStepAsk)
		}
		return nil, err
	}
	before := func(file string) error {
		// The copy kept in this browser wins if it's the newer one (changes
		// not sent before the page closed).
		use := c.File
		if local, err := readStored(file); err == nil {
			if !c.Is(local) { // another wallet under the same name: kept aside
				if err := writeStored(strings.TrimSuffix(file, ".json")+fmt.Sprintf("-old-%d.json", time.Now().UnixMilli()), local); err != nil {
					return err
				}
			} else if c.Newer(local, storedAt(file)) {
				if f, err := c.WithSession(local); err == nil {
					use = f
				}
			}
		}
		return writeStored(file, use)
	}
	name, err := b.run(c.User, server, true, progress, before, nil)
	if err != nil {
		return nil, err
	}
	b.watch()
	out := js.Global().Get("Object").New()
	out.Set("name", name)
	out.Set("elsewhere", c.Elsewhere)
	out.Set("since", c.Since)
	out.Set("twoStepOff", c.TwoStepOff)
	return out, nil
}

// resume opens the wallet of an account kept in this browser, if this is
// still the signed-in device.
func (b *browserWallet) resume(user, server string, progress func(string)) (any, error) {
	if _, err := acctUser(user); err != nil {
		return nil, err
	}
	before := func(file string) error {
		if _, err := readStored(file); err != nil {
			return userErr("elsewhere:This browser doesn't have the wallet of %s any more. Sign in.", user)
		}
		return nil
	}
	prep := func(w *Wallet, tower string, loaded bool) error {
		if w.AccountUser() == "" {
			return userErr("elsewhere:Sign in to %s again.", user)
		}
		w.BackupAt(tower)
		err := w.AccountStillHere()
		if err != nil && !strings.Contains(err.Error(), "Couldn't reach") {
			return userErr("elsewhere:%s", strings.TrimPrefix(err.Error(), "The watchtower said: "))
		}
		return nil // can't reach the server: the check runs again soon
	}
	name, err := b.run(user, server, true, progress, before, prep)
	if err != nil {
		return nil, err
	}
	b.watch()
	return name, nil
}

// watch checks every acctCheckEvery that this is still the signed-in device.
// If not, the page is told (castlekeepElsewhere), which reloads it; the
// wallet stops saving meanwhile.
func (b *browserWallet) watch() {
	b.mu.Lock()
	w := b.w
	b.mu.Unlock()
	go func() {
		for {
			time.Sleep(acctCheckEvery)
			err := w.AccountStillHere()
			if err == nil || strings.Contains(err.Error(), "Couldn't reach") {
				continue
			}
			msg := err.Error()
			if !strings.Contains(msg, "another device") && !strings.Contains(msg, "signed out") {
				continue
			}
			b.mu.Lock()
			b.page = nil // no more calls from the page
			b.mu.Unlock()
			w.mu.Lock()
			w.file = "" // and no more saves here: the other device's copy is the one that counts
			w.mu.Unlock()
			if f := js.Global().Get("castlekeepElsewhere"); f.Type() == js.TypeFunction {
				f.Invoke(strings.TrimPrefix(msg, "The watchtower said: "))
			}
			return
		}
	}()
}

func (b *browserWallet) signOut() error {
	b.mu.Lock()
	w, file := b.w, b.file
	b.mu.Unlock()
	if w == nil {
		return errors.New("the wallet hasn't started yet")
	}
	if err := w.AccountSignOut(); err != nil {
		return err
	}
	b.mu.Lock()
	b.page = nil
	b.mu.Unlock()
	w.mu.Lock()
	w.file = ""
	w.mu.Unlock()
	removeStored(file)
	removeStored(file + ".at")
	return nil
}

// storedAt is when this browser last saved a file (accounts only), or zero.
func storedAt(file string) time.Time {
	data, err := readStored(file + ".at")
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
		var s struct{ Backup *wBackupRec }
		if json.Unmarshal([]byte(ls.Call("getItem", k).String()), &s) == nil && s.Backup != nil && s.Backup.User != "" {
			out = append(out, s.Backup.User)
		}
	}
	sort.Strings(out)
	return out
}
