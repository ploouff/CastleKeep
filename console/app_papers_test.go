//go:build !js

package main

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The privacy page, the terms and the licences.
func TestPapers(t *testing.T) {
	h, err := (&webApp{dir: t.TempDir()}).handler(nil)
	if err != nil {
		t.Fatal(err)
	}
	site := httptest.NewServer(h)
	defer site.Close()
	for path, title := range map[string]string{"/privacy": "Privacy", "/terms": "Terms", "/licences": "Licences"} {
		r, err := http.Get(site.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		b := getPage(t, site.URL+path, 200)
		if !strings.Contains(b, "<h1>"+title+"</h1>") || strings.Contains(b, "{{") || !strings.Contains(r.Header.Get("Content-Security-Policy"), "script-src 'self' 'sha256-") || r.Header.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: %v\n%.300s", path, r.Header, b)
		}
	}
	page := webPage(t, "web/index.html") + paper("privacy.html")
	for from, b := range map[string]string{"the front page": frontHTML, "the settings": webPage(t, "web/index.html")} {
		for _, p := range []string{`href="privacy"`, `href="terms"`, `href="licences"`} {
			if !strings.Contains(b, p) {
				t.Errorf("%s has no %s", from, p)
			}
		}
	}
	if !strings.Contains(bootJS, `data-paper="terms"`) || !strings.Contains(bootJS, `data-paper="privacy"`) {
		t.Error("making a wallet doesn't show the terms and the privacy page")
	}
	// What the page tells people to press is there.
	for _, b := range []string{"Delete account", "Download a backup"} {
		if strings.Count(page, b) < 2 {
			t.Errorf("the privacy page says to press %q, which isn't there", b)
		}
	}
}

func webPage(t *testing.T, name string) string {
	t.Helper()
	b, err := webFS.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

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
		{"an account at the watchtower", fields(accountRec{}), "User AuthHash RecHash WrapP WrapR Backup Session Device Since Before Created Fails Wait TwoStep TwoStepLast Card Notes NoteSeq"},
		{"a kept copy of a wallet", fields(backupRec{}), "TokenHash Seq PrevSeq Nonce Data PrevNonce PrevData At Run"},
		{"a wallet at the watchtower", fields(towerWallet{}), "Name TokenHash UTXO EVM Events Print"},
		{"the watchtower's file", fields(towerSave{}), "Version Key Wallets AdminToken Tell Backups Accounts Sent Changes"},
		{"the exchange's file", fields(xSave{}), "Version Chains Vaults Cash EVM Eth EthVaults Books OrderSeq Accounts AdminToken Tell Starter Firsts Fees Maker CashSeq Reserves PriceUnit Prices Stats ID Name Announce Contact Changes Copy PutBack"},
		{"a gift of starter coins", fields(starterGift{}), "Chain Account Day Tx Sats"},
	} {
		if c.now != c.then {
			t.Errorf("%s now has:\n%s\nthe privacy page knows:\n%s", c.what, c.now, c.then)
		}
	}
	if statsKeep != 30 || statsActiveDays != 8 || dailyKeep != 14 {
		t.Errorf("the page says a month, about a week and about two weeks; it's %d, %d and %d days", statsKeep, statsActiveDays, dailyKeep)
	}
	for addr, want := range map[string]string{"203.0.113.77": "203.0.113.x", "2001:db8:1:2::/64": "2001:db8:1::/48", "unreadable": "unreadable"} {
		if got := partOf(addr); got != want {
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

// The licences of everything that's built in go along with it.
func TestLicences(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	have, parts := flat(paper("licences.txt")), 0
	check := func(what, file string) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if parts++; !strings.Contains(have, flat(string(b))) {
			t.Errorf("web/licences.txt doesn't have the licence of %s: add %s", what, file)
		}
	}
	for _, system := range [][]string{{"GOOS=js", "GOARCH=wasm"}, {"GOOS=linux", "GOARCH=amd64"}, {"GOOS=windows", "GOARCH=amd64"}} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{if and .Module (not .Standard)}}{{if not .Module.Main}}{{.Module.Path}}\t{{.Module.Dir}}{{end}}{{end}}", ".")
		cmd.Env = append(os.Environ(), system...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, l := range strings.Fields(strings.ReplaceAll(string(out), "\t", "|")) {
			if mod, dir, ok := strings.Cut(l, "|"); ok && !seen[mod] {
				seen[mod] = true
				check(mod, filepath.Join(dir, "LICENSE"))
			}
		}
	}
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	check("Go", filepath.Join(strings.TrimSpace(string(root)), "LICENSE"))
	if parts < 20 {
		t.Fatalf("found only %d", parts)
	}
	for _, p := range []string{"Apache License", "Pinocchio", "generic-array"} {
		if !strings.Contains(have, p) {
			t.Errorf("no %s, which the Solana programs need", p)
		}
	}
	// The browser extension is given out as files, so they are in it too.
	b, _ := os.ReadFile("app_extension.go")
	if !strings.Contains(string(b), `"LICENCES.txt":`) {
		t.Error("the extension doesn't have them")
	}
}

// Who runs the server: typed on the admin page, shown to everyone, kept.
func TestContact(t *testing.T) {
	s := newSplit(t, "btc")
	about := func() string {
		t.Helper()
		code, b := postTo(t, s.w.base+aboutPath, empty{}, nil)
		var a AboutResp
		if code != 200 || json.Unmarshal([]byte(b), &a) != nil {
			t.Fatalf("%d %s", code, b)
		}
		return a.Contact
	}
	set := func(text string) error { _, err := s.x.contactSet(ContactSetReq{text}); return err }
	if about() != "" {
		t.Fatal("somebody is named before anyone was")
	}
	s.ok(set("  Sam,\nsam@example.com\u202e "))
	if about() != "Sam, sam@example.com" {
		t.Fatalf("it says %q", about())
	}
	s.refused(set(strings.Repeat("é", contactMost+1)), "Keep it to 160")
	file := filepath.Join(t.TempDir(), "exchange.json")
	s.x.SaveTo(file)
	x2, err := NewExchange(map[string]UTXOConfig{"btc": s.eng.cfg}, map[string]string{"btc": s.eng.RPCAddr()})
	s.ok(err)
	_, err = x2.Load(file)
	s.ok(err)
	if x2.About().Contact != "Sam, sam@example.com" {
		t.Fatal("after a restart nobody is named")
	}
	s.ok(set(""))
	if about() != "" {
		t.Fatal("it's still there after it was taken off")
	}
}
