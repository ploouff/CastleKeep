//go:build !js

package door

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := newLimiter(0.0001, 3) // three at once, then about one every three hours
	for i := 0; i < 3; i++ {
		if !l.Allow("a") {
			t.Fatalf("request %d of the first three was refused", i+1)
		}
	}
	if l.Allow("a") {
		t.Fatal("a fourth request at once was allowed")
	}
	if !l.Allow("b") {
		t.Fatal("another key shares the first one's allowance")
	}
	l.buckets["a"].at = time.Now().Add(-time.Hour * 24) // a day later it's full again
	for i := 0; i < 3; i++ {
		if !l.Allow("a") {
			t.Fatalf("after waiting, request %d was refused", i+1)
		}
	}
	var none *limiter
	if !none.Allow("a") || !newLimiter(0, 0).Allow("a") {
		t.Fatal("no limit refused a request")
	}
}

func TestAddrOf(t *testing.T) {
	for _, c := range []struct{ remote, fwd, want string }{
		{"127.0.0.1:5000", "", ""},                                     // a program on the server
		{"[::1]:5000", "", ""},                                         // the same over IPv6
		{"127.0.0.1:5000", "203.0.113.7", "203.0.113.7"},               // through Caddy
		{"127.0.0.1:5000", "198.51.100.1, 203.0.113.7", "203.0.113.7"}, // the last one is Caddy's
		{"203.0.113.9:5000", "198.51.100.1", "203.0.113.9"},            // straight in: its own header isn't believed
		{"127.0.0.1:5000", "2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
		{"127.0.0.1:5000", "not an address", "unreadable"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.RemoteAddr = c.remote
		if c.fwd != "" {
			r.Header.Set("X-Forwarded-For", c.fwd)
		}
		if got := AddrOf(r); got != c.want {
			t.Errorf("from %s, forwarded for %q: got %q, want %q", c.remote, c.fwd, got, c.want)
		}
	}
}
