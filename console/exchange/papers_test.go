//go:build !js

package exchange

import (
	"io/fs"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"castlekeep-console/door"
	"castlekeep-console/store"
	"castlekeep-console/watchtower"
)

// What the privacy page was written against. If this fails, something is kept
// that wasn't then, or for longer: see whether the page still tells the truth,
// and change it and its date, before changing the list here.
func TestPrivacyPageIsTrue(t *testing.T) {
	fields := func(v any) string {
		var out []string
		for _, f := range reflect.VisibleFields(reflect.TypeOf(v)) {
			if f.IsExported() && f.Tag.Get("json") != "-" {
				out = append(out, f.Name)
			}
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct{ what, now, then string }{
		{"an account at the watchtower", fields(watchtower.AccountRec{}), "User AuthHash RecHash WrapP WrapR Backup Session Device Since Before Created Fails Wait TwoStep TwoStepLast Card Notes NoteSeq"},
		{"a kept copy of a wallet", fields(watchtower.BackupRec{}), "TokenHash Seq PrevSeq Nonce Data PrevNonce PrevData At Run"},
		{"a wallet at the watchtower", fields(watchtower.TowerWallet{}), "Name TokenHash UTXO EVM Events Print"},
		{"the watchtower's file", fields(watchtower.TowerSave{}), "Version Key Wallets AdminToken Tell Backups Accounts Sent Changes"},
		{"the exchange's file", fields(XSave{}), "Version Chains Vaults Cash EVM Eth EthVaults Books OrderSeq Accounts AdminToken Tell Starter Firsts Fees Maker CashSeq Reserves PriceUnit Prices Stats ID Name Announce Contact Changes Copy PutBack"},
		{"a gift of starter coins", fields(starterGift{}), "Chain Account Day Tx Sats"},
	} {
		if c.now != c.then {
			t.Errorf("%s now has:\n%s\nthe privacy page knows:\n%s", c.what, c.now, c.then)
		}
	}
	if statsKeep != 30 || statsActiveDays != 8 || store.DailyKeep != 14 {
		t.Errorf("the page says a month, about a week and about two weeks; it's %d, %d and %d days", statsKeep, statsActiveDays, store.DailyKeep)
	}
	for addr, want := range map[string]string{"203.0.113.77": "203.0.113.x", "2001:db8:1:2::/64": "2001:db8:1::/48", "unreadable": "unreadable"} {
		if got := door.PartOf(addr); got != want {
			t.Errorf("the log gets %s for %s, not %s", got, addr, want)
		}
	}
	// No cookies, and nothing from other sites: neither in the pages nor sent along.
	outside := regexp.MustCompile(`(?i)(?:src|action)\s*=\s*["']?(?:https?:)?//|<link[^>]+href=["']?(?:https?:)?//|url\(["']?(?:https?:)?//|@import|<iframe|document\.cookie|sendBeacon|google-analytics|gtag\(`)
	fs.WalkDir(os.DirFS("."), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		switch {
		case strings.HasPrefix(p, "web/") && (strings.HasSuffix(p, ".html") || strings.HasSuffix(p, ".js")):
			if m := outside.FindString(string(b)); m != "" {
				t.Errorf("%s has %q; the privacy page says there's no such thing", p, m)
			}
		case strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go"):
			if strings.Contains(string(b), "Set-Cookie") || strings.Contains(string(b), "SetCookie(") {
				t.Errorf("%s sets a cookie", p)
			}
		}
		return nil
	})
}
