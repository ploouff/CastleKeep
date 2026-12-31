//go:build !js

package main

// Two-step sign-in (watchtower/twostep.go): the codes, setting it up and turning
// it off from the wallet, signing in with a code, wrong and reused codes,
// the recovery code, and the operator turning it off.

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/nodes"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

func TestTwoStep(t *testing.T) {
	defer func(a, b, c time.Duration) { wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = a, b, c }(wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry)
	wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	tw, url := testTower(t)
	const pass = testBackupPass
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
	w.SetName("Kim")
	w.SaveTo(filepath.Join(t.TempDir(), "wallet-Kim.json"))
	_, err = w.TwoStepStart()
	expect(err, "This wallet has no account")
	expect(w.TwoStepOn(pass, "123456"), "Start the setup again")
	rec, err := w.AccountSignUp(url, "Kim", pass, "Desk")
	if err != nil {
		t.Fatal(err)
	}
	acct := func() *watchtower.AccountRec {
		tw.Mu.Lock()
		defer tw.Mu.Unlock()
		return tw.Accounts["kim"]
	}
	now := func() int64 { return time.Now().Unix() / watchtower.TwoStepPeriod }
	// wrong: a code that isn't the key's near now.
	wrong := func(key []byte) string {
		for _, c := range []string{"000000", "111111", "222222", "333333", "444444"} {
			if _, ok, used := watchtower.TotpCheck(key, c, time.Now(), 0); !ok && !used {
				if _, ok2, _ := watchtower.TotpCheck(key, c, time.Now().Add(2*watchtower.TwoStepPeriod*time.Second), 0); !ok2 {
					return c
				}
			}
		}
		t.Fatal("no wrong code")
		return ""
	}
	turnOn := func() []byte {
		t.Helper()
		s, err := w.TwoStepStart()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(s.QR, "<svg") || len(strings.ReplaceAll(s.Key, " ", "")) != 32 || !strings.Contains(s.URI, "Kim@127.0.0.1") {
			t.Fatalf("setup: %+v", s)
		}
		key := w.TwoStepNew
		expect(w.TwoStepOn(pass, "12345"), "6-digit code")
		expect(w.TwoStepOn(pass, wrong(key)), "doesn't match")
		expect(w.TwoStepOn("not the password at all", watchtower.TotpCode(key, now())), "Wrong password")
		if err := w.TwoStepOn(pass, watchtower.TotpCode(key, now())); err != nil {
			t.Fatal(err)
		}
		if !w.TwoStepIsOn() || acct().TwoStep == nil || w.TwoStepNew != nil {
			t.Fatal("two-step sign-in didn't turn on")
		}
		if !w.KeptCopy.Record().TwoStep {
			t.Fatal("the wallet's file doesn't say two-step sign-in is on")
		}
		return key
	}

	// On, then the operator turns it off: the wallet notices.
	turnOn()
	if _, err := tw.AccountAdmin(watchtower.TowerAccountReq{User: "Kim", Op: "twostep-off"}); err != nil {
		t.Fatal(err)
	}
	if err := w.AccountStillHere(); err != nil {
		t.Fatal(err)
	}
	if w.TwoStepIsOn() {
		t.Fatal("the wallet didn't notice two-step sign-in was turned off")
	}
	// On again, off from the wallet (password needed), on once more.
	turnOn()
	expect(w.TwoStepOff("not the password at all"), "Wrong password")
	if err := w.TwoStepOff(pass); err != nil || w.TwoStepIsOn() || acct().TwoStep != nil {
		t.Fatalf("off: %v", err)
	}
	key := turnOn()
	a := acct()
	tw.Mu.Lock()
	a.Fails = 0
	tw.Mu.Unlock()

	// Signing in: the password alone asks for a code and counts nothing.
	_, err = wallet.AccountSignIn(url, "Kim", pass, "Phone")
	expect(err, watchtower.TwoStepAsk)
	_, err = wallet.AccountSignIn(url, "Kim", "not the password at all", "Phone")
	expect(err, "Wrong password")
	_, err = wallet.AccountSignInCode(url, "Kim", pass, wrong(key), "Phone")
	expect(err, "Wrong code from the authenticator app")
	if a.Fails != 2 {
		t.Fatalf("%d wrong tries counted, want 2", a.Fails)
	}
	// The code used to turn it on doesn't work again; the next one does.
	_, err = wallet.AccountSignInCode(url, "Kim", pass, watchtower.TotpCode(key, a.TwoStepLast), "Phone")
	expect(err, "Each code works once")
	next := a.TwoStepLast + 1
	c, err := wallet.AccountSignInCode(url, "Kim", pass, watchtower.TotpCode(key, next), "Phone")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Rec.TwoStep || c.TwoStepOff || a.Fails != 0 {
		t.Fatalf("signed in: %+v, %d wrong tries", c.Rec, a.Fails)
	}
	_, err = wallet.AccountSignInCode(url, "Kim", pass, watchtower.TotpCode(key, next), "Phone")
	expect(err, "Each code works once")
	// Wrong (and reused) codes count like wrong passwords: then even the right one waits.
	for i := a.Fails; i < watchtower.AcctFailsFree; i++ {
		_, err = wallet.AccountSignInCode(url, "Kim", pass, wrong(key), "Phone")
	}
	expect(err, "has to wait")
	_, err = wallet.AccountSignInCode(url, "Kim", pass, watchtower.TotpCode(key, now()+1), "Phone")
	expect(err, "Too many wrong tries")
	if _, err := tw.AccountAdmin(watchtower.TowerAccountReq{User: "Kim", Op: "unlock"}); err != nil {
		t.Fatal(err)
	}
	// The phone is lost: the recovery code signs in and turns it off.
	c, err = wallet.AccountRecover(url, "Kim", rec, "a whole new password", "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	if !c.TwoStepOff || c.Rec.TwoStep || acct().TwoStep != nil {
		t.Fatalf("after the recovery code: %+v", c)
	}
	if _, err := wallet.AccountSignIn(url, "Kim", "a whole new password", "Laptop"); err != nil {
		t.Fatal(err)
	}
	// The watchtower's page shows it.
	tw.Mu.Lock()
	a.TwoStep = key
	v := tw.AccountsView()
	tw.Mu.Unlock()
	if len(v) != 1 || !v[0].TwoStep {
		t.Fatalf("view: %+v", v)
	}
}
