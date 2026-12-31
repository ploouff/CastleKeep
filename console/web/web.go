//go:build !js

// Package web is Castlekeep's pages: the wallet's page, the operator's two, and
// what goes with them. Most are put together from pieces: a line that only says
//
//	<!--part page/home.html-->   (in a page)
//	/*part page/home.js*/        (in a style or a script)
//
// is that file. So each part of the page has one place (MAP.md says which), and
// what several pages have in common (shared) is written once. The browser gets
// one page as before, whose own scripts are the only ones that may run in it
// (door/pages.go).
package web

import (
	"embed"
	"io/fs"
	"regexp"
	"strings"
	"sync"
)

//go:embed *.html *.js *.txt *.webp *.png page shared small start
var files embed.FS

var (
	part = regexp.MustCompile(`(?m)^[ \t]*(?:<!--|/\*)part ([\w./-]+)(?:-->|\*/)[ \t]*\n`)
	made sync.Map
)

// Page is one of the pages, scripts or texts in this folder with its pieces put
// in, with Linux's line endings wherever this program was built. A name that
// isn't here is a mistake in this program, found by the tests.
func Page(name string) string {
	if p, ok := made.Load(name); ok {
		return p.(string)
	}
	p := put(name, nil)
	made.Store(name, p)
	return p
}

func put(name string, inside []string) string {
	for _, n := range inside {
		if n == name {
			panic("web: " + name + " is a piece of itself")
		}
	}
	inside = append(inside[:len(inside):len(inside)], name)
	return part.ReplaceAllStringFunc(strings.ReplaceAll(string(File(name)), "\r\n", "\n"), func(line string) string {
		return put(part.FindStringSubmatch(line)[1], inside)
	})
}

// File is a file of this folder as it is.
func File(name string) []byte {
	b, err := files.ReadFile(name)
	if err != nil {
		panic("web: " + err.Error())
	}
	return b
}

// Files are the names of the files whose names fit a pattern ("front-*.webp").
func Files(pattern string) []string {
	names, _ := fs.Glob(files, pattern)
	return names
}
