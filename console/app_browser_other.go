//go:build !js

package main

// browserMain runs the browser wallet (app_browser_js.go). This build isn't the
// browser's, so it does nothing.
func browserMain() bool { return false }
