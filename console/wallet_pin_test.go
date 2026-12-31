//go:build !js

package main

// The PIN lock (wallet/pin.go), deleting an account (wallet/accounts.go)
// and the exchange's announcements (exchange/announce.go).

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// inMemory keeps the wallet's files in memory for the test, as the browser
// keeps them in its own storage.
func inMemory(t *testing.T) map[string][]byte {
	files := map[string][]byte{}
	r, w := store.ReadStored, store.WriteStored
	t.Cleanup(func() { store.ReadStored, store.WriteStored = r, w })
	store.ReadStored = func(p string) ([]byte, error) {
		if b, ok := files[p]; ok {
			return b, nil
		}
		return nil, os.ErrNotExist
	}
	store.WriteStored = func(p string, b []byte) error { files[p] = append([]byte(nil), b...); return nil }
	return files
}

func TestPinLock(t *testing.T) {
	files := inMemory(t)
	expect := func(err error, contains string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), contains) {
			t.Fatalf("expected an error containing %q, got %v", contains, err)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	newWallet := func() *wallet.Wallet {
		w, err := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
		must(err)
		return w
	}
	const file, pin = "wallet-sam.json", "704 218"
	w := newWallet()
	w.SetName("sam")
	w.SaveTo(file)
	secret := []byte(w.Account)
	if !bytes.Contains(files[file], secret) {
		t.Fatal("a wallet without a PIN is saved plain")
	}
	for _, bad := range []string{"12345", "123456", "000000", "ABCdef"} {
		if err := w.SetPin("", bad); err == nil {
			t.Fatalf("the PIN %q was taken", bad)
		}
	}
	must(w.SetPin("", pin))
	sf, sealed := store.AsSealed(files[file])
	if !sealed || bytes.Contains(files[file], secret) || bytes.Contains(files[file], []byte(pin)) || sf.Pin == nil || sf.Pin.Name != "sam" {
		t.Fatalf("not locked: %s", files[file])
	}

	// Opening it again, the way the browser does.
	_, err := wallet.OpenPin(sf, "")
	expect(err, wallet.PinAsk)
	_, err = wallet.OpenPin(sf, "704219")
	expect(err, "Wrong PIN")
	k, err := wallet.OpenPin(sf, pin)
	must(err)
	again := newWallet()
	again.Seal = k
	if ok, err := again.Load(file); err != nil || !ok || again.Account != w.Account {
		t.Fatal(ok, err)
	}
	if ok, err := newWallet().Load(file); ok || err == nil {
		t.Fatal("it opened without the PIN")
	}

	// It stays locked through changes, and the PIN can be changed.
	again.SaveTo(file)
	again.SetName("sam2")
	again.Save()
	if sf, _ := store.AsSealed(files[file]); sf == nil || sf.Pin.Name != "sam2" {
		t.Fatal("after a change it isn't locked any more")
	}
	expect(again.SetPin("", "another pin"), wallet.PinAsk)
	expect(again.SetPin("wrong one", "another pin"), "Wrong PIN")
	must(again.SetPin(pin, "another pin"))
	sf, _ = store.AsSealed(files[file])
	_, err = wallet.OpenPin(sf, pin)
	expect(err, "Wrong PIN")

	// Five wrong tries in a row, then a wait, even with the right one.
	wallet.PinRight()
	for i := 1; i < wallet.PinFree; i++ {
		_, err = wallet.OpenPin(sf, "no no no")
		expect(err, "Wrong PIN")
	}
	expect(err, "1 more wrong")
	expect(again.PinIs("no no no"), "the next one has to wait a minute")
	_, err = wallet.OpenPin(sf, "another pin")
	expect(err, "Too many wrong tries")
	wallet.PinTries{Fails: wallet.PinFree, Wait: time.Now().Add(-time.Second).Unix()}.Keep()
	_, err = wallet.OpenPin(sf, "no no no")
	expect(err, "wait 2 minutes")
	wallet.PinTries{Fails: 9, Wait: time.Now().Add(1000 * time.Hour).Unix()}.Keep() // the clock was set back
	must(again.PinIs("another pin"))
	if p := wallet.ReadTries(); p != (wallet.PinTries{}) {
		t.Fatalf("the right PIN didn't clear the wrong tries: %+v", p)
	}

	// Storage that's full: nothing changes.
	was := store.WriteStored
	store.WriteStored = func(p string, b []byte) error {
		if p == file {
			return os.ErrPermission
		}
		return was(p, b)
	}
	expect(again.SetPin("another pin", ""), "nothing was changed")
	store.WriteStored = was
	if !again.HasPin() {
		t.Fatal("the PIN went although nothing could be saved")
	}
	must(again.SetPin("another pin", ""))
	if !bytes.Contains(files[file], []byte(again.Account)) || again.HasPin() {
		t.Fatal("turning the PIN off didn't save it plain")
	}

	// A file with a password (not a PIN) is for the program on a computer.
	pk, err := store.NewSealKey([]byte("a password"))
	must(err)
	data, err := pk.Seal([]byte("{}"))
	must(err)
	sf, _ = store.AsSealed(data)
	_, err = wallet.OpenPin(sf, "a password")
	expect(err, "has a password")
}

// An account's wallet with a forgotten PIN: signing in with the password
// opens the copy kept here, with what the server hasn't got yet.
func TestPinAccount(t *testing.T) {
	defer func(a, b, c time.Duration) { wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = a, b, c }(wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry)
	wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	tw, url := testTower(t)
	files := inMemory(t)
	w, err := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	const file = "accounts/wallet-sam.json"
	w.SetName("Sam")
	w.SaveTo(file)
	if _, err := w.AccountSignUp(url, "Sam", testBackupPass, "Desk"); err != nil {
		t.Fatal(err)
	}
	if err := w.SetPin("", "kitchen7"); err != nil {
		t.Fatal(err)
	}
	sf, _ := store.AsSealed(files[file])
	if sf == nil || sf.Pin.User != "Sam" || len(sf.Pin.Spare) == 0 {
		t.Fatalf("%+v", sf)
	}
	c, err := wallet.AccountSignIn(url, "Sam", testBackupPass, "Desk")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := wallet.OpenSpare(sf, c.Rec.Key)
	if err != nil || !c.Is(plain) || !bytes.Contains(plain, []byte(w.Account)) {
		t.Fatalf("the account's key doesn't open it: %v", err)
	}
	if _, err := wallet.OpenSpare(sf, bytes.Repeat([]byte{7}, 32)); err == nil {
		t.Fatal("another key opened it")
	}
	// What goes to the server isn't locked with the PIN, but with the account.
	if !bytes.Contains(c.File, []byte(w.Account)) {
		t.Fatal("the server's copy can't be read after signing in")
	}
	_ = tw
}

func TestDeleteAccount(t *testing.T) {
	defer func(a, b, c time.Duration) { wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = a, b, c }(wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry)
	wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	tw, url := testTower(t)
	expect := func(err error, contains string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), contains) {
			t.Fatalf("expected an error containing %q, got %v", contains, err)
		}
	}
	w, err := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	w.SetName("Sam")
	w.SaveTo(filepath.Join(t.TempDir(), "w.json"))
	expect(w.AccountDelete(testBackupPass, ""), "no account")
	if _, err := w.AccountSignUp(url, "Sam", testBackupPass, "Desk"); err != nil {
		t.Fatal(err)
	}
	expect(w.AccountDelete("short", ""), "isn't your password")
	expect(w.AccountDelete(testBackupPass+"!", ""), "Wrong password")
	// With two-step sign-in on it needs a code too.
	key := bytes.Repeat([]byte{3}, talk.TwoStepKeyLen)
	tw.Mu.Lock()
	tw.Accounts["sam"].TwoStep = key
	tw.Mu.Unlock()
	expect(w.AccountDelete(testBackupPass, ""), watchtower.TwoStepAsk)
	expect(w.AccountDelete(testBackupPass, "000"), "Wrong code")
	// Not from a device that was signed out since.
	pk, _ := wallet.PasswordKeys("Sam", testBackupPass)
	code := watchtower.TotpCode(key, time.Now().Unix()/watchtower.TwoStepPeriod)
	_, err = tw.AcctDelete(talk.AcctDeleteReq{User: "Sam", Session: strings.Repeat("0", 64), Auth: pk.Auth, Code: code})
	expect(err, "isn't signed in")
	if w.AccountUser() != "Sam" {
		t.Fatal("a refused request changed the wallet")
	}
	if err := w.AccountDelete(testBackupPass, code); err != nil {
		t.Fatal(err)
	}
	tw.Mu.Lock()
	n, b := len(tw.Accounts), len(tw.Backups)
	tw.Mu.Unlock()
	if n != 0 || b != 0 || w.AccountUser() != "" || w.Backup().On {
		t.Fatalf("%d accounts and %d copies left; the wallet's account %q", n, b, w.AccountUser())
	}
	time.Sleep(50 * time.Millisecond)
	w.SetName("Sam2")
	w.Save()
	time.Sleep(50 * time.Millisecond)
	if tw.Mu.Lock(); len(tw.Backups) != 0 {
		t.Error("the wallet sent another copy")
	}
	tw.Mu.Unlock()
	if free, err := wallet.AccountNameFree(url, "Sam"); err != nil || !free {
		t.Fatal(free, err)
	}
}

// A wallet with coins in a vault isn't removed from the browser.
func TestDeleteWithVault(t *testing.T) {
	s := newSplit(t, "btc")
	s.ok(s.w.NothingOpen())
	s.open()
	s.refused(s.w.NothingOpen(), "Settle it first")
	s.ok(s.w.Settle("btc"))
	s.mine(1)
	s.w.Tick()
	s.ok(s.w.NothingOpen())
}

func TestAnnouncement(t *testing.T) {
	s := newSplit(t, "btc")
	old := talk.ReadCacheFor
	talk.ReadCacheFor = 0
	defer func() { talk.ReadCacheFor = old }()
	if l := s.w.Announcements(); len(l) != 0 {
		t.Fatal(l)
	}
	set := func(text string) error { _, err := s.x.AnnounceSet(exchange.AnnounceSetReq{Text: text}); return err }
	s.refused(set(strings.Repeat("é", talk.AnnounceMost+1)), "Keep it to 400")
	s.ok(set("  Back at 9 pm.\r\nYour vaults\x07 keep\u202e working. <b> "))
	l := s.w.Announcements()
	if len(l) != 1 || l[0].Text != "Back at 9 pm.\nYour vaults keep working. <b>" || l[0].ID == 0 || l[0].Key != wallet.MainKey {
		t.Fatalf("%+v", l)
	}
	first := l[0].ID
	s.ok(set("Back now."))
	if l = s.w.Announcements(); len(l) != 1 || l[0].Text != "Back now." || l[0].ID <= first {
		t.Fatalf("%+v", l)
	}
	// Kept in the exchange's file.
	file := filepath.Join(t.TempDir(), "x.json")
	s.x.SaveTo(file)
	if b, _ := os.ReadFile(file); !bytes.Contains(b, []byte("Back now.")) {
		t.Fatal("not saved")
	}
	s.ok(set(" "))
	if l := s.w.Announcements(); len(l) != 0 {
		t.Fatal(l)
	}
}
