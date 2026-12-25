//go:build !js

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// TestPageVersion checks what the "Castlekeep was updated" bar relies on
// (app_version.go): each page comes with its version, /version answers it,
// and the browser wallet's says nothing while it is being built.
func TestPageVersion(t *testing.T) {
	get := func(h http.Handler, path string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}
	version := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		var v VersionResp
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			t.Fatalf("/version: %d %q %s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
		}
		return v.Version
	}

	// The console and the separate wallet program: the page built in.
	v := pageVersion()
	if len(v) != 16 || v != pageVersion() {
		t.Fatalf("page version %q", v)
	}
	mux := consoleMux(nil, nil, nil)
	if page := get(mux, "/").Body.String(); !strings.Contains(page, `<meta name="ck-version" content="`+v+`">`) {
		t.Fatal("the page doesn't carry its version")
	}
	if got := version(get(mux, "/version")); got != v {
		t.Fatalf("/version = %q, want %q", got, v)
	}

	// The browser wallet: the build stamp, once built.
	a := &webApp{dir: filepath.Join(t.TempDir(), "web")}
	h, err := a.handler(nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec := get(h, "/version"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/version while building: %d", rec.Code)
	}
	a.built, a.stamp = true, shortStamp("0123456789abcdef0123456789abcdef\n")
	if a.stamp != "0123456789abcdef" {
		t.Fatalf("short stamp %q", a.stamp)
	}
	page := get(h, "/").Body.String()
	if !strings.Contains(page, `<meta name="ck-version" content="0123456789abcdef">`) || !strings.Contains(page, `<script src="boot.js"></script>`) {
		t.Fatal("the browser wallet's page doesn't carry its version and boot.js")
	}
	if got := version(get(h, "/version")); got != a.stamp {
		t.Fatalf("/version = %q", got)
	}
}

// TestFavourites checks favourite coins kept in the wallet: added once,
// removed, an unknown coin refused, and saved with the wallet.
func TestFavourites(t *testing.T) {
	w, err := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	w.SetName("fav")
	file := filepath.Join(t.TempDir(), "wallet-fav.json")
	w.SaveTo(file)
	api := favouritesAPI(w)
	call := func(body any) FavouritesView {
		t.Helper()
		var req *http.Request
		if body == nil {
			req = httptest.NewRequest("GET", "/api/favourites", nil)
		} else {
			b, _ := json.Marshal(body)
			req = httptest.NewRequest("POST", "/api/favourites", strings.NewReader(string(b)))
		}
		rec := httptest.NewRecorder()
		api(rec, req)
		var v FavouritesView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := call(nil); v.Error != "" || len(v.Favourites) != 0 {
		t.Fatalf("at first: %+v", v)
	}
	call(favouritesReq{"eth", true})
	call(favouritesReq{"btc", true})
	if v := call(favouritesReq{"eth", true}); strings.Join(v.Favourites, ",") != "eth,btc" {
		t.Fatalf("added: %+v", v)
	}
	if v := call(favouritesReq{"doge", true}); v.Error == "" || len(v.Favourites) != 2 {
		t.Fatalf("an unknown coin: %+v", v)
	}
	if v := call(favouritesReq{"eth", false}); strings.Join(v.Favourites, ",") != "btc" {
		t.Fatalf("removed: %+v", v)
	}
	call(favouritesReq{"avax", true})

	w2, err := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := w2.Load(file); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if strings.Join(w2.favs, ",") != "btc,avax" {
		t.Fatalf("loaded: %v", w2.favs)
	}
}
