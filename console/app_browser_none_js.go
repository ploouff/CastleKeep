//go:build js

package main

// What the browser wallet leaves out: the programs on a computer (main.go,
// app_run.go, app_start.go, app_web.go, app_extension.go) with their pages
// (web/web.go), and starting other programs. The code that asks for these is never reached in a
// browser; they're here so that it compiles.

import http "castlekeep-console/nethttp"

func main()                    { browserMain() }
func goBin(name string) string { return name }
func underStart() bool         { return false }
func openBrowser(string)       {}
func extensionOrigin() string  { return "" }

func ownPagesAnd(_ string, h http.Handler) http.Handler { return h }
