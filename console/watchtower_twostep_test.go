//go:build !js

package main

// Two-step sign-in (watchtower_twostep.go): the codes, setting it up and turning
// it off from the wallet, signing in with a code, wrong and reused codes,
// the recovery code, and the operator turning it off.

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTwoStepCodes(t *testing.T) {
	// RFC 6238's SHA-1 examples (its key, the last 6 of its 8 digits).
	key := []byte("12345678901234567890")
	for ts, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := totpCode(key, ts/twoStepPeriod); got != want {
			t.Fatalf("code at %d: %s, want %s", ts, got, want)
		}
	}
	now := time.Unix(1234567890, 0)
	cur := now.Unix() / twoStepPeriod
	for d, ok := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		if _, got, _ := totpCheck(key, totpCode(key, cur+d), now, 0); got != ok {
			t.Fatalf("a code %d steps away: %v", d, got)
		}
	}
	c := totpCode(key, cur)
	if s, ok, _ := totpCheck(key, c[:3]+" "+c[3:], now, 0); !ok || s != cur {
		t.Fatal("a code with a space in it")
	}
	if _, ok, used := totpCheck(key, c, now, cur); ok || !used {
		t.Fatal("a code was accepted twice")
	}
	if _, ok, _ := totpCheck(key, "12345", now, 0); ok {
		t.Fatal("5 digits")
	}
	if got := twoStepKeyText(key); got != "GEZD GNBV GY3T QOJQ GEZD GNBV GY3T QOJQ" {
		t.Fatalf("key text %q", got)
	}
	uri := twoStepURI(key, "Sam", "castlekeep.example")
	if uri != "otpauth://totp/Castlekeep:Sam@castlekeep.example?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=Castlekeep" {
		t.Fatalf("uri %q", uri)
	}
	q, err := qrEncode([]byte(uri))
	if err != nil {
		t.Fatal(err)
	}
	if back, err := qrRead(q); err != nil || string(back) != uri {
		t.Fatalf("QR code: %q %v", back, err)
	}
}

func TestTwoStep(t *testing.T) {
	defer func(a, b, c time.Duration) { backupWait, backupEvery, backupRetry = a, b, c }(backupWait, backupEvery, backupRetry)
	backupWait, backupEvery, backupRetry = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	tw, url := testTower(t)
	const pass = testBackupPass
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
	w.SetName("Kim")
	w.SaveTo(filepath.Join(t.TempDir(), "wallet-Kim.json"))
	_, err = w.TwoStepStart()
	expect(err, "This wallet has no account")
	expect(w.TwoStepOn(pass, "123456"), "Start the setup again")
	rec, err := w.AccountSignUp(url, "Kim", pass, "Desk")
	if err != nil {
		t.Fatal(err)
	}
	acct := func() *accountRec {
		tw.mu.Lock()
		defer tw.mu.Unlock()
		return tw.accounts["kim"]
	}
	now := func() int64 { return time.Now().Unix() / twoStepPeriod }
	// wrong: a code that isn't the key's near now.
	wrong := func(key []byte) string {
		for _, c := range []string{"000000", "111111", "222222", "333333", "444444"} {
			if _, ok, used := totpCheck(key, c, time.Now(), 0); !ok && !used {
				if _, ok2, _ := totpCheck(key, c, time.Now().Add(2*twoStepPeriod*time.Second), 0); !ok2 {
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
		key := w.twoStepNew
		expect(w.TwoStepOn(pass, "12345"), "6-digit code")
		expect(w.TwoStepOn(pass, wrong(key)), "doesn't match")
		expect(w.TwoStepOn("not the password at all", totpCode(key, now())), "Wrong password")
		if err := w.TwoStepOn(pass, totpCode(key, now())); err != nil {
			t.Fatal(err)
		}
		if !w.TwoStepIsOn() || acct().TwoStep == nil || w.twoStepNew != nil {
			t.Fatal("two-step sign-in didn't turn on")
		}
		if !w.backup.record().TwoStep {
			t.Fatal("the wallet's file doesn't say two-step sign-in is on")
		}
		return key
	}

	// On, then the operator turns it off: the wallet notices.
	turnOn()
	if _, err := tw.accountAdmin(TowerAccountReq{"Kim", "twostep-off"}); err != nil {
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
	tw.mu.Lock()
	a.Fails = 0
	tw.mu.Unlock()

	// Signing in: the password alone asks for a code and counts nothing.
	_, err = AccountSignIn(url, "Kim", pass, "Phone")
	expect(err, twoStepAsk)
	_, err = AccountSignIn(url, "Kim", "not the password at all", "Phone")
	expect(err, "Wrong password")
	_, err = AccountSignInCode(url, "Kim", pass, wrong(key), "Phone")
	expect(err, "Wrong code from the authenticator app")
	if a.Fails != 2 {
		t.Fatalf("%d wrong tries counted, want 2", a.Fails)
	}
	// The code used to turn it on doesn't work again; the next one does.
	_, err = AccountSignInCode(url, "Kim", pass, totpCode(key, a.TwoStepLast), "Phone")
	expect(err, "Each code works once")
	next := a.TwoStepLast + 1
	c, err := AccountSignInCode(url, "Kim", pass, totpCode(key, next), "Phone")
	if err != nil {
		t.Fatal(err)
	}
	if !c.rec.TwoStep || c.TwoStepOff || a.Fails != 0 {
		t.Fatalf("signed in: %+v, %d wrong tries", c.rec, a.Fails)
	}
	_, err = AccountSignInCode(url, "Kim", pass, totpCode(key, next), "Phone")
	expect(err, "Each code works once")
	// Wrong (and reused) codes count like wrong passwords: then even the right one waits.
	for i := a.Fails; i < acctFailsFree; i++ {
		_, err = AccountSignInCode(url, "Kim", pass, wrong(key), "Phone")
	}
	expect(err, "has to wait")
	_, err = AccountSignInCode(url, "Kim", pass, totpCode(key, now()+1), "Phone")
	expect(err, "Too many wrong tries")
	if _, err := tw.accountAdmin(TowerAccountReq{"Kim", "unlock"}); err != nil {
		t.Fatal(err)
	}
	// The phone is lost: the recovery code signs in and turns it off.
	c, err = AccountRecover(url, "Kim", rec, "a whole new password", "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	if !c.TwoStepOff || c.rec.TwoStep || acct().TwoStep != nil {
		t.Fatalf("after the recovery code: %+v", c)
	}
	if _, err := AccountSignIn(url, "Kim", "a whole new password", "Laptop"); err != nil {
		t.Fatal(err)
	}
	// The watchtower's page shows it.
	tw.mu.Lock()
	a.TwoStep = key
	v := tw.accountsView()
	tw.mu.Unlock()
	if len(v) != 1 || !v[0].TwoStep {
		t.Fatalf("view: %+v", v)
	}
}
