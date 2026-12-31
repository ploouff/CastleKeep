package main

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

// ownPagesOrExtension is OwnPagesUnless for the web program (app_extension.go).
func ownPagesOrExtension(shared bool, h http.Handler) http.Handler {
	if shared {
		return h
	}
	return ownPagesAnd(extensionOrigin(), h)
}

// consoleMux serves the page and its API for a set of chain engines. The
// one-program console and the separate wallet program both use it.
func consoleMux(engines []talk.Engine, account func() talk.AccountView, swapFn func(from, to talk.Engine, sats int64) error) *http.ServeMux {
	byID := map[string]talk.Engine{}
	for _, e := range engines {
		byID[e.Info().ID] = e
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := webFS.ReadFile("web/index.html")
		door.ServePage(w, r, withVersion(string(b), pageVersion(), "")) // door/pages.go, app_version.go
	})
	mux.HandleFunc("/version", versionHandler(pageVersion, nil))
	mux.HandleFunc("/api/chains", func(w http.ResponseWriter, r *http.Request) {
		type entry struct {
			talk.ChainInfo
			Available   bool   `json:"available"`
			Unavailable string `json:"unavailable,omitempty"`
			Ready       bool   `json:"ready"`
		}
		var out []entry
		for _, e := range engines {
			s := e.Snapshot()
			out = append(out, entry{e.Info(), s.Available, s.Unavailable, s.Ready})
		}
		door.WriteJSON(w, out)
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		e, ok := byID[r.URL.Query().Get("chain")]
		if !ok {
			e = engines[0]
		}
		door.WriteJSON(w, e.Snapshot())
	})
	mux.HandleFunc("/api/account", func(w http.ResponseWriter, r *http.Request) {
		door.WriteJSON(w, account())
	})
	mux.HandleFunc("/api/action", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req talk.ActionReq
		json.NewDecoder(r.Body).Decode(&req)
		e, ok := byID[req.Chain]
		if !ok {
			door.WriteJSON(w, map[string]any{"error": "Unknown chain."})
			return
		}
		resp := map[string]any{}
		var err error
		if req.Action == "swap" {
			err = swapFn(e, byID[req.To], req.Sats)
		} else {
			err = e.Do(req)
		}
		if err != nil {
			if errors.Is(err, basics.ErrUser) {
				resp["error"] = err.Error()
			} else {
				resp["error"] = "Something went wrong: " + err.Error()
			}
		}
		resp["state"] = e.Snapshot()
		door.WriteJSON(w, resp)
	})
	return mux
}

// exchangePages serves the page's API for each exchange: the one named by ex
// in the address, or the first.
type exchangePages struct {
	w       *wallet.Wallet
	engines []talk.Engine
	mu      sync.Mutex
	pages   map[string]http.Handler
}

func (p *exchangePages) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("ex")
	if key == "" || !strings.HasPrefix(r.URL.Path, "/api/") {
		key = wallet.MainKey
	}
	h := p.page(key)
	if h == nil {
		door.WriteJSON(rw, map[string]any{"error": "Your wallet doesn't know that exchange. Reload the page."})
		return
	}
	h.ServeHTTP(rw, r)
}

func (p *exchangePages) page(key string) http.Handler {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h := p.pages[key]; h != nil {
		return h
	}
	w, engines := p.w, p.engines
	if key != wallet.MainKey {
		if w = p.w.ExchangeAt(key); w == nil {
			return nil
		}
		// The same coins, at another exchange.
		engines = nil
		for _, e := range p.engines {
			if e, ok := e.(*wallet.WalletEngine); ok {
				engines = append(engines, wallet.NewWalletEngine(w, e.ID, e.Coin, e.Chains))
			}
		}
	}
	h := pageMux(w, engines)
	p.pages[key] = h
	return h
}
