package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// savedServer is the server a wallet's file remembers, if it does. (A file
// with a password can't be read before the password is asked for, so it
// remembers none: start it with -server each time.)
func savedServer(data, name string) string {
	for _, dir := range []string{filepath.Join(data, publicFolder), data} {
		b, err := os.ReadFile(filepath.Join(dir, walletFile(name)))
		if err != nil {
			continue
		}
		var f struct{ Server string }
		if json.Unmarshal(b, &f) == nil && f.Server != "" {
			return f.Server
		}
	}
	return ""
}

// waitHint is what to check when the chains program doesn't answer.
func waitHint(url string) string {
	if strings.Contains(url, "127.0.0.1") || strings.Contains(url, "localhost") {
		return "Still waiting: the test chains don't answer at " + url + ". Is the chains program running?\n" +
			"Start it in another window with  go run . chains  (or use  go run . start  for everything in one window)."
	}
	return "Still waiting: the server doesn't answer at " + url + ". Check the address, and that the server is up."
}
