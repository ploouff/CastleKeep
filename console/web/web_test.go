//go:build !js

package web

import (
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// all are the names of the files here that are text: whole ones ("index.html"),
// which the programs ask for, and pieces ("page/home.js"), which they don't.
func all(t *testing.T) (whole, pieces []string) {
	t.Helper()
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil || d.IsDir() || !slices.Contains([]string{".html", ".js", ".css"}, path.Ext(p)):
		case strings.Contains(p, "/"):
			pieces = append(pieces, p)
		default:
			whole = append(whole, p)
		}
		return err
	})
	if err != nil || len(whole) < 12 || len(pieces) < 70 {
		t.Fatalf("found only %d pages and %d pieces: %v", len(whole), len(pieces), err)
	}
	return whole, pieces
}

func text(name string) string { return strings.ReplaceAll(string(File(name)), "\r\n", "\n") }

// TestPieces: every page gets all its pieces, every piece is used, never twice
// in one page, and says at its top what it is.
func TestPieces(t *testing.T) {
	whole, pieces := all(t)
	used := map[string]bool{}
	var count func(name string, n map[string]int)
	count = func(name string, n map[string]int) {
		for _, m := range part.FindAllStringSubmatch(text(name), -1) {
			used[m[1]] = true
			n[m[1]]++
			if path.Ext(m[1]) == ".html" != strings.HasPrefix(strings.TrimSpace(m[0]), "<!--") {
				t.Errorf("%s: %s", name, strings.TrimSpace(m[0]))
			}
			count(m[1], n)
		}
	}
	for _, w := range whole {
		n := map[string]int{}
		count(w, n)
		for p, times := range n {
			if times > 1 {
				t.Errorf("%s has %s %d times", w, p, times)
			}
		}
		page := Page(w)
		if m := regexp.MustCompile(`(?m)^.*(?:<!--|/\*)\s*part .*$`).FindString(page); m != "" {
			t.Errorf("%s still has a line for a piece, which isn't written the right way: %s", w, m)
		}
		if strings.Contains(page, "\r") {
			t.Errorf("%s has Windows line endings", w)
		}
	}
	for _, p := range pieces {
		if !used[p] {
			t.Errorf("no page uses %s", p)
		}
		if !regexp.MustCompile(`^\s*(//|/\*|<!--) ?\w`).MatchString(text(p)) {
			t.Errorf("%s doesn't say at its top what it is", p)
		}
	}
	for _, name := range []string{"nowhere.html", "page/nowhere.js"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s was found", name)
				}
			}()
			Page(name)
		}()
	}
}

// TestOnePlace: what the shared pieces have is nowhere else, and longer pieces of
// a page are written once: a fix to one copy that misses the others is how a
// hole comes back.
func TestOnePlace(t *testing.T) {
	whole, pieces := all(t)
	names := regexp.MustCompile(`(?m)^(?:const|let|function|async function) (\w+)`)
	shared := map[string]string{}
	for _, p := range pieces {
		if strings.HasPrefix(p, "shared/") && path.Ext(p) == ".js" && p != "shared/operator.js" {
			for _, m := range names.FindAllStringSubmatch(text(p), -1) {
				shared[m[1]] = p
			}
		}
	}
	for _, want := range []string{"$", "esc", "setHTML", "money", "usd", "LOGOS", "coinDrawing", "payLink"} {
		if want != "$" && shared[want] == "" {
			t.Errorf("%s isn't in web/shared any more", want)
		}
	}
	shared[`\$`] = "shared/base.js"
	// Every page begins the same way, and lists its pieces.
	head := regexp.MustCompile(`(?i)^(<!doctype|</?html|</?head|<meta|<link|</?style>|</?script>|<!--part |/\*part )`)
	const lines = 7
	seen := map[string]string{}
	for _, f := range append(whole, pieces...) {
		for name, from := range shared {
			if m := regexp.MustCompile(`(?m)^.*\b(?:const|let|var|function) ` + name + `\b.*$|(?m)^.*\bconst ` + name + ` = .*$`).FindString(text(f)); m != "" && f != from {
				t.Errorf("web/%s has its own %s; web/%s has the one for every page:\n\t%.120s", f, name, from, strings.TrimSpace(m))
			}
		}
		var code []string
		var at []int
		for i, l := range strings.Split(text(f), "\n") {
			if l = strings.TrimSpace(l); len(l) > 4 && !strings.HasPrefix(l, "//") && !head.MatchString(l) {
				code, at = append(code, l), append(at, i+1)
			}
		}
		last := false
		for i := 0; i+lines <= len(code); i++ {
			block, here := strings.Join(code[i:i+lines], "\n"), fmt.Sprintf("web/%s:%d", f, at[i])
			was, ok := seen[block]
			if ok && !last {
				t.Errorf("%s has the same %d lines as %s: put them in web/shared", here, lines, was)
			} else if !ok {
				seen[block] = here
			}
			last = ok
		}
	}
}

// TestScripts: every script is one a browser can read. (What it does is tested
// with the programs: go test in the folder above.)
func TestScripts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node isn't installed")
	}
	whole, _ := all(t)
	list := map[string]string{}
	for _, w := range whole {
		if path.Ext(w) == ".js" {
			list[w] = Page(w)
		}
		if path.Ext(w) == ".html" {
			for i, m := range regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch(Page(w), -1) {
				list[fmt.Sprintf("%s, script %d", w, i+1)] = m[1]
			}
		}
	}
	if len(list) < 15 {
		t.Fatalf("found only %d scripts", len(list))
	}
	for name, code := range list {
		cmd := exec.Command(node, "--check", "-")
		cmd.Stdin = strings.NewReader(code)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%.600s", name, err, out)
		}
	}
}
