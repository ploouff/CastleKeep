//go:build !js

package main

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/web"
)

// The exchange's admin page and the watchtower's page show one page at a time
// (body's data-page, from the address: #/funds). TestAdminPages checks that
// every panel is on a page of the menu, that each page hides the others'
// panels, and that no page is empty: a panel without data-on would show on all
// of them, and one with a mistyped name on none.
func TestAdminPages(t *testing.T) {
	for _, file := range []string{"exchange.html", "tower.html"} {
		html := web.Page(file)
		panels := map[string]int{}
		menu := regexp.MustCompile(`<a href="#/(\w+)" data-page="(\w+)">`).FindAllStringSubmatch(html, -1)
		if len(menu) < 3 {
			t.Fatalf("%s: found only %d links in the menu", file, len(menu))
		}
		for _, m := range menu {
			p := m[1]
			panels[p] = 0
			if m[2] != p {
				t.Errorf("%s: the link to %q says it's %q", file, p, m[2])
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

// TestCoinLogos: every coin has its logo (web/shared/logos.js), and Solana's
// colours are defined once in every page that draws it.
func TestCoinLogos(t *testing.T) {
	logos := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s*(\w+): '.+',$`).FindAllStringSubmatch(web.Page("shared/logos.js"), -1) {
		logos[m[1]] = true
	}
	ids := []string{"btc", "ltc", basics.SolID}
	for _, c := range nodes.EVMChains {
		ids = append(ids, c.ID)
	}
	for _, id := range ids {
		if !logos[id] {
			t.Errorf("no logo for %s", id)
		}
	}
	for _, page := range []string{"index.html", "exchange.html", "extension-small.html"} {
		if n := strings.Count(web.Page(page), `id="solG"`); n != 1 {
			t.Errorf("%s has Solana's colours %d times", page, n)
		}
	}
}

// TestNothingFromElsewhere: as the privacy page says, there are no cookies, and
// nothing in the pages comes from other sites or is sent to them.
func TestNothingFromElsewhere(t *testing.T) {
	outside := regexp.MustCompile(`(?i)(?:src|action)\s*=\s*["']?(?:https?:)?//|<link[^>]+href=["']?(?:https?:)?//|url\(["']?(?:https?:)?//|@import|<iframe|document\.cookie|sendBeacon|google-analytics|gtag\(`)
	pages := 0
	err := fs.WalkDir(os.DirFS("web"), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !slices.Contains([]string{".html", ".js", ".css"}, path.Ext(p)) || strings.HasSuffix(p, "_test.js") {
			return err
		}
		b, err := os.ReadFile("web/" + p)
		if pages++; outside.Match(b) {
			t.Errorf("web/%s has %q; the privacy page says there's no such thing", p, outside.Find(b))
		}
		return err
	})
	if err != nil || pages < 80 {
		t.Errorf("looked at only %d files: %v", pages, err)
	}
	for _, p := range sourceFiles(t) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "Set-Cookie") || strings.Contains(string(b), "SetCookie(") {
			t.Errorf("%s sets a cookie", p)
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
