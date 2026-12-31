package main

// The wallet's page and its API, for every program that shows it.

import (
	"encoding/json"
	"errors"

	http "castlekeep-console/nethttp"
)

// consoleMux serves the page and its API for a set of chain engines. The
// one-program console and the separate wallet program both use it.
func consoleMux(engines []Engine, account func() AccountView, swapFn func(from, to Engine, sats int64) error) *http.ServeMux {
	byID := map[string]Engine{}
	for _, e := range engines {
		byID[e.Info().ID] = e
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := webFS.ReadFile("web/index.html")
		servePage(w, r, withVersion(string(b), pageVersion(), "")) // app_own_pages.go, app_version.go
	})
	mux.HandleFunc("/version", versionHandler(pageVersion, nil))
	mux.HandleFunc("/api/chains", func(w http.ResponseWriter, r *http.Request) {
		type entry struct {
			ChainInfo
			Available   bool   `json:"available"`
			Unavailable string `json:"unavailable,omitempty"`
			Ready       bool   `json:"ready"`
		}
		var out []entry
		for _, e := range engines {
			s := e.Snapshot()
			out = append(out, entry{e.Info(), s.Available, s.Unavailable, s.Ready})
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		e, ok := byID[r.URL.Query().Get("chain")]
		if !ok {
			e = engines[0]
		}
		writeJSON(w, e.Snapshot())
	})
	mux.HandleFunc("/api/account", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, account())
	})
	mux.HandleFunc("/api/action", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req ActionReq
		json.NewDecoder(r.Body).Decode(&req)
		e, ok := byID[req.Chain]
		if !ok {
			writeJSON(w, map[string]any{"error": "Unknown chain."})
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
			if errors.Is(err, errUser) {
				resp["error"] = err.Error()
			} else {
				resp["error"] = "Something went wrong: " + err.Error()
			}
		}
		resp["state"] = e.Snapshot()
		writeJSON(w, resp)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	jsonHead(w)
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

// jsonHead says that an answer is data, and not to be opened as a page
// whatever is in it.
func jsonHead(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}
