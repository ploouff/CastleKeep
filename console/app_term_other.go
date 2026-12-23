//go:build !js

package main

import "golang.org/x/crypto/ssh/terminal"

// isTerminal and readHidden let askPassword (app_save_password.go) read a password
// without showing it. The browser wallet (app_browser_js.go) never asks.
func isTerminal(fd int) bool { return terminal.IsTerminal(fd) }

func readHidden(fd int) ([]byte, error) { return terminal.ReadPassword(fd) }
