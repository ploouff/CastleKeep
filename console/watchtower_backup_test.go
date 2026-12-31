//go:build !js

package main

// Encrypted backups on the watchtower (wallet/backup.go): the key made from
// a name and password, the watchtower's rules, and a wallet backing itself
// up, changing its password, being restored and stopping. The browser
// wallet's restore from the server is in TestBrowserWallet.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/door"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

const testBackupPass = "correct horse battery staple"

func TestBackupKey(t *testing.T) {
	a, err := wallet.NewBackupKey("Alice", testBackupPass)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := wallet.NewBackupKey(" alice ", testBackupPass) // the name isn't case-sensitive
	if a.ID != b.ID || a.Token != b.Token || !bytes.Equal(a.Enc, b.Enc) {
		t.Fatal("the same name and password made different keys")
	}
	for _, other := range [][2]string{{"bob", testBackupPass}, {"alice", testBackupPass + "!"}} {
		c, _ := wallet.NewBackupKey(other[0], other[1])
		if c.ID == a.ID || c.Token == a.Token || bytes.Equal(c.Enc, a.Enc) {
			t.Fatalf("%v made the same key as alice", other)
		}
	}
	if a.ID == a.Token || a.ID == hex.EncodeToString(a.Enc) || a.Token == hex.EncodeToString(a.Enc) {
		t.Fatal("the id, token and key must differ")
	}
	for _, bad := range []string{"", "short", "elevenchars"} {
		if _, err := wallet.NewBackupKey("alice", bad); err == nil || !strings.Contains(err.Error(), "at least 12") {
			t.Fatalf("password %q: %v", bad, err)
		}
	}
	if _, err := wallet.NewBackupKey("not a name!", testBackupPass); err == nil {
		t.Fatal("a name with spaces and ! was taken")
	}
	nonce, data, err := a.Lock(wallet.BackupPayload{Castlekeep: "wallet-backup", Name: "alice", Saved: "2026-12-08T10:00:00Z", Wallet: json.RawMessage(`{"Version":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("Version")) {
		t.Fatal("the locked backup shows its contents")
	}
	p, err := b.Unlock(nonce, data)
	if err != nil || p.Name != "alice" || string(p.Wallet) != `{"Version":1}` {
		t.Fatalf("unlock: %+v %v", p, err)
	}
	c, _ := wallet.NewBackupKey("alice", testBackupPass+"!")
	if _, err := c.Unlock(nonce, data); err != store.ErrWrongPassword {
		t.Fatalf("a wrong password opened it: %v", err)
	}
	data[0] ^= 1
	if _, err := a.Unlock(nonce, data); err != store.ErrWrongPassword {
		t.Fatalf("a changed backup opened: %v", err)
	}
}

// testTower is a watchtower with no chains, for the backups alone.
func testTower(t *testing.T) (*watchtower.Tower, string) {
	tw, err := watchtower.NewTower(map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	return tw, srv.URL
}

func TestBackupTower(t *testing.T) {
	tw, url := testTower(t)
	k, _ := wallet.NewBackupKey("alice", testBackupPass)
	put := func(first bool, seq int64, data string) error {
		return wallet.BackupCall(url, "/v1/backup/put", talk.BackupPutReq{ID: k.ID, Token: k.Token, New: first, Seq: seq, Nonce: []byte("n"), Data: []byte(data)}, nil)
	}
	refused := func(err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want a refusal with %q, got %v", want, err)
		}
	}
	refused(put(false, 1, "one"), "no backup under")
	if err := put(true, 1, "one"); err != nil {
		t.Fatal(err)
	}
	refused(put(true, 2, "two"), "already a backup")
	refused(put(false, 1, "again"), "newer copy")
	if err := put(false, 2, "two"); err != nil {
		t.Fatal(err)
	}
	refused(wallet.BackupCall(url, "/v1/backup/put", talk.BackupPutReq{ID: k.ID, Token: strings.Repeat("0", 64), Seq: 3, Nonce: []byte("n"), Data: []byte("x")}, nil), "Wrong token")
	refused(wallet.BackupCall(url, "/v1/backup/put", talk.BackupPutReq{ID: "abc", Token: k.Token, Seq: 3, Data: []byte("x")}, nil), "Bad backup id")
	refused(put(false, 4, strings.Repeat("x", watchtower.BackupMax+1)), "between 1 byte")
	var got talk.BackupGetResp
	if err := wallet.BackupCall(url, "/v1/backup/get", talk.BackupGetReq{ID: k.ID, Token: k.Token}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Seq != 2 || string(got.Data) != "two" || got.PrevSeq != 1 || string(got.PrevData) != "one" {
		t.Fatalf("get: %+v", got)
	}
	refused(wallet.BackupCall(url, "/v1/backup/get", talk.BackupGetReq{ID: k.ID, Token: strings.Repeat("0", 64)}, &got), "Wrong token")
	if v := tw.View(); v.Backups != 1 {
		t.Fatalf("the watchtower's page counts %d backups", v.Backups)
	}

	// Saved with the watchtower and loaded again.
	file := filepath.Join(t.TempDir(), "watchtower.json")
	tw.SaveTo(file)
	if b, _ := os.ReadFile(file); bytes.Contains(b, []byte(k.Token)) || !bytes.Contains(b, []byte(k.ID)) {
		t.Fatal("the watchtower's file must keep the id but only a hash of the token")
	}
	tw2, _ := watchtower.NewTower(map[string]nodes.UTXOConfig{}, map[string]string{})
	if ok, err := tw2.Load(file); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if r, err := tw2.BackupGet(talk.BackupGetReq{ID: k.ID, Token: k.Token}); err != nil || string(r.Data) != "two" {
		t.Fatalf("after loading: %+v %v", r, err)
	}

	if err := wallet.BackupCall(url, "/v1/backup/delete", talk.BackupDelReq{ID: k.ID, Token: k.Token}, nil); err != nil {
		t.Fatal(err)
	}
	refused(wallet.BackupCall(url, "/v1/backup/get", talk.BackupGetReq{ID: k.ID, Token: k.Token}, &got), "No backup")

	// A shared watchtower limits how many it keeps.
	tw.IsShared = true
	l := door.DefaultLimits()
	l.Accounts = 1
	tw.SetLimits(l)
	if err := put(true, 5, "five"); err != nil {
		t.Fatal(err)
	}
	k2, _ := wallet.NewBackupKey("bob", testBackupPass)
	refused(wallet.BackupCall(url, "/v1/backup/put", talk.BackupPutReq{ID: k2.ID, Token: k2.Token, New: true, Seq: 1, Nonce: []byte("n"), Data: []byte("x")}, nil), "most backups")
}

func TestBackupWallet(t *testing.T) {
	defer func(a, b, c time.Duration) { wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = a, b, c }(wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry)
	wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	tw, url := testTower(t)
	w, err := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	w.SetName("alice")
	file := filepath.Join(t.TempDir(), "wallet-alice.json")
	w.SaveTo(file)
	if v := w.Backup(); v.Available || v.On {
		t.Fatalf("no watchtower, yet %+v", v)
	}
	if err := w.BackupOn(testBackupPass); err == nil || !strings.Contains(err.Error(), "no watchtower") {
		t.Fatalf("on without a watchtower: %v", err)
	}
	w.Mu.Lock()
	w.Tower = url
	w.Mu.Unlock()
	if err := w.BackupOn("short"); err == nil || !strings.Contains(err.Error(), "at least 12") {
		t.Fatalf("a short password: %v", err)
	}
	if err := w.BackupOn(testBackupPass); err != nil {
		t.Fatal(err)
	}
	if v := w.Backup(); !v.On || v.Last == "" || v.Err != "" || v.Name != "alice" {
		t.Fatalf("after turning it on: %+v", v)
	}
	if err := w.BackupOn(testBackupPass); err == nil {
		t.Fatal("turned on twice")
	}

	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 200 && !ok(); i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if !ok() {
			t.Fatalf("%s: %+v", what, w.Backup())
		}
	}
	// A change goes to the watchtower by itself.
	w.Mu.Lock()
	w.WT = false
	w.Keep()
	w.Mu.Unlock()
	fetched := func(pass string) (wallet.WSave, error) {
		data, _, err := wallet.FetchBackup(url, "ALICE", pass)
		var s wallet.WSave
		if err == nil {
			err = json.Unmarshal(data, &s)
		}
		return s, err
	}
	waitFor("the change reaches the watchtower", func() bool { s, err := fetched(testBackupPass); return err == nil && !s.WT })
	s, _ := fetched(testBackupPass)
	if s.Account != w.Account || s.Backup == nil || s.Backup.ID == "" {
		t.Fatalf("the backup holds %+v", s)
	}
	if _, err := fetched(testBackupPass + "?"); err == nil || !strings.Contains(err.Error(), "No backup") {
		t.Fatalf("a wrong password: %v", err)
	}

	// Restored: the wallet carries on backing up.
	data, saved, err := wallet.FetchBackup(url, "alice", testBackupPass)
	if err != nil || saved == "" {
		t.Fatal(err, saved)
	}
	file2 := filepath.Join(t.TempDir(), "wallet-alice.json")
	os.WriteFile(file2, data, 0o600)
	w2, _ := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	if ok, err := w2.Load(file2); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if v := w2.Backup(); !v.On || v.Name != "alice" || w2.Account != w.Account {
		t.Fatalf("restored: %+v", v)
	}

	// Another device sends a newer copy: this one stops and says so.
	k, _ := wallet.NewBackupKey("alice", testBackupPass)
	if _, err := tw.BackupPut("", talk.BackupPutReq{ID: k.ID, Token: k.Token, Seq: time.Now().Add(time.Hour).UnixMilli(), Nonce: []byte("n"), Data: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	w.Mu.Lock()
	w.WT = true
	w.Keep()
	w.Mu.Unlock()
	waitFor("the refusal shows", func() bool { return strings.Contains(w.Backup().Err, "newer copy") })

	// A new password: the old one no longer opens anything.
	if err := w.BackupChange("another long password here"); err != nil {
		t.Fatal(err)
	}
	if _, err := fetched(testBackupPass); err == nil {
		t.Fatal("the old password still opens a backup")
	}
	if s, err := fetched("another long password here"); err != nil || !s.WT {
		t.Fatalf("under the new password: %+v %v", s.WT, err)
	}
	if v := w.Backup(); v.Err != "" {
		t.Fatalf("after changing the password: %+v", v)
	}

	// Off: deleted from the watchtower, and the setting saved.
	if err := w.BackupOff(); err != nil {
		t.Fatal(err)
	}
	if _, err := fetched("another long password here"); err == nil {
		t.Fatal("the backup is still there after turning it off")
	}
	if b, _ := os.ReadFile(file); bytes.Contains(b, []byte(`"Backup"`)) {
		t.Fatal("the wallet's file still has the backup setting")
	}
	if v := tw.View(); v.Backups != 0 {
		t.Fatalf("%d backups left on the watchtower", v.Backups)
	}
}

// TestBackupClocks: devices whose clocks are wrong can still send copies, and
// which of two copies is the newer one doesn't depend on them.
func TestBackupClocks(t *testing.T) {
	defer func(a, b, c time.Duration, d func() time.Time) {
		wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry, wallet.BackupClock = a, b, c, d
	}(wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry, wallet.BackupClock)
	wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = time.Hour, time.Hour, time.Hour // only saveSafe sends
	clock := func(d time.Duration) { wallet.BackupClock = func() time.Time { return time.Now().Add(d) } }
	tw, url := testTower(t)
	open := func(file []byte) (*wallet.Wallet, string) {
		t.Helper()
		w, err := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		w.SetName("alice")
		path := filepath.Join(t.TempDir(), "wallet-alice.json")
		if file != nil {
			if err := os.WriteFile(path, file, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Load(path); err != nil {
				t.Fatal(err)
			}
		}
		w.SaveTo(path)
		return w, path
	}
	change := func(w *wallet.Wallet, coin string, safe bool) error {
		w.Mu.Lock()
		defer w.Mu.Unlock()
		w.Favs = append(w.Favs, coin)
		if !safe {
			w.Keep()
			return nil
		}
		return w.SaveSafe()
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		ok(err)
		return b
	}

	// An account made on a device an hour ahead, then used on one an hour behind.
	clock(time.Hour)
	a, aFile := open(nil)
	_, err := a.AccountSignUp(url, "alice", testBackupPass, "Laptop")
	ok(err)
	ok(change(a, "btc", true))
	clock(-time.Hour)
	c, err := wallet.AccountSignIn(url, "alice", testBackupPass, "Phone")
	ok(err)
	b, bFile := open(c.File)
	for _, coin := range []string{"ltc", "eth"} {
		ok(change(b, coin, true))
	}
	if err := change(a, "sol", true); err == nil {
		t.Fatal("the device that was signed out could still send")
	}
	// Back on the first: its own copy is saved later by its clock, but older.
	clock(time.Hour)
	c, err = wallet.AccountSignIn(url, "alice", testBackupPass, "Laptop")
	ok(err)
	if c.Newer(read(aFile), time.Now().Add(time.Hour)) || !c.Newer(read(bFile), time.Now().Add(-time.Hour)) {
		t.Fatal("the wrong copy counts as the newer one")
	}
	a, aFile = open(c.File)
	if got := strings.Join(a.Favs, " "); got != "btc ltc eth" {
		t.Fatalf("signed in with %q", got)
	}
	// Changes that were saved here but not sent yet aren't lost, whatever the clock.
	ok(change(a, "pol", false))
	clock(-time.Hour)
	for i := 0; i < 2; i++ {
		c, err = wallet.AccountSignIn(url, "alice", testBackupPass, "Laptop")
		ok(err)
		if !c.Is(read(aFile)) || !c.Newer(read(aFile), time.Time{}) {
			t.Fatal("changes that weren't sent would be lost")
		}
		f, err := c.WithSession(read(aFile))
		ok(err)
		a, aFile = open(f)
	}
	ok(change(a, "avax", true))
	c, err = wallet.AccountSignIn(url, "alice", testBackupPass, "Tablet")
	ok(err)
	if c.Newer(read(bFile), time.Now()) {
		t.Fatal("an older copy counts as the newer one")
	}
	if a, _ = open(c.File); strings.Join(a.Favs, " ") != "btc ltc eth pol avax" {
		t.Fatalf("signed in with %q", a.Favs)
	}
	other, _ := open(nil)
	other.Mu.Lock()
	rec, _ := json.Marshal(other.Record())
	other.Mu.Unlock()
	if c.Is(rec) || c.Newer(rec, time.Now().Add(time.Hour)) {
		t.Fatal("another wallet counts as this account's")
	}

	// The clock was two hours fast, and the program stopped after it sent a copy
	// but before that copy's number was in the file. With the clock right again,
	// that copy isn't another device's.
	clock(2 * time.Hour)
	ok(change(a, "sol", true))
	ok(change(a, "ada", true))
	clock(0)
	b, _ = open(read(a.File))
	ok(change(b, "dot", true))
	ok(change(b, "xrp", true))
	if err := change(a, "ltc", true); err == nil { // the same file in use twice is still noticed
		t.Fatal("two programs with the same file replace each other's copies")
	}
	a = b

	// Signing out while the server doesn't answer: still signed in, and the
	// copies go on.
	srv := a.KeptCopy.URL
	a.KeptCopy.URL = "http://127.0.0.1:1"
	if err := a.AccountSignOut(); err == nil {
		t.Fatal("signed out without the server")
	}
	a.KeptCopy.URL = srv
	ok(change(a, "base", true))
	ok(a.AccountSignOut())

	// A plain backup, restored on a second device: the first one's next copy
	// isn't newer, and it says so, until the user picks it.
	clock(0)
	p, _ := open(nil)
	p.Mu.Lock()
	p.Tower = url
	p.Mu.Unlock()
	ok(p.BackupOn(testBackupPass))
	ok(change(p, "btc", true))
	clock(-time.Hour)
	data, _, err := wallet.FetchBackup(url, "alice", testBackupPass)
	ok(err)
	q, _ := open(data)
	ok(change(q, "ltc", true))
	clock(time.Hour)
	if err := change(p, "eth", true); err == nil || !strings.Contains(err.Error(), "newer copy") {
		t.Fatalf("an older copy over a newer one: %v", err)
	}
	clock(-time.Hour)
	p.BackupResume()
	ok(change(p, "eth", true))
	if data, _, err = wallet.FetchBackup(url, "alice", testBackupPass); err != nil || !strings.Contains(string(data), `"eth"`) {
		t.Fatalf("the picked wallet's copy isn't the one kept: %v", err)
	}
	if err := change(q, "pol", true); err == nil {
		t.Fatal("the other device could still send")
	}
	_ = tw
}
