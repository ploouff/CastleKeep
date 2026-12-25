//go:build !js

package main

// Encrypted backups on the watchtower (watchtower_backup.go): the key made from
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
)

const testBackupPass = "correct horse battery staple"

func TestBackupKey(t *testing.T) {
	a, err := newBackupKey("Alice", testBackupPass)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := newBackupKey(" alice ", testBackupPass) // the name isn't case-sensitive
	if a.ID != b.ID || a.Token != b.Token || !bytes.Equal(a.enc, b.enc) {
		t.Fatal("the same name and password made different keys")
	}
	for _, other := range [][2]string{{"bob", testBackupPass}, {"alice", testBackupPass + "!"}} {
		c, _ := newBackupKey(other[0], other[1])
		if c.ID == a.ID || c.Token == a.Token || bytes.Equal(c.enc, a.enc) {
			t.Fatalf("%v made the same key as alice", other)
		}
	}
	if a.ID == a.Token || a.ID == hex.EncodeToString(a.enc) || a.Token == hex.EncodeToString(a.enc) {
		t.Fatal("the id, token and key must differ")
	}
	for _, bad := range []string{"", "short", "elevenchars"} {
		if _, err := newBackupKey("alice", bad); err == nil || !strings.Contains(err.Error(), "at least 12") {
			t.Fatalf("password %q: %v", bad, err)
		}
	}
	if _, err := newBackupKey("not a name!", testBackupPass); err == nil {
		t.Fatal("a name with spaces and ! was taken")
	}
	nonce, data, err := a.lock(backupPayload{"wallet-backup", "alice", "2026-12-08T10:00:00Z", json.RawMessage(`{"Version":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("Version")) {
		t.Fatal("the locked backup shows its contents")
	}
	p, err := b.unlock(nonce, data)
	if err != nil || p.Name != "alice" || string(p.Wallet) != `{"Version":1}` {
		t.Fatalf("unlock: %+v %v", p, err)
	}
	c, _ := newBackupKey("alice", testBackupPass+"!")
	if _, err := c.unlock(nonce, data); err != errWrongPassword {
		t.Fatalf("a wrong password opened it: %v", err)
	}
	data[0] ^= 1
	if _, err := a.unlock(nonce, data); err != errWrongPassword {
		t.Fatalf("a changed backup opened: %v", err)
	}
}

// testTower is a watchtower with no chains, for the backups alone.
func testTower(t *testing.T) (*Tower, string) {
	tw, err := NewTower(map[string]UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	return tw, srv.URL
}

func TestBackupTower(t *testing.T) {
	tw, url := testTower(t)
	k, _ := newBackupKey("alice", testBackupPass)
	put := func(first bool, seq int64, data string) error {
		return backupCall(url, "/v1/backup/put", BackupPutReq{ID: k.ID, Token: k.Token, New: first, Seq: seq, Nonce: []byte("n"), Data: []byte(data)}, nil)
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
	refused(backupCall(url, "/v1/backup/put", BackupPutReq{ID: k.ID, Token: strings.Repeat("0", 64), Seq: 3, Nonce: []byte("n"), Data: []byte("x")}, nil), "Wrong token")
	refused(backupCall(url, "/v1/backup/put", BackupPutReq{ID: "abc", Token: k.Token, Seq: 3, Data: []byte("x")}, nil), "Bad backup id")
	refused(put(false, 4, strings.Repeat("x", backupMax+1)), "between 1 byte")
	var got BackupGetResp
	if err := backupCall(url, "/v1/backup/get", BackupGetReq{k.ID, k.Token}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Seq != 2 || string(got.Data) != "two" || got.PrevSeq != 1 || string(got.PrevData) != "one" {
		t.Fatalf("get: %+v", got)
	}
	refused(backupCall(url, "/v1/backup/get", BackupGetReq{k.ID, strings.Repeat("0", 64)}, &got), "Wrong token")
	if v := tw.View(); v.Backups != 1 {
		t.Fatalf("the watchtower's page counts %d backups", v.Backups)
	}

	// Saved with the watchtower and loaded again.
	file := filepath.Join(t.TempDir(), "watchtower.json")
	tw.SaveTo(file)
	if b, _ := os.ReadFile(file); bytes.Contains(b, []byte(k.Token)) || !bytes.Contains(b, []byte(k.ID)) {
		t.Fatal("the watchtower's file must keep the id but only a hash of the token")
	}
	tw2, _ := NewTower(map[string]UTXOConfig{}, map[string]string{})
	if ok, err := tw2.Load(file); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if r, err := tw2.backupGet(BackupGetReq{k.ID, k.Token}); err != nil || string(r.Data) != "two" {
		t.Fatalf("after loading: %+v %v", r, err)
	}

	if err := backupCall(url, "/v1/backup/delete", BackupDelReq{k.ID, k.Token}, nil); err != nil {
		t.Fatal(err)
	}
	refused(backupCall(url, "/v1/backup/get", BackupGetReq{k.ID, k.Token}, &got), "No backup")

	// A shared watchtower limits how many it keeps.
	tw.shared = true
	l := DefaultLimits()
	l.Accounts = 1
	tw.SetLimits(l)
	if err := put(true, 5, "five"); err != nil {
		t.Fatal(err)
	}
	k2, _ := newBackupKey("bob", testBackupPass)
	refused(backupCall(url, "/v1/backup/put", BackupPutReq{ID: k2.ID, Token: k2.Token, New: true, Seq: 1, Nonce: []byte("n"), Data: []byte("x")}, nil), "most backups")
}

func TestBackupWallet(t *testing.T) {
	defer func(a, b, c time.Duration) { backupWait, backupEvery, backupRetry = a, b, c }(backupWait, backupEvery, backupRetry)
	backupWait, backupEvery, backupRetry = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	tw, url := testTower(t)
	w, err := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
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
	w.mu.Lock()
	w.tower = url
	w.mu.Unlock()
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
	w.mu.Lock()
	w.WT = false
	w.save()
	w.mu.Unlock()
	fetched := func(pass string) (wSave, error) {
		data, _, err := FetchBackup(url, "ALICE", pass)
		var s wSave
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
	data, saved, err := FetchBackup(url, "alice", testBackupPass)
	if err != nil || saved == "" {
		t.Fatal(err, saved)
	}
	file2 := filepath.Join(t.TempDir(), "wallet-alice.json")
	os.WriteFile(file2, data, 0o600)
	w2, _ := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
	if ok, err := w2.Load(file2); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if v := w2.Backup(); !v.On || v.Name != "alice" || w2.Account != w.Account {
		t.Fatalf("restored: %+v", v)
	}

	// Another device sends a newer copy: this one stops and says so.
	k, _ := newBackupKey("alice", testBackupPass)
	if _, err := tw.backupPut("", BackupPutReq{ID: k.ID, Token: k.Token, Seq: time.Now().Add(time.Hour).UnixMilli(), Nonce: []byte("n"), Data: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.WT = true
	w.save()
	w.mu.Unlock()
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
		backupWait, backupEvery, backupRetry, backupClock = a, b, c, d
	}(backupWait, backupEvery, backupRetry, backupClock)
	backupWait, backupEvery, backupRetry = time.Hour, time.Hour, time.Hour // only saveSafe sends
	clock := func(d time.Duration) { backupClock = func() time.Time { return time.Now().Add(d) } }
	tw, url := testTower(t)
	open := func(file []byte) (*Wallet, string) {
		t.Helper()
		w, err := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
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
	change := func(w *Wallet, coin string, safe bool) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.favs = append(w.favs, coin)
		if !safe {
			w.save()
			return nil
		}
		return w.saveSafe()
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
	c, err := AccountSignIn(url, "alice", testBackupPass, "Phone")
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
	c, err = AccountSignIn(url, "alice", testBackupPass, "Laptop")
	ok(err)
	if c.Newer(read(aFile), time.Now().Add(time.Hour)) || !c.Newer(read(bFile), time.Now().Add(-time.Hour)) {
		t.Fatal("the wrong copy counts as the newer one")
	}
	a, aFile = open(c.File)
	if got := strings.Join(a.favs, " "); got != "btc ltc eth" {
		t.Fatalf("signed in with %q", got)
	}
	// Changes that were saved here but not sent yet aren't lost, whatever the clock.
	ok(change(a, "pol", false))
	clock(-time.Hour)
	for i := 0; i < 2; i++ {
		c, err = AccountSignIn(url, "alice", testBackupPass, "Laptop")
		ok(err)
		if !c.Is(read(aFile)) || !c.Newer(read(aFile), time.Time{}) {
			t.Fatal("changes that weren't sent would be lost")
		}
		f, err := c.WithSession(read(aFile))
		ok(err)
		a, aFile = open(f)
	}
	ok(change(a, "avax", true))
	c, err = AccountSignIn(url, "alice", testBackupPass, "Tablet")
	ok(err)
	if c.Newer(read(bFile), time.Now()) {
		t.Fatal("an older copy counts as the newer one")
	}
	if a, _ = open(c.File); strings.Join(a.favs, " ") != "btc ltc eth pol avax" {
		t.Fatalf("signed in with %q", a.favs)
	}
	other, _ := open(nil)
	other.mu.Lock()
	rec, _ := json.Marshal(other.record())
	other.mu.Unlock()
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
	b, _ = open(read(a.file))
	ok(change(b, "dot", true))
	ok(change(b, "xrp", true))
	if err := change(a, "ltc", true); err == nil { // the same file in use twice is still noticed
		t.Fatal("two programs with the same file replace each other's copies")
	}
	a = b

	// Signing out while the server doesn't answer: still signed in, and the
	// copies go on.
	srv := a.backup.url
	a.backup.url = "http://127.0.0.1:1"
	if err := a.AccountSignOut(); err == nil {
		t.Fatal("signed out without the server")
	}
	a.backup.url = srv
	ok(change(a, "base", true))
	ok(a.AccountSignOut())

	// A plain backup, restored on a second device: the first one's next copy
	// isn't newer, and it says so, until the user picks it.
	clock(0)
	p, _ := open(nil)
	p.mu.Lock()
	p.tower = url
	p.mu.Unlock()
	ok(p.BackupOn(testBackupPass))
	ok(change(p, "btc", true))
	clock(-time.Hour)
	data, _, err := FetchBackup(url, "alice", testBackupPass)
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
	if data, _, err = FetchBackup(url, "alice", testBackupPass); err != nil || !strings.Contains(string(data), `"eth"`) {
		t.Fatalf("the picked wallet's copy isn't the one kept: %v", err)
	}
	if err := change(q, "pol", true); err == nil {
		t.Fatal("the other device could still send")
	}
	_ = tw
}
