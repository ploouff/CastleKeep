//go:build !js

package nodes

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestNodeAskedAgain: a question without any answer is asked again; one that
// was answered isn't, also when the answer is a gateway's error page.
func TestNodeAskedAgain(t *testing.T) {
	defer func(d time.Duration) { BTCTryAgain = d }(BTCTryAgain)
	BTCTryAgain = time.Millisecond
	for _, c := range []struct {
		what, body string
		code, asks int
		fails      bool
	}{
		{"an answer", `{"result":7,"error":null,"id":1}`, 200, 1, false},
		{"a no", `{"result":null,"error":{"code":-5,"message":"no such"},"id":1}`, 500, 1, true},
		{"a gateway without its node", "bad gateway", 502, 1, true},
		{"half an answer", `{"result":7`, 200, 1, true},
		{"no answer", "", 0, btcTries, true},
	} {
		asks := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asks++
			io.Copy(io.Discard, r.Body)
			if c.code == 0 {
				h, _, _ := w.(http.Hijacker).Hijack()
				h.Close()
				return
			}
			w.WriteHeader(c.code)
			io.WriteString(w, c.body)
		}))
		n, err := NewBTCRPC(strings.TrimPrefix(srv.URL, "http://"), true).GetBlockCount()
		srv.Close()
		if (err != nil) != c.fails || !c.fails && n != 7 || asks != c.asks {
			t.Errorf("%s: %d, %v after %d questions (want %d)", c.what, n, err, asks, c.asks)
		}
	}
}
