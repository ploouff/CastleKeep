//go:build !js

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// The exchange's admin page and the watchtower's page show one page at a time
// (body's data-page, from the address: #/funds). TestAdminPages checks that
// every panel is on a page of the menu, that each page hides the others'
// panels, and that no page is empty: a panel without data-on would show on all
// of them, and one with a mistyped name on none.
func TestAdminPages(t *testing.T) {
	for _, file := range []string{"web/exchange.html", "web/tower.html"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		html := string(raw)
		m := regexp.MustCompile(`const PAGES = \[([^\]]*)\]`).FindStringSubmatch(html)
		if m == nil {
			t.Fatalf("%s: no list of pages", file)
		}
		panels := map[string]int{}
		for _, p := range strings.Split(m[1], ",") {
			p = strings.Trim(p, ` "`)
			panels[p] = 0
			if !strings.Contains(html, `<a href="#/`+p+`" data-page="`+p+`">`) {
				t.Errorf("%s: the menu has no link to %q", file, p)
			}
			if !strings.Contains(html, `body[data-page=`+p+`] [data-on]:not([data-on=`+p+`])`) {
				t.Errorf("%s: page %q doesn't hide the other pages' panels", file, p)
			}
		}
		on := regexp.MustCompile(`data-on="([^"]*)"`)
		sections := regexp.MustCompile(`<section [^>]*>`).FindAllString(html, -1)
		if len(sections) < 4 {
			t.Fatalf("%s: found only %d panels", file, len(sections))
		}
		for _, s := range sections {
			name := on.FindStringSubmatch(s)
			if name == nil {
				t.Errorf("%s: a panel without data-on: %s", file, s)
			} else if _, ok := panels[name[1]]; !ok {
				t.Errorf("%s: a panel on an unknown page: %s", file, s)
			} else {
				panels[name[1]]++
			}
		}
		for p, n := range panels {
			if n == 0 {
				t.Errorf("%s: page %q has no panels", file, p)
			}
		}
		// The menu's links keep the address's token (?token=...) only because
		// they change nothing but its end.
		if strings.Contains(html, `href="?`) || strings.Contains(html, `href="/`) {
			t.Errorf("%s: a link that would drop the token from the address", file)
		}
	}
}

// TestCoinLogos: every coin has its logo, and the wallet's page, the admin page
// and the extension's small window draw the same ones.
func TestCoinLogos(t *testing.T) {
	var first map[string]string
	for _, file := range []string{"web/index.html", "web/exchange.html", "web/extension-small.js"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, ok := strings.Cut(string(raw), "const LOGOS = {")
		if !ok {
			t.Fatalf("%s: no logos", file)
		}
		list, _, _ := strings.Cut(rest, "};")
		logos := map[string]string{}
		for _, m := range regexp.MustCompile(`(?m)^\s*(\w+): '(.*)',\r?$`).FindAllStringSubmatch(list, -1) {
			logos[m[1]] = m[2]
		}
		ids := []string{"btc", "ltc", basics.SolID}
		for _, c := range nodes.EVMChains {
			ids = append(ids, c.ID)
		}
		for _, id := range ids {
			if logos[id] == "" {
				t.Errorf("%s: no logo for %s", file, id)
			}
		}
		if first == nil {
			first = logos
		}
		for id := range logos {
			if logos[id] != first[id] {
				t.Errorf("%s: %s isn't the logo web/index.html has", file, id)
			}
		}
		// Solana's colours are defined once in the page itself.
		page := strings.Replace(file, ".js", ".html", 1)
		if raw, err = os.ReadFile(page); err != nil || !strings.Contains(string(raw), `id="solG"`) {
			t.Errorf("%s: Solana's colours are missing (%v)", page, err)
		}
	}
}

// TestCopiedOnce: each page is one file, so a few small pieces of script are in
// several of them on purpose. They have to stay the same: a fix to one that
// misses the others is how a hole comes back.
func TestCopiedOnce(t *testing.T) {
	read := func(file string) string {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(raw), "\r\n", "\n")
	}
	for _, p := range []struct {
		from, to string
		files    []string
	}{
		{"const esc = ", ";\n", []string{"web/index.html", "web/exchange.html", "web/tower.html", "web/reserves.html"}},
		{"const usd = ", ";\n", []string{"web/index.html", "web/exchange.html"}},
		{"const money = p => {", "\n};\n", []string{"web/index.html", "web/exchange.html"}},
		{"const setHTML = ", "}; ", []string{"web/exchange.html", "web/tower.html"}},
		{"const themeWords = ", "};\n", []string{"web/exchange.html", "web/tower.html"}},
		{"const longList = ", "\n};\n", []string{"web/exchange.html", "web/tower.html"}},
		{"function renderOperator(v) {", "\n}\n", []string{"web/exchange.html", "web/tower.html"}},
	} {
		first := ""
		for i, file := range p.files {
			_, rest, ok := strings.Cut(read(file), p.from)
			body, _, ok2 := strings.Cut(rest, p.to)
			if !ok || !ok2 {
				t.Errorf("%s: no %q", file, p.from)
				continue
			}
			if i == 0 {
				first = body
			} else if body != first {
				t.Errorf("%s: its %q isn't the one %s has", file, p.from, p.files[0])
			}
		}
	}
}

// sourceFiles are the programs' own Go files, in every part ("exchange/book.go"),
// without the tests.
func sourceFiles(t *testing.T) (out []string) {
	t.Helper()
	for _, folder := range append([]string{"."}, sourceFolders...) {
		files, err := filepath.Glob(folder + "/*.go")
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if !strings.HasSuffix(f, "_test.go") {
				out = append(out, filepath.ToSlash(filepath.Clean(f)))
			}
		}
	}
	if len(out) < 200 {
		t.Fatalf("found only %d source files", len(out))
	}
	return out
}

// TestNoCopiedCode: longer pieces of Go are written once and shared. (Generated
// code gets the same lines pasted in many places, and then only some of them
// are fixed.)
func TestNoCopiedCode(t *testing.T) {
	const lines = 11
	seen := map[string]string{}
	for _, file := range sourceFiles(t) {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var code []string
		var at []int
		importing := false
		for i, l := range strings.Split(string(raw), "\n") {
			l = strings.TrimSpace(l)
			if importing = importing && l != ")" || l == "import ("; importing {
				continue
			}
			if len(l) > 1 && !strings.HasPrefix(l, "//") { // (a lone brace says nothing)
				code, at = append(code, l), append(at, i+1)
			}
		}
		last := ""
		for i := 0; i+lines <= len(code); i++ {
			block := strings.Join(code[i:i+lines], "\n")
			here := fmt.Sprintf("%s:%d", file, at[i])
			if was, ok := seen[block]; ok && last == "" {
				t.Errorf("%s has the same %d lines as %s: put them in one function", here, lines, was)
				last = was
			} else if !ok {
				seen[block], last = here, ""
			}
		}
	}
}
