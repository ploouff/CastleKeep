//go:build !js

package main

// The PIN lock (wallet_pin.go), deleting an account (watchtower_accounts.go)
// and the exchange's announcements (exchange_announce.go).

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// inMemory keeps the wallet's files in memory for the test, as the browser
// keeps them in its own storage.
func inMemory(t *testing.T) map[string][]byte {
	files := map[string][]byte{}
	r, w := readStored, writeStored
	t.Cleanup(func() { readStored, writeStored = r, w })
	readStored = func(p string) ([]byte, error) {
		if b, ok := files[p]; ok {
			return b, nil
		}
		return nil, os.ErrNotExist
	}
	writeStored = func(p string, b []byte) error { files[p] = append([]byte(nil), b...); return nil }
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
	newWallet := func() *Wallet {
		w, err := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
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
	sf, sealed := asSealed(files[file])
	if !sealed || bytes.Contains(files[file], secret) || bytes.Contains(files[file], []byte(pin)) || sf.Pin == nil || sf.Pin.Name != "sam" {
		t.Fatalf("not locked: %s", files[file])
	}

	// Opening it again, the way the browser does.
	_, err := openPin(sf, "")
	expect(err, pinAsk)
	_, err = openPin(sf, "704219")
	expect(err, "Wrong PIN")
	k, err := openPin(sf, pin)
	must(err)
	again := newWallet()
	again.seal = k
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
	if sf, _ := asSealed(files[file]); sf == nil || sf.Pin.Name != "sam2" {
		t.Fatal("after a change it isn't locked any more")
	}
	expect(again.SetPin("", "another pin"), pinAsk)
	expect(again.SetPin("wrong one", "another pin"), "Wrong PIN")
	must(again.SetPin(pin, "another pin"))
	sf, _ = asSealed(files[file])
	_, err = openPin(sf, pin)
	expect(err, "Wrong PIN")

	// Five wrong tries in a row, then a wait, even with the right one.
	pinRight()
	for i := 1; i < pinFree; i++ {
		_, err = openPin(sf, "no no no")
		expect(err, "Wrong PIN")
	}
	expect(err, "1 more wrong")
	expect(again.pinIs("no no no"), "the next one has to wait a minute")
	_, err = openPin(sf, "another pin")
	expect(err, "Too many wrong tries")
	pinTries{Fails: pinFree, Wait: time.Now().Add(-time.Second).Unix()}.keep()
	_, err = openPin(sf, "no no no")
	expect(err, "wait 2 minutes")
	pinTries{Fails: 9, Wait: time.Now().Add(1000 * time.Hour).Unix()}.keep() // the clock was set back
	must(again.pinIs("another pin"))
	if p := readTries(); p != (pinTries{}) {
		t.Fatalf("the right PIN didn't clear the wrong tries: %+v", p)
	}

	// Storage that's full: nothing changes.
	was := writeStored
	writeStored = func(p string, b []byte) error {
		if p == file {
			return os.ErrPermission
		}
		return was(p, b)
	}
	expect(again.SetPin("another pin", ""), "nothing was changed")
	writeStored = was
	if !again.HasPin() {
		t.Fatal("the PIN went although nothing could be saved")
	}
	must(again.SetPin("another pin", ""))
	if !bytes.Contains(files[file], []byte(again.Account)) || again.HasPin() {
		t.Fatal("turning the PIN off didn't save it plain")
	}

	// A file with a password (not a PIN) is for the program on a computer.
	pk, err := newSealKey([]byte("a password"))
	must(err)
	data, err := pk.seal([]byte("{}"))
	must(err)
	sf, _ = asSealed(data)
	_, err = openPin(sf, "a password")
	expect(err, "has a password")
}

// An account's wallet with a forgotten PIN: signing in with the password
// opens the copy kept here, with what the server hasn't got yet.
func TestPinAccount(t *testing.T) {
	defer func(a, b, c time.Duration) { backupWait, backupEvery, backupRetry = a, b, c }(backupWait, backupEvery, backupRetry)
	backupWait, backupEvery, backupRetry = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	tw, url := testTower(t)
	files := inMemory(t)
	w, err := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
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
	sf, _ := asSealed(files[file])
	if sf == nil || sf.Pin.User != "Sam" || len(sf.Pin.Spare) == 0 {
		t.Fatalf("%+v", sf)
	}
	c, err := AccountSignIn(url, "Sam", testBackupPass, "Desk")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := openSpare(sf, c.rec.Key)
	if err != nil || !c.Is(plain) || !bytes.Contains(plain, []byte(w.Account)) {
		t.Fatalf("the account's key doesn't open it: %v", err)
	}
	if _, err := openSpare(sf, bytes.Repeat([]byte{7}, 32)); err == nil {
		t.Fatal("another key opened it")
	}
	// What goes to the server isn't locked with the PIN, but with the account.
	if !bytes.Contains(c.File, []byte(w.Account)) {
		t.Fatal("the server's copy can't be read after signing in")
	}
	_ = tw
}

func TestDeleteAccount(t *testing.T) {
	defer func(a, b, c time.Duration) { backupWait, backupEvery, backupRetry = a, b, c }(backupWait, backupEvery, backupRetry)
	backupWait, backupEvery, backupRetry = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	tw, url := testTower(t)
	expect := func(err error, contains string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), contains) {
			t.Fatalf("expected an error containing %q, got %v", contains, err)
		}
	}
	w, err := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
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
	key := bytes.Repeat([]byte{3}, twoStepKeyLen)
	tw.mu.Lock()
	tw.accounts["sam"].TwoStep = key
	tw.mu.Unlock()
	expect(w.AccountDelete(testBackupPass, ""), twoStepAsk)
	expect(w.AccountDelete(testBackupPass, "000"), "Wrong code")
	// Not from a device that was signed out since.
	pk, _ := passwordKeys("Sam", testBackupPass)
	code := totpCode(key, time.Now().Unix()/twoStepPeriod)
	_, err = tw.acctDelete(AcctDeleteReq{User: "Sam", Session: strings.Repeat("0", 64), Auth: pk.Auth, Code: code})
	expect(err, "isn't signed in")
	if w.AccountUser() != "Sam" {
		t.Fatal("a refused request changed the wallet")
	}
	if err := w.AccountDelete(testBackupPass, code); err != nil {
		t.Fatal(err)
	}
	tw.mu.Lock()
	n, b := len(tw.accounts), len(tw.backups)
	tw.mu.Unlock()
	if n != 0 || b != 0 || w.AccountUser() != "" || w.Backup().On {
		t.Fatalf("%d accounts and %d copies left; the wallet's account %q", n, b, w.AccountUser())
	}
	time.Sleep(50 * time.Millisecond)
	w.SetName("Sam2")
	w.Save()
	time.Sleep(50 * time.Millisecond)
	if tw.mu.Lock(); len(tw.backups) != 0 {
		t.Error("the wallet sent another copy")
	}
	tw.mu.Unlock()
	if free, err := AccountNameFree(url, "Sam"); err != nil || !free {
		t.Fatal(free, err)
	}
}

// A wallet with coins in a vault isn't removed from the browser.
func TestDeleteWithVault(t *testing.T) {
	s := newSplit(t, "btc")
	s.ok(s.w.nothingOpen())
	s.open()
	s.refused(s.w.nothingOpen(), "Settle it first")
	s.ok(s.w.Settle("btc"))
	s.mine(1)
	s.w.Tick()
	s.ok(s.w.nothingOpen())
}

func TestAnnouncement(t *testing.T) {
	s := newSplit(t, "btc")
	old := readCacheFor
	readCacheFor = 0
	defer func() { readCacheFor = old }()
	if l := s.w.Announcements(); len(l) != 0 {
		t.Fatal(l)
	}
	set := func(text string) error { _, err := s.x.announceSet(AnnounceSetReq{text}); return err }
	s.refused(set(strings.Repeat("é", announceMost+1)), "Keep it to 400")
	s.ok(set("  Back at 9 pm.\r\nYour vaults\x07 keep\u202e working. <b> "))
	l := s.w.Announcements()
	if len(l) != 1 || l[0].Text != "Back at 9 pm.\nYour vaults keep working. <b>" || l[0].ID == 0 || l[0].Key != mainKey {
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
