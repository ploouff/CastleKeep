//go:build !js

package wallet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/nodes"
)

// TestFavourites checks favourite coins kept in the wallet: added once,
// removed, an unknown coin refused, and saved with the wallet.
func TestFavourites(t *testing.T) {
	w, err := NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	w.SetName("fav")
	file := filepath.Join(t.TempDir(), "wallet-fav.json")
	w.SaveTo(file)
	api := FavouritesAPI(w)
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

	w2, err := NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := w2.Load(file); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if strings.Join(w2.Favs, ",") != "btc,avax" {
		t.Fatalf("loaded: %v", w2.Favs)
	}
}
