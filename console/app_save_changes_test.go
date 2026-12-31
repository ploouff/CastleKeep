//go:build !js

package main

import (
	"castlekeep-console/store"
)

// Every save in every test also looks at everything, to see that it missed nothing.
func init() { store.CheckSaves = true }
