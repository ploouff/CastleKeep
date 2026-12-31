//go:build !js

package main

// Accounts (wallet/accounts.go): sign-up, sign-in on another device (which
// stops the first), wrong passwords, changing the password, the recovery
// code, signing out, and the watchtower keeping it all in its file. The
// browser's side is in TestBrowserWallet.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/nodes"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

func TestAccounts(t *testing.T) {
	defer func(a, b, c time.Duration) { wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = a, b, c }(wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry)
	wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	tw, url := testTower(t)
	const pass = testBackupPass
	newWallet := func(name string) *wallet.Wallet {
		t.Helper()
		w, err := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		w.SetName(name)
		w.SaveTo(filepath.Join(t.TempDir(), "wallet-"+name+".json"))
		return w
	}
	expect := func(err error, contains string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), contains) {
			t.Fatalf("expected an error containing %q, got %v", contains, err)
		}
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 200 && !ok(); i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if !ok() {
			t.Fatal(what)
		}
	}

	// Names.
	for _, bad := range []string{"ab", "has space", "x!y", strings.Repeat("a", 25)} {
		_, err := wallet.AccountNameFree(url, bad)
		expect(err, "A username has")
	}
	if free, err := wallet.AccountNameFree(url, "Sam"); err != nil || !free {
		t.Fatal(free, err)
	}

	// Sign up.
	w := newWallet("Sam")
	_, err := w.AccountSignUp(url, "Sam", "too short", "Desk")
	expect(err, "at least 12")
	code, err := w.AccountSignUp(url, "Sam", pass, "Desk")
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 23 || strings.Count(code, "-") != 3 {
		t.Fatalf("recovery code %q", code)
	}
	if free, _ := wallet.AccountNameFree(url, "SAM"); free {
		t.Fatal("the name is still free after sign-up")
	}
	_, err = newWallet("sam").AccountSignUp(url, "sAm", pass, "Desk")
	expect(err, "is taken")
	_, err = w.AccountSignUp(url, "Other", pass, "Desk")
	expect(err, "already belongs to the account Sam")
	if v := w.Backup(); w.AccountUser() != "Sam" || !v.On {
		t.Fatalf("after sign-up: %q %+v", w.AccountUser(), v)
	}
	expect(w.BackupOff(), "Sign out instead")
	// The watchtower keeps no password, code or wallet key.
	tw.Mu.Lock()
	saved, _ := json.Marshal(tw.Accounts)
	tw.Mu.Unlock()
	if s := string(saved); strings.Contains(s, pass) || strings.Contains(s, strings.ReplaceAll(code, "-", "")) {
		t.Fatal("the watchtower keeps the password or the code")
	}

	// A change reaches the watchtower by itself.
	w.Mu.Lock()
	w.WT = false
	w.Keep()
	w.Mu.Unlock()
	waitFor("the change is sent", func() bool { v := w.Backup(); return !v.Waiting && v.Err == "" && v.Last != "" })
	time.Sleep(50 * time.Millisecond)

	// Sign in on another device: it gets the wallet, and the first stops.
	c, err := wallet.AccountSignIn(url, "sam", pass, "Phone")
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "Sam" || c.Elsewhere != "Desk" {
		t.Fatalf("signed in: %+v", c)
	}
	file2 := filepath.Join(t.TempDir(), "wallet-Sam.json")
	os.WriteFile(file2, c.File, 0o600)
	w2, _ := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	if ok, err := w2.Load(file2); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if w2.Account != w.Account || w2.AccountUser() != "Sam" || w2.WT {
		t.Fatalf("the second device has %q %q WT=%v", w2.Account, w2.AccountUser(), w2.WT)
	}
	if err := w2.AccountStillHere(); err != nil {
		t.Fatal(err)
	}
	expect(w.AccountStillHere(), "on another device (Phone")
	if !wallet.SignedOut(w.AccountStillHere()) {
		t.Fatal("signed in on another device, and this one doesn't take it so")
	}
	// Only the watchtower's own word counts: a web server's error page while it
	// restarts, too many requests or no answer sign nobody out.
	for _, code := range []int{502, 503, 429, 500, 404, 0} {
		front := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.WriteHeader(code) }))
		if code == 0 {
			front.Close()
		}
		w2.Mu.Lock()
		w2.KeptCopy.URL = front.URL
		w2.Mu.Unlock()
		if err := w2.AccountStillHere(); err == nil || wallet.SignedOut(err) || wallet.AccountGone(err) || (code == 0 || code > 500) != strings.Contains(err.Error(), "Couldn't reach the watchtower") {
			t.Fatalf("an answer of %d: %v", code, err)
		}
		front.Close()
	}
	w2.Mu.Lock()
	w2.KeptCopy.URL = url
	w2.Mu.Unlock()
	w.Mu.Lock()
	w.WT = true
	w.Keep()
	w.Mu.Unlock()
	waitFor("the first device notices", func() bool { return strings.Contains(w.Backup().Err, "another device") })
	// The second device's changes still go.
	w2.SaveTo(file2)
	w2.Mu.Lock()
	w2.Name = "Sam"
	w2.Keep()
	w2.Mu.Unlock()

	// Wrong passwords, then a wait.
	for i := 1; i <= watchtower.AcctFailsFree; i++ {
		_, err := wallet.AccountSignIn(url, "Sam", pass+"?", "Thief")
		expect(err, "Wrong password")
		if i == watchtower.AcctFailsFree {
			expect(err, "has to wait a minute")
		}
	}
	_, err = wallet.AccountSignIn(url, "Sam", pass, "Phone")
	expect(err, "wait a minute")
	tw.Mu.Lock()
	tw.Accounts["sam"].Wait = 0
	tw.Mu.Unlock()
	_, err = wallet.AccountSignIn(url, "nobody", pass, "Phone")
	expect(err, "no account called nobody")

	// Change the password (on the second device, signed in again).
	c, err = wallet.AccountSignIn(url, "Sam", pass, "Phone")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(file2, c.File, 0o600)
	w2, _ = wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	w2.Load(file2)
	_, err = w2.AccountChange(pass+"!", "a brand new password")
	expect(err, "Wrong password")
	if _, err := w2.AccountChange(pass, "a brand new password"); err != nil {
		t.Fatal(err)
	}
	_, err = wallet.AccountSignIn(url, "Sam", pass, "Phone")
	expect(err, "Wrong password")

	// The recovery code sets a new password.
	_, err = wallet.AccountRecover(url, "Sam", "AAAAA-BBBBB-CCCCC-DDDDD", "yet another password", "Laptop")
	expect(err, "Wrong recovery code")
	c, err = wallet.AccountRecover(url, "Sam", strings.ToLower(code), "yet another password", "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	if c.Elsewhere != "Phone" || len(c.NewCode) != 23 || c.NewCode == code {
		t.Fatalf("recovered: %+v", c)
	}
	// It works once: whoever finds the old one later can't use it.
	_, err = wallet.AccountRecover(url, "Sam", code, "a finder's own password", "Finder")
	expect(err, "Wrong recovery code")
	code = c.NewCode
	if c, err = wallet.AccountRecover(url, "Sam", code, "yet another password", "Phone"); err != nil {
		t.Fatalf("the new recovery code: %v", err)
	}
	code = c.NewCode
	_, err = wallet.AccountSignIn(url, "Sam", "a brand new password", "Laptop")
	expect(err, "Wrong password")
	c, err = wallet.AccountSignIn(url, "Sam", "yet another password", "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	file3 := filepath.Join(t.TempDir(), "wallet-Sam.json")
	os.WriteFile(file3, c.File, 0o600)
	w3, _ := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	w3.Load(file3)
	if w3.Account != w.Account {
		t.Fatal("the recovered wallet is a different one")
	}

	// A new recovery code: the old one stops working.
	code2, err := w3.AccountChange("yet another password", "")
	if err != nil || code2 == code {
		t.Fatal(code2, err)
	}
	_, err = wallet.AccountRecover(url, "Sam", code, "one more new password", "Laptop")
	expect(err, "Wrong recovery code")

	// Sign out: the newest copy goes first, then nobody is signed in.
	w3.Mu.Lock()
	w3.WT = false
	w3.Mu.Unlock()
	if err := w3.AccountSignOut(); err != nil {
		t.Fatal(err)
	}
	expect(w3.AccountStillHere(), "isn't signed in to Sam any more")
	if !wallet.SignedOut(w3.AccountStillHere()) {
		t.Fatal("signed out, and it doesn't take it so")
	}
	c, err = wallet.AccountSignIn(url, "Sam", "yet another password", "Desk")
	if err != nil {
		t.Fatal(err)
	}
	var s wallet.WSave
	json.Unmarshal(c.File, &s)
	if s.WT || c.Elsewhere != "" {
		t.Fatalf("after signing out: WT=%v elsewhere %q", s.WT, c.Elsewhere)
	}

	// A wallet with a backup on the server but no account becomes an account:
	// the account's copies take over and the old backup is deleted.
	wk := newWallet("kim")
	wk.Mu.Lock()
	wk.Tower = url
	wk.Mu.Unlock()
	if err := wk.BackupOn(pass); err != nil {
		t.Fatal(err)
	}
	wk.Mu.Lock()
	oldID := wk.KeptCopy.Key.ID
	wk.Mu.Unlock()
	waitFor("the plain backup didn't arrive", func() bool { tw.Mu.Lock(); defer tw.Mu.Unlock(); return tw.Backups[oldID] != nil })
	if _, err := wk.AccountSignUp(url, "Kim-Two", pass, "Desk"); err != nil {
		t.Fatal(err)
	}
	tw.Mu.Lock()
	_, kept := tw.Backups[oldID]
	tw.Mu.Unlock()
	if kept || wk.AccountUser() != "Kim-Two" {
		t.Fatalf("after making an account of a backed-up wallet: old backup kept %v, account %q", kept, wk.AccountUser())
	}
	ck, err := wallet.AccountSignIn(url, "kim-two", pass, "Phone")
	if err != nil {
		t.Fatal(err)
	}
	var sk wallet.WSave
	json.Unmarshal(ck.File, &sk)
	if sk.Name != "kim" || ck.Elsewhere != "Desk" {
		t.Fatalf("the account's wallet: name %q, elsewhere %q", sk.Name, ck.Elsewhere)
	}

	// The watchtower keeps accounts in its file.
	tfile := filepath.Join(t.TempDir(), "watchtower.json")
	tw.SaveTo(tfile)
	tw2, _ := watchtower.NewTower(map[string]nodes.UTXOConfig{}, map[string]string{})
	if ok, err := tw2.Load(tfile); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if a := tw2.Accounts["sam"]; a == nil || a.User != "Sam" || tw2.Backups[a.Backup] == nil || tw2.View().Accounts != 2 {
		t.Fatalf("loaded: %+v", a)
	}

	// The operator's page: every account, unlock, delete.
	tw.Mu.Lock()
	tw.Accounts["sam"].Fails, tw.Accounts["sam"].Wait = 7, time.Now().Unix()+600
	tw.Mu.Unlock()
	list := tw.View().AccountList
	byName := map[string]watchtower.TowerAccountView{}
	for _, a := range list {
		byName[a.User] = a
	}
	if s, k := byName["Sam"], byName["Kim-Two"]; len(list) != 2 || s.Fails != 7 || s.WaitUntil == 0 || s.Created == "" || s.LastCopy == "" || s.Size == 0 ||
		!k.SignedIn || k.Device != "Phone" {
		t.Fatalf("accounts on the page: %+v", list)
	}
	if _, err := tw.AccountAdmin(watchtower.TowerAccountReq{User: "sam", Op: "unlock"}); err != nil {
		t.Fatal(err)
	}
	if _, err := wallet.AccountSignIn(url, "Sam", "yet another password", "Desk"); err != nil {
		t.Fatalf("after unlocking: %v", err)
	}
	backups := tw.View().Backups
	if _, err := tw.AccountAdmin(watchtower.TowerAccountReq{User: "KIM-two", Op: "delete"}); err != nil {
		t.Fatal(err)
	}
	if free, _ := wallet.AccountNameFree(url, "kim-two"); !free || tw.View().Backups != backups-1 || tw.View().Accounts != 1 {
		t.Fatalf("after deleting: free %v, backups %d, accounts %d", free, tw.View().Backups, tw.View().Accounts)
	}
	_, err = wallet.AccountSignIn(url, "Kim-Two", pass, "Phone")
	expect(err, "no account called")
	_, err = tw.AccountAdmin(watchtower.TowerAccountReq{User: "Sam", Op: "rename"})
	expect(err, "Unknown action")
}
