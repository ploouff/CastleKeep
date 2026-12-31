//go:build !js

package main

// Messages to the operator (app_tell.go), received by a stand-in for the
// service. Test networks only.

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// tellBox is a service that takes messages.
type tellBox struct {
	mu   sync.Mutex
	got  []string // title + ": " + text
	down bool
}

func newTellBox(t *testing.T) (*tellBox, string) {
	t.Helper()
	b := &tellBox{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		body, _ := io.ReadAll(r.Body)
		b.got = append(b.got, r.Header.Get("Title")+": "+string(body))
	}))
	t.Cleanup(srv.Close)
	tellHere = true
	t.Cleanup(func() { tellHere = false })
	return b, srv.URL + "/a-secret-name-of-mine"
}

func (b *tellBox) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.got
	b.got = nil
	return out
}

func unsaved() string { return "" }

func TestTellRounds(t *testing.T) {
	box, to := newTellBox(t)
	l := &teller{name: "Castlekeep exchange"}
	now := time.Now()
	disk := []warn{{"disk", "The disk is nearly full: 0.4 GB free of 25.0 GB. The exchange can't save its file without room."}}
	l.round(now, disk)
	l.round(now.Add(time.Hour), disk)
	if got := box.take(); len(got) != 0 {
		t.Fatalf("sent without an address: %q", got)
	}
	v, err := l.set(TellReq{Op: "set", To: to}, unsaved)
	if err != nil || !v.On || strings.Contains(v.Where, "secret") || v.Last == 0 {
		t.Fatalf("setting it: %+v, %v", v, err)
	}
	if got := box.take(); len(got) != 1 || got[0] != "Castlekeep exchange: It works: this is where messages go when something looks wrong." {
		t.Fatalf("the first message: %q", got)
	}
	at := func(d time.Duration, ws []warn, want ...string) {
		t.Helper()
		l.round(now.Add(d), ws)
		got := box.take()
		if len(got) != len(want) {
			t.Fatalf("after %s: %q, want %q", d, got, want)
		}
		for i := range want {
			if got[i] != "Castlekeep exchange: "+want[i] {
				t.Fatalf("after %s: %q, want %q", d, got[i], want[i])
			}
		}
	}
	at(0, disk)            // it may be over in a moment
	at(time.Minute, nil)   // it is
	at(4*time.Minute, nil) // nothing was said, so nothing is over
	at(5*time.Minute, disk)
	at(6*time.Minute, disk)
	at(7*time.Minute, disk, "The disk is nearly full.")
	at(8*time.Minute, disk)
	at(10*time.Hour, disk)
	both := append(disk, warn{"node btc", "The Bitcoin node doesn't answer: dial tcp 10.1.2.3:18334"})
	at(11*time.Hour, both)
	at(11*time.Hour+3*time.Minute, both, "The Bitcoin node doesn't answer.")
	at(25*time.Hour, both, "The disk is nearly full.")
	at(25*time.Hour+time.Minute, both[1:]) // the disk has room again, but maybe only for a moment
	at(25*time.Hour+3*time.Minute, both[1:], "Over now: The disk is nearly full.")

	// What happened is sent once, without waiting.
	l.happened("The watchtower sent a penalty transaction for a wallet.")
	at(27*time.Hour, both[1:], "The watchtower sent a penalty transaction for a wallet.")
	at(27*time.Hour+time.Minute, both[1:])

	// A service that's down: it stays due, and is tried again later.
	box.mu.Lock()
	box.down = true
	box.mu.Unlock()
	l.happened("Something happened.")
	at(28*time.Hour, both[1:])
	if v := l.view(); !strings.Contains(v.Err, "503") {
		t.Fatalf("the page doesn't say that it didn't get through: %+v", v)
	}
	box.mu.Lock()
	box.down = false
	box.mu.Unlock()
	at(28*time.Hour+10*time.Minute, both[1:], "Something happened.")
	if v := l.view(); v.Err != "" {
		t.Fatalf("still says %q", v.Err)
	}
	// Never more than tellDay in a day, also when someone keeps pressing Try it.
	l.sent = nil
	n := 0
	for i := 0; i < tellDay+5; i++ {
		if _, err := l.set(TellReq{Op: "test"}, unsaved); err == nil {
			n++
		}
	}
	if n != tellDay || len(box.take()) != tellDay {
		t.Fatalf("%d messages in a day", n)
	}
	if v, err := l.set(TellReq{Op: "off"}, unsaved); err != nil || v.On {
		t.Fatalf("off: %+v, %v", v, err)
	}
	at(40*time.Hour, both)
}

func TestTellAddresses(t *testing.T) {
	for _, bad := range []string{"", "ntfy.sh/abcdefghijkl", "http://ntfy.sh/abcdefghijkl", "https://ntfy.sh/", "https://ntfy.sh/short", "https://127.0.0.1/abcdefghijkl",
		"https://10.0.0.8/abcdefghijkl", "https://192.168.1.1/abcdefghijkl", "https://169.254.169.254/latest/meta-data", "https://[::1]/abcdefghijkl", "https://[fd00::1]/abcdefghijkl",
		"https://100.64.0.1/abcdefghijkl", "https://user:pass@ntfy.sh/abcdefghijkl", "file:///etc/passwd", "https://0.0.0.0/abcdefghijkl", "https://ntfy.sh/" + strings.Repeat("a", 600)} {
		if _, err := tellAddr(bad); err == nil {
			t.Errorf("took %q", bad)
		}
	}
	if s, err := tellAddr("  https://ntfy.sh/castlekeep-x81hd72h  "); err != nil || s != "https://ntfy.sh/castlekeep-x81hd72h" {
		t.Errorf("a good one: %q, %v", s, err)
	}
	// A name can lead inside too: that's checked when it connects.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	if err := tellPost("https://localhost:"+port+"/abcdefghijkl", "x", "y"); err == nil || !strings.Contains(err.Error(), "private network") {
		t.Errorf("a name for this computer: %v", err)
	}
	// An answer that sends it elsewhere isn't followed, and what goes wrong
	// doesn't show the secret name.
	_, _ = newTellBox(t)
	other := 0
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			other++
			return
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer away.Close()
	if err := tellPost(away.URL+"/a-secret-name", "x", "y"); err == nil || other != 0 || strings.Contains(err.Error(), "secret") {
		t.Errorf("followed %d times: %v", other, err)
	}
	away.Close()
	if err := tellPost(away.URL+"/a-secret-name", "x", "y"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("nobody there: %v", err)
	}
}

// TestTellPrograms: the exchange and the watchtower send what goes wrong with
// them, keep the address, and never show it.
func TestTellPrograms(t *testing.T) {
	box, to := newTellBox(t)
	x, err := NewExchange(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tw, turl := testTower(t)
	srv := httptest.NewServer(x.Handler())
	defer srv.Close()
	x.tell.name, tw.tell.name = "Castlekeep exchange", "Castlekeep watchtower"
	dir := t.TempDir()
	xf, tf := filepath.Join(dir, "exchange.json"), filepath.Join(dir, "watchtower.json")
	x.SaveTo(xf)
	tw.SaveTo(tf)
	xtok, ttok := x.Shared(), tw.Shared()
	ask := func(url, path, token string, req, resp any) error {
		return callHeaders("it", httpClient, url, path, req, resp, func(string, []byte) map[string]string { return map[string]string{hdrAdmin: token} })
	}
	expectRefused(t, ask(srv.URL, "/v1/admin/tell", "", TellReq{Op: "set", To: to}, nil), "Only the operator")
	expectRefused(t, ask(turl, "/v1/tower/tell", "", TellReq{Op: "set", To: to}, nil), "Only the operator")
	var v TellView
	if err := ask(srv.URL, "/v1/admin/tell", xtok, TellReq{Op: "set", To: to}, &v); err != nil || !v.On {
		t.Fatal(err)
	}
	if err := ask(turl, "/v1/tower/tell", ttok, TellReq{Op: "set", To: to}, &v); err != nil || !v.On {
		t.Fatal(err)
	}
	if got := box.take(); len(got) != 2 {
		t.Fatalf("the first messages: %q", got)
	}
	x2, _ := NewExchange(nil, nil)
	t2, _ := NewTower(nil, nil)
	if _, err := x2.Load(xf); err != nil || x2.tell.addr() != to {
		t.Fatalf("the exchange forgot the address: %v", err)
	}
	if _, err := t2.Load(tf); err != nil || t2.tell.addr() != to {
		t.Fatalf("the watchtower forgot the address: %v", err)
	}
	var h XHealth
	var tv TowerView
	if err := errors.Join(ask(srv.URL, "/v1/admin/health", xtok, empty{}, &h), ask(turl, "/v1/tower/view", ttok, empty{}, &tv)); err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(h)
	b, _ := json.Marshal(tv)
	if strings.Contains(string(a)+string(b), "a-secret-name") {
		t.Fatal("a page shows the whole address")
	}

	// The files can't be saved, and nobody signs in any more without guessing.
	now := time.Now()
	x.mu.Lock()
	x.saveErr = "open /home/castlekeep/exchange.json: no space left on device"
	x.mu.Unlock()
	tw.mu.Lock()
	tw.saveErr = "open /home/castlekeep/watchtower.json: no space left on device"
	tw.mu.Unlock()
	for i := 0; i < oddMuch; i++ {
		tw.odd.note(oddPassword, "plouf", "203.0.113.9", now)
	}
	x.health.mu.Lock()
	x.health.at = time.Time{}
	x.health.mu.Unlock()
	for _, d := range []time.Duration{0, tellAfter + time.Second} {
		x.tellRound(now.Add(d))
		tw.tellRound(now.Add(d))
	}
	all := strings.Join(box.take(), "\n")
	for _, want := range []string{"Castlekeep exchange: The exchange can't save its file.", "The watchtower can't save its file.", "wrong passwords or codes in the last hour."} {
		if !strings.Contains(all, want) {
			t.Fatalf("no message with %q:\n%s", want, all)
		}
	}
	for _, not := range []string{"/home", "plouf", "203.0.113.9", xtok, ttok} {
		if strings.Contains(all, not) {
			t.Fatalf("a message holds %q:\n%s", not, all)
		}
	}
	// A program that hangs can still say so.
	x.beat.Store(now.Add(-time.Hour).Unix())
	x.mu.Lock() // (as if a round never ended)
	done := make(chan bool)
	go func() {
		x.tellRound(now.Add(time.Hour))
		x.tellRound(now.Add(time.Hour + tellAfter + time.Second))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the message waits for the program that hangs")
	}
	x.mu.Unlock()
	if all := strings.Join(box.take(), "\n"); !strings.Contains(all, "hasn't finished a round of its work") {
		t.Fatalf("nothing about the program that hangs:\n%s", all)
	}
}

// TestDailyCopyFails: a copy that can't be written, or can't be opened, is
// tried again, shown, and warned about; it used to count as made.
func TestDailyCopyFails(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "exchange.json")
	if err := os.WriteFile(file, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var d dailyCopies
	bad := errors.New("it can't be read")
	d.copyDaily(file, now, nil, func(string) error { return bad })
	if !d.made.IsZero() || !strings.Contains(d.err, "can't be opened") || !strings.Contains(d.view(file), "didn't work") {
		t.Fatalf("a copy that can't be opened counts: %+v", d)
	}
	ws := computerWarnings("exchange", dir, d.made, d.err, "", now)
	if len(ws) == 0 || !strings.Contains(warnTexts(ws)[len(ws)-1], "daily copy") {
		t.Fatalf("no warning: %+v", ws)
	}
	tries := 0
	good := func(string) error { tries++; return nil }
	d.copyDaily(file, now.Add(time.Minute), nil, good)
	if tries != 0 {
		t.Fatal("tried again at once")
	}
	d.copyDaily(file, now.Add(61*time.Minute), nil, good)
	if tries != 1 || d.made.IsZero() || d.err != "" {
		t.Fatalf("not tried again: %+v", d)
	}
	// They stop working for days, for a reason the program can't know.
	if ws := computerWarnings("exchange", dir, now.Add(-51*time.Hour), "", "", now); len(ws) == 0 || !strings.Contains(warnTexts(ws)[len(ws)-1], "old") {
		t.Fatalf("no warning about an old copy: %+v", ws)
	}
	d.copyDaily(file, now.Add(26*time.Hour), func() ([]byte, error) { return nil, bad }, good)
	if d.err == "" || d.made.IsZero() {
		t.Fatalf("a file that can't be read: %+v", d)
	}
}
