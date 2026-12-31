//go:build !js

package wallet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// TestAlerts checks price alerts kept in the wallet: added, gone off once
// (a second page is told it wasn't the one), moved in from the browser, and
// saved with the wallet.
func TestAlerts(t *testing.T) {
	w, err := NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	w.SetName("al")
	file := filepath.Join(t.TempDir(), "wallet-al.json")
	w.SaveTo(file)
	api := AlertsAPI(w)
	call := func(body any) AlertsView {
		t.Helper()
		var req *http.Request
		if body == nil {
			req = httptest.NewRequest("GET", "/api/alerts", nil)
		} else {
			b, _ := json.Marshal(body)
			req = httptest.NewRequest("POST", "/api/alerts", strings.NewReader(string(b)))
		}
		rec := httptest.NewRecorder()
		api(rec, req)
		var v AlertsView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	btc := WAlert{ID: "a1", Chain: "btc", Ticker: "BTC", Price: basics.Dollars(70000), Up: true}
	if v := call(alertsReq{Op: "add", Alert: btc}); v.Error != "" || len(v.Alerts) != 1 {
		t.Fatalf("add: %+v", v)
	}
	if v := call(alertsReq{Op: "add", Alert: WAlert{ID: "bad", Chain: "btc", Price: 0}}); !strings.Contains(v.Error, "isn't right") || len(v.Alerts) != 1 {
		t.Fatalf("a bad alert: %+v", v)
	}
	if v := call(alertsReq{Op: "fired", ID: "a1", Msg: "BTC rose to $70,000.00."}); !v.Fired || len(v.Alerts) != 0 || len(v.Done) != 1 {
		t.Fatalf("fired: %+v", v)
	}
	if v := call(alertsReq{Op: "fired", ID: "a1", Msg: "again"}); v.Fired || len(v.Done) != 1 {
		t.Fatalf("fired twice: %+v", v)
	}
	// From an older page's browser storage, once: the same id isn't added twice.
	old := []WAlert{{ID: "b1", Chain: "eth", Ticker: "ETH", Price: basics.Dollars(1000)}, {ID: "b1", Chain: "eth", Ticker: "ETH", Price: basics.Dollars(1000)}}
	if v := call(alertsReq{Op: "import", Alerts: old, Done: []wAlertDone{{"older", 1}}}); len(v.Alerts) != 1 || len(v.Done) != 2 || v.Done[0].Msg != "older" {
		t.Fatalf("import: %+v", v)
	}
	for i := 0; i < alertsMost; i++ {
		call(alertsReq{Op: "add", Alert: WAlert{ID: "c" + string(rune('a'+i)), Chain: "btc", Ticker: "BTC", Price: basics.Dollars(int64(1 + i))}})
	}
	if v := call(alertsReq{Op: "add", Alert: WAlert{ID: "z", Chain: "btc", Ticker: "BTC", Price: basics.Dollars(5)}}); !strings.Contains(v.Error, "remove one first") || len(v.Alerts) != alertsMost {
		t.Fatalf("too many: %d alerts, %q", len(v.Alerts), v.Error)
	}
	if v := call(alertsReq{Op: "remove", ID: "b1"}); len(v.Alerts) != alertsMost-1 {
		t.Fatalf("remove: %d", len(v.Alerts))
	}

	// Saved with the wallet.
	w2, err := NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := w2.Load(file); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(w2.alerts) != alertsMost-1 || len(w2.alertsDone) != 2 {
		t.Fatalf("loaded: %d alerts, %d done", len(w2.alerts), len(w2.alertsDone))
	}
}
