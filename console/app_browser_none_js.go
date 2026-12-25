//go:build js

package main

// What the browser wallet leaves out: the programs on a computer (main.go,
// app_run.go, app_start.go, app_web.go, app_extension.go) with their pages, and
// starting other programs. The code that asks for these is never reached in a
// browser; they're here so that it compiles.

import (
	"embed"

	http "castlekeep-console/nethttp"
)

var webFS, exchangeFS embed.FS // empty: the page is loaded already

func main() { browserMain() }

func exe(name string) string   { return name }
func goBin(name string) string { return name }
func freePort() int            { return 0 }
func underStart() bool         { return false }
func openBrowser(string)       {}
func extensionOrigin() string  { return "" }

func ownPagesAnd(_ string, h http.Handler) http.Handler { return h }
