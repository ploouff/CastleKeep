//go:build js

package main

import (
	"os"
	"syscall"
)

// go run . start isn't used in the browser wallet; these only let it build.
func childAttr() *syscall.SysProcAttr { return nil }

func interrupt(p *os.Process) { p.Kill() }
