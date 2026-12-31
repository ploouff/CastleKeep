//go:build js

// Package web has nothing in the browser: the page is there already.
package web

func Page(string) string { return "" }
