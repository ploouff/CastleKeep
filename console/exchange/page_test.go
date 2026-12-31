//go:build !js

package exchange

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"castlekeep-console/door"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/talk"
)

// TestPageReadsSame: the exchange answers in one request exactly the reads a
// wallet puts together in one (talk/reads.go).
func TestPageReadsSame(t *testing.T) {
	for p := range talk.PageReads {
		if _, ok := pageKinds[p]; !ok {
			t.Errorf("wallets ask for %s with a page's reads, and the exchange doesn't answer it", p)
		}
	}
	for p := range pageKinds {
		if !talk.PageReads[p] {
			t.Errorf("the exchange answers %s with a page's reads, and wallets don't know", p)
		}
	}
}

// With a crowd around, pages ask less often.
func TestPace(t *testing.T) {
	var p pace
	now := time.Now()
	for i := 0; i < 1000; i++ {
		p.again(strings.Repeat("x", i), now)
	}
	if d := p.again("", now); d != 10*time.Second {
		t.Fatalf("1,000 wallets ask again after %v", d)
	}
	for i := 0; i < 5000; i++ {
		p.again(strings.Repeat("y", i), now)
	}
	if d := p.again("", now); d != talk.PageSlow {
		t.Fatalf("6,000 wallets ask again after %v", d)
	}
	if d := p.again("me", now.Add(time.Minute)); d != talk.ReadCacheFor {
		t.Fatalf("once they're gone: %v", d)
	}
}

// Requests that end together share a save, and each one's change is in the
// file when it's answered.
func TestSaveSoon(t *testing.T) {
	x, err := NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "exchange.json")
	x.SaveTo(file)
	srv := httptest.NewServer(x.Handler())
	defer srv.Close()
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		who := strings.Repeat("a", i+1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := door.Call(srv.URL, "/v1/cash", talk.CashReq{Account: who}, &talk.CashResp{}); err != nil {
				t.Error(err)
			}
			var all string
			for _, f := range []string{file, store.ChangesFile(file)} {
				b, _ := os.ReadFile(f)
				all += string(b)
			}
			if !strings.Contains(all, `"`+who+`"`) {
				t.Errorf("answered before %d was in the file", len(who))
			}
		}()
	}
	wg.Wait()
	x2, _ := NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
	if ok, err := x2.Load(file); err != nil || !ok || len(x2.CashOf) != 40 {
		t.Fatal(ok, err, len(x2.CashOf))
	}
}
